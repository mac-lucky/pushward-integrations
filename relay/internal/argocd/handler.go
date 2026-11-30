package argocd

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/mac-lucky/pushward-integrations/relay/internal/auth"
	"github.com/mac-lucky/pushward-integrations/relay/internal/client"
	"github.com/mac-lucky/pushward-integrations/relay/internal/config"
	"github.com/mac-lucky/pushward-integrations/relay/internal/healthwidget"
	"github.com/mac-lucky/pushward-integrations/relay/internal/humautil"
	"github.com/mac-lucky/pushward-integrations/relay/internal/lifecycle"
	"github.com/mac-lucky/pushward-integrations/relay/internal/metrics"
	"github.com/mac-lucky/pushward-integrations/relay/internal/overrides"
	"github.com/mac-lucky/pushward-integrations/relay/internal/state"
	"github.com/mac-lucky/pushward-integrations/shared/pushward"
	"github.com/mac-lucky/pushward-integrations/shared/text"
)

const totalSteps = 3

// argocdPayload is the JSON body sent by argocd-notifications webhook templates.
type argocdPayload struct {
	App      string `json:"app"`
	Event    string `json:"event"`
	Revision string `json:"revision"`
	RepoURL  string `json:"repo_url"`
}

// trackedAppState is the JSON-serializable state stored in the state.Store.
type trackedAppState struct {
	Slug     string `json:"slug"`
	Revision string `json:"revision"`
	RepoURL  string `json:"repo_url"`
	Step     int    `json:"step"`
	Pending  bool   `json:"pending"`
	// PendingSince is when the grace timer for a pending app was armed, in unix
	// milliseconds. The timer lives in one replica's memory; any other replica
	// uses this to tell a grace period that is still running from one whose
	// timer died with its pod. Zero on rows written before the field existed.
	PendingSince int64 `json:"pending_since,omitempty"`
}

// defaultOverdueSlack is how far past SyncGracePeriod a replica waits before it
// acts on a pending app whose timer another replica holds, so it never races a
// holder that is about to fire.
const defaultOverdueSlack = 5 * time.Second

// graceEntry holds a grace timer along with the original userKey and appName
// so cleanup code can retrieve them without parsing the hashed map key.
type graceEntry struct {
	timer   *time.Timer
	userKey string
	appName string
}

// appLock is a per-key mutex with a refcount tracking acquirers + waiters.
// count is only read/written while holding appLocks.mu.
type appLock struct {
	mu    sync.Mutex
	count int
}

// appLocks is a refcounted map of per-key mutexes. Entries are created on first
// Acquire and deleted when the last holder Releases, so the map size stays
// proportional to concurrently-in-flight keys rather than unique keys ever seen.
type appLocks struct {
	mu    sync.Mutex
	locks map[string]*appLock
}

func newAppLocks() *appLocks {
	return &appLocks{locks: make(map[string]*appLock)}
}

// Acquire increments the refcount (creating the entry on first use) and locks
// the per-key mutex. The caller must pair this with exactly one Release.
func (a *appLocks) Acquire(key string) *sync.Mutex {
	a.mu.Lock()
	l, ok := a.locks[key]
	if !ok {
		l = &appLock{}
		a.locks[key] = l
	}
	l.count++
	a.mu.Unlock()
	l.mu.Lock()
	return &l.mu
}

// Release decrements the refcount and deletes the entry when it reaches zero.
// A concurrent Acquire after the deletion will find no entry and create a new
// one - correct because the deleted lock had no remaining holders or waiters.
func (a *appLocks) Release(key string) {
	a.mu.Lock()
	l, ok := a.locks[key]
	if !ok {
		a.mu.Unlock()
		return
	}
	l.count--
	if l.count == 0 {
		delete(a.locks, key)
	}
	a.mu.Unlock()
}

// size returns the current number of entries (for tests).
func (a *appLocks) size() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.locks)
}

// Lock ordering: appLocks (per-app) -> mu (graceTimers). Never acquire mu before appLocks.
type Handler struct {
	store       state.Store
	clients     *client.Pool
	config      *config.ArgoCDConfig
	ender       *lifecycle.Ender
	mu          sync.Mutex             // protects graceTimers map only
	appLocks    *appLocks              // refcounted per-app mutexes
	graceTimers map[string]*graceEntry // hash(userKey)+":"+appName -> grace entry

	overdueSlack time.Duration // defaultOverdueSlack; shortened by tests
}

// lockApp returns an unlock function for per-app serialization. The returned
// function unlocks the mutex and releases the refcount so the map entry can be
// reclaimed once no goroutine holds or is waiting on this key.
func (h *Handler) lockApp(userKey, appName string) func() {
	key := timerKey(userKey, appName)
	m := h.appLocks.Acquire(key)
	return func() {
		m.Unlock()
		h.appLocks.Release(key)
	}
}

// RegisterRoutes registers the ArgoCD webhook endpoint and returns the Handler.
func RegisterRoutes(api huma.API, store state.Store, clients *client.Pool, cfg *config.ArgoCDConfig) *Handler {
	h := &Handler{
		store:   store,
		clients: clients,
		config:  cfg,
		ender: lifecycle.NewEnder(clients, store, "argocd", lifecycle.EndConfig{
			EndDelay:       cfg.EndDelay,
			EndDisplayTime: cfg.EndDisplayTime,
		}),
		appLocks:     newAppLocks(),
		graceTimers:  make(map[string]*graceEntry),
		overdueSlack: defaultOverdueSlack,
	}
	humautil.RegisterWebhook(api, "/argocd", "post-argocd-webhook",
		"Receive ArgoCD sync webhook",
		"Processes ArgoCD application sync lifecycle events.",
		[]string{"ArgoCD"}, h.handleWebhook, humautil.HealthWidget)
	return h
}

func (h *Handler) Ender() *lifecycle.Ender {
	return h.ender
}

// StartCleanup starts a background goroutine that periodically removes stale
// entries from graceTimers. Since timers self-clean when they fire, this is a
// safety net for timers whose associated app state is no longer pending.
func (h *Handler) StartCleanup(ctx context.Context) { // #nosec G118 -- intentionally uses ctx (not request-scoped) for long-lived background goroutine
	go func() {
		ticker := time.NewTicker(h.config.StaleTimeout)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				// Collect candidates under lock
				h.mu.Lock()
				candidates := make([]string, 0, len(h.graceTimers))
				for tk := range h.graceTimers {
					candidates = append(candidates, tk)
				}
				h.mu.Unlock()

				// Check each candidate outside the lock
				for _, tk := range candidates {
					h.mu.Lock()
					ge, ok := h.graceTimers[tk]
					if !ok {
						h.mu.Unlock()
						continue
					}
					userKey := ge.userKey
					appName := ge.appName
					h.mu.Unlock()

					app, ok, err := h.loadApp(context.Background(), userKey, appName)
					if err != nil {
						// Transient DB read error - leave the timer in place and
						// re-evaluate on the next tick. Treating a blip as
						// "not pending" would delete a still-pending app's grace
						// timer, so graceExpired never fires and the deferred
						// "Syncing..." activity is silently lost.
						continue
					}
					if !ok || !app.Pending {
						h.mu.Lock()
						if ge, ok := h.graceTimers[tk]; ok {
							ge.timer.Stop()
							delete(h.graceTimers, tk)
						}
						h.mu.Unlock()
					}
				}
			}
		}
	}()
}

// StopAll stops and clears all pending grace timers. Call it on shutdown so a
// grace timer can't fire graceExpired (which creates activities on a background
// context) after the process has begun exiting. Persisted Pending=true state is
// left intact: the next webhook for the app, on whichever replica receives it,
// promotes it once overdue or leaves a timer of that replica's own behind (see
// armBackstop).
func (h *Handler) StopAll() {
	h.mu.Lock()
	for tk, ge := range h.graceTimers {
		ge.timer.Stop()
		delete(h.graceTimers, tk)
	}
	h.mu.Unlock()
}

func timerKey(userKey, appName string) string {
	return auth.MapKeyPrefix(userKey) + ":" + appName
}

func (h *Handler) saveApp(ctx context.Context, userKey, appName string, app *trackedAppState) error {
	data, err := json.Marshal(app)
	if err != nil {
		return err
	}
	return h.store.Set(ctx, "argocd", userKey, appName, "", data, 1*time.Hour)
}

func (h *Handler) loadApp(ctx context.Context, userKey, appName string) (*trackedAppState, bool, error) {
	data, err := h.store.Get(ctx, "argocd", userKey, appName, "")
	if err != nil {
		return nil, false, err
	}
	if data == nil {
		return nil, false, nil
	}
	var app trackedAppState
	if err := json.Unmarshal(data, &app); err != nil {
		return nil, false, err
	}
	return &app, true, nil
}

func (h *Handler) deleteApp(ctx context.Context, log *slog.Logger, userKey, appName string) {
	if err := h.store.Delete(ctx, "argocd", userKey, appName, ""); err != nil {
		log.Warn("state store delete failed", "error", err, "provider", "argocd")
	}
}

func (h *Handler) setTombstone(ctx context.Context, log *slog.Logger, userKey, appName string) {
	if err := h.store.Set(ctx, "argocd", userKey, appName, "tombstone", []byte("{}"), h.config.SyncGracePeriod*2); err != nil {
		log.Warn("state store write failed", "error", err, "provider", "argocd")
	}
}

func (h *Handler) hasTombstone(ctx context.Context, userKey, appName string) bool {
	exists, _ := h.store.Exists(ctx, "argocd", userKey, appName, "tombstone")
	return exists
}

// overdue reports whether a pending app has outlived its grace period by more
// than overdueSlack, meaning the timer that should have created its activity
// is gone (the replica holding it restarted). A row with no PendingSince is
// never overdue: it may be a no-op sync an older pod is still timing, and
// armBackstop covers it instead.
func (h *Handler) overdue(app *trackedAppState) bool {
	if !app.Pending || app.PendingSince == 0 {
		return false
	}
	return time.Since(time.UnixMilli(app.PendingSince)) > h.config.SyncGracePeriod+h.overdueSlack
}

// armBackstop arms a grace timer on this replica for a pending app it holds no
// timer for. The replica that armed the original may be gone (SIGTERM, crash),
// and with no timer anywhere the app would stay hidden until its next event.
// The backstop fires overdueSlack after the original would have, so a live
// holder always goes first and the backstop then finds the app resolved. A row
// with no PendingSince gets the full grace period from now. Caller holds the
// app lock.
func (h *Handler) armBackstop(log *slog.Logger, userKey, appName string, app *trackedAppState) {
	if !app.Pending {
		return
	}
	delay := h.config.SyncGracePeriod
	if app.PendingSince != 0 {
		deadline := time.UnixMilli(app.PendingSince).Add(h.config.SyncGracePeriod + h.overdueSlack)
		delay = max(0, time.Until(deadline))
	}
	tk := timerKey(userKey, appName)
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.graceTimers[tk]; ok {
		return
	}
	h.armGrace(userKey, appName, delay)
	log.Info("armed grace backstop", "app", appName, "delay", delay)
}

// armGrace installs a fresh grace entry for the app, stopping any timer it
// replaces, and returns it. Each timer's callback carries its own entry, so a
// replaced timer that already fired finds itself gone and does nothing.
// Caller holds h.mu.
func (h *Handler) armGrace(userKey, appName string, d time.Duration) *graceEntry {
	tk := timerKey(userKey, appName)
	if old, ok := h.graceTimers[tk]; ok {
		old.timer.Stop()
	}
	ge := &graceEntry{userKey: userKey, appName: appName}
	ge.timer = time.AfterFunc(d, func() { h.graceExpired(ge) })
	h.graceTimers[tk] = ge
	return ge
}

// materialize ends a pending app's grace period: it clears Pending and creates
// the activity the grace period was holding back. The caller holds the app lock
// and sends the content for the app's step afterwards. On a create failure the
// state is dropped, as on every other create path.
func (h *Handler) materialize(ctx context.Context, log *slog.Logger, userKey, appName string, app *trackedAppState, reason string) error {
	tk := timerKey(userKey, appName)
	h.mu.Lock()
	if ge, ok := h.graceTimers[tk]; ok {
		ge.timer.Stop()
		delete(h.graceTimers, tk)
	}
	h.mu.Unlock()
	app.Pending = false
	app.PendingSince = 0
	if err := h.saveApp(ctx, userKey, appName, app); err != nil {
		log.Error("failed to save app state", "app", appName, "error", err)
	}

	pw := h.clients.Get(userKey)
	endedTTL := int(h.config.CleanupDelay.Seconds())
	staleTTL := int(h.config.StaleTimeout.Seconds())
	if err := pw.CreateActivity(ctx, app.Slug, appName, overrides.FromContext(ctx).PriorityOr(h.config.Priority), endedTTL, staleTTL); err != nil {
		log.Error("failed to create activity", "slug", app.Slug, "error", err)
		h.deleteApp(ctx, log, userKey, appName)
		return err
	}
	log.Info("created activity ("+reason+")", "slug", app.Slug, "app", appName, "step", app.Step)
	return nil
}

// contentURLs returns the url and secondary_url fields for a given app and payload.
func (h *Handler) contentURLs(appName, repoURL, revision string) (string, string) {
	var url, secondaryURL string
	if h.config.URL != "" {
		url = h.config.URL + "/applications/argocd/" + appName
	}
	if sanitized := text.SanitizeURL(repoURL); sanitized != "" && revision != "" {
		secondaryURL = strings.TrimSuffix(sanitized, ".git") + "/commit/" + revision
	}
	return url, secondaryURL
}

// widgetSeverity is an event's mark on the ?widget health widget.
var widgetSeverity = map[string]string{
	"sync-running":    pushward.SeverityInfo,
	"sync-succeeded":  pushward.SeveritySuccess,
	"deployed":        pushward.SeveritySuccess,
	"sync-failed":     pushward.SeverityCritical,
	"health-degraded": pushward.SeverityWarning,
}

// slugForApp derives a stable, URL-safe activity slug from an ArgoCD app name.
func slugForApp(appName string) string {
	return text.Slug("argocd-", appName)
}

func (h *Handler) handleWebhook(ctx context.Context, input *struct {
	Body argocdPayload
},
) (*humautil.WebhookResponse, error) {
	payload := &input.Body

	if payload.App == "" || payload.Event == "" {
		return nil, huma.Error400BadRequest("missing app or event")
	}

	userKey := auth.KeyFromContext(ctx)
	log := slog.With("tenant", auth.KeyHash(userKey))
	ctx = metrics.WithProvider(ctx, "argocd")

	// The widget is its own surface, so channels does not hold it back.
	if sev, ok := widgetSeverity[payload.Event]; ok {
		defer healthwidget.Update(ctx, h.store, h.clients, userKey, log, healthwidget.Check{
			Source: "ArgoCD", ID: payload.App, Label: payload.App, Severity: sev,
		})
	}

	// ArgoCD is Live-Activity-only with no notification path, so
	// channels=notification has nothing to fall back to.
	if !overrides.FromContext(ctx).AllowsActivity() {
		return humautil.NewOK(), nil
	}

	var err error
	switch payload.Event {
	case "sync-running":
		err = h.handleSyncRunning(ctx, userKey, log, payload)
	case "sync-succeeded":
		err = h.handleSyncSucceeded(ctx, userKey, log, payload)
	case "deployed":
		err = h.handleDeployed(ctx, userKey, log, payload)
	case "sync-failed":
		err = h.handleSyncFailed(ctx, userKey, log, payload)
	case "health-degraded":
		err = h.handleHealthDegraded(ctx, userKey, log, payload)
	default:
		log.Warn("unknown event", "event", payload.Event, "app", payload.App)
	}

	if err != nil {
		return nil, humautil.UpstreamError(err)
	}
	return humautil.NewOK(), nil
}

func (h *Handler) handleSyncRunning(ctx context.Context, userKey string, log *slog.Logger, p *argocdPayload) error {
	slug := slugForApp(p.App)
	tk := timerKey(userKey, p.App)

	unlock := h.lockApp(userKey, p.App)
	defer unlock()

	// If a recent-deploy tombstone exists, the sync already completed and this
	// sync-running arrived out of order - skip it entirely.
	if h.hasTombstone(ctx, userKey, p.App) {
		log.Info("skipped late sync-running (already deployed)", "slug", slug, "app", p.App)
		return nil
	}

	app, exists, err := h.loadApp(ctx, userKey, p.App)
	if err != nil {
		log.Error("failed to load app state", "app", p.App, "error", err)
		return nil
	}
	needsCreate := !exists || (p.Revision != "" && app.Revision != p.Revision)

	// A new revision supersedes an overdue pending sync and starts its own grace
	// period below; the same revision still running is shown now.
	if exists && !needsCreate && h.overdue(app) {
		if err := h.materialize(ctx, log, userKey, p.App, app, "overdue sync-running"); err != nil {
			return err
		}
	}

	h.ender.StopTimer(userKey, p.App)

	if needsCreate {
		if exists {
			h.mu.Lock()
			if ge, ok := h.graceTimers[tk]; ok {
				ge.timer.Stop()
				delete(h.graceTimers, tk)
			}
			h.mu.Unlock()
		}
		app = &trackedAppState{
			Slug:     slug,
			Revision: p.Revision,
			RepoURL:  p.RepoURL,
			Step:     1,
		}
		if err := h.saveApp(ctx, userKey, p.App, app); err != nil {
			log.Error("failed to save app state", "app", p.App, "error", err)
		}
	} else {
		app.Step = 1
		if err := h.saveApp(ctx, userKey, p.App, app); err != nil {
			log.Error("failed to save app state", "app", p.App, "error", err)
		}
	}

	// Grace period: defer activity creation for new or still-pending syncs
	gracePeriod := h.config.SyncGracePeriod
	if gracePeriod > 0 && (needsCreate || app.Pending) {
		app.Pending = true
		app.PendingSince = time.Now().UnixMilli()
		if err := h.saveApp(ctx, userKey, p.App, app); err != nil {
			log.Error("failed to save app state", "app", p.App, "error", err)
		}
		h.mu.Lock()
		h.armGrace(userKey, p.App, gracePeriod)
		h.mu.Unlock()
		log.Info("sync started (grace period)", "slug", slug, "app", p.App, "grace", gracePeriod)
		return nil
	}

	pw := h.clients.Get(userKey)
	endedTTL := int(h.config.CleanupDelay.Seconds())
	staleTTL := int(h.config.StaleTimeout.Seconds())

	if needsCreate {
		if err := pw.CreateActivity(ctx, slug, p.App, overrides.FromContext(ctx).PriorityOr(h.config.Priority), endedTTL, staleTTL); err != nil {
			log.Error("failed to create activity", "slug", slug, "error", err)
			h.deleteApp(ctx, log, userKey, p.App)
			return err
		}
		log.Info("created activity", "slug", slug, "app", p.App)
	}

	step := 1
	total := totalSteps
	url, secondaryURL := h.contentURLs(p.App, p.RepoURL, p.Revision)
	req := pushward.UpdateRequest{
		State: pushward.StateOngoing,
		Content: pushward.Content{
			Template:     "steps",
			Progress:     float64(step) / float64(total),
			State:        "Syncing...",
			Icon:         "arrow.triangle.2.circlepath",
			Subtitle:     "ArgoCD" + text.SepDot + p.App,
			AccentColor:  pushward.ColorBlue,
			CurrentStep:  &step,
			TotalSteps:   &total,
			URL:          url,
			SecondaryURL: secondaryURL,
		},
	}

	if err := pw.UpdateActivity(ctx, slug, req); err != nil {
		log.Error("failed to update activity", "slug", slug, "error", err)
		return err
	}
	log.Info("updated activity", "slug", slug, "step", "1/3", "state", "Syncing...")
	return nil
}

func (h *Handler) handleSyncSucceeded(ctx context.Context, userKey string, log *slog.Logger, p *argocdPayload) error {
	slug := slugForApp(p.App)

	unlock := h.lockApp(userKey, p.App)
	defer unlock()

	app, exists, err := h.loadApp(ctx, userKey, p.App)
	if err != nil {
		log.Error("failed to load app state", "app", p.App, "error", err)
		return nil
	}

	if exists && h.overdue(app) {
		if err := h.materialize(ctx, log, userKey, p.App, app, "overdue sync-succeeded"); err != nil {
			return err
		}
	}

	// Tracked and still in grace period - just advance step, don't touch PushWard.
	// The grace timer may live on a replica that is gone, so this one arms a
	// backstop. sync-running re-arms its own timer, and every other event ends
	// the grace period, so this is the only path that needs one.
	if exists && app.Pending {
		app.Step = 2
		if err := h.saveApp(ctx, userKey, p.App, app); err != nil {
			log.Error("failed to save app state", "app", p.App, "error", err)
		}
		h.armBackstop(log, userKey, p.App, app)
		log.Info("sync succeeded (grace period)", "slug", slug, "app", p.App)
		return nil
	}

	// Untracked (bridge restart) with a grace period. Both outcomes return
	// without talking to PushWard, so this sits above the client lookup.
	if gracePeriod := h.config.SyncGracePeriod; !exists && gracePeriod > 0 {
		// If deployed already arrived (out-of-order events), this is a no-op.
		if h.hasTombstone(ctx, userKey, p.App) {
			log.Info("skipped no-op sync (deployed arrived first)", "slug", slug, "app", p.App)
			return nil
		}

		// Start grace period at step 2, so a quick deployed event can skip ahead
		app = &trackedAppState{
			Slug:         slug,
			Revision:     p.Revision,
			RepoURL:      p.RepoURL,
			Step:         2,
			Pending:      true,
			PendingSince: time.Now().UnixMilli(),
		}
		if err := h.saveApp(ctx, userKey, p.App, app); err != nil {
			log.Error("failed to save app state", "app", p.App, "error", err)
		}
		h.mu.Lock()
		h.armGrace(userKey, p.App, gracePeriod)
		h.mu.Unlock()
		log.Info("sync succeeded (untracked, grace period)", "slug", slug, "app", p.App)
		return nil
	}

	pw := h.clients.Get(userKey)

	if !exists {
		// No grace period - create and send step 2 (original behavior)
		app = &trackedAppState{
			Slug:     slug,
			Revision: p.Revision,
			RepoURL:  p.RepoURL,
			Step:     2,
		}
		if err := h.saveApp(ctx, userKey, p.App, app); err != nil {
			log.Error("failed to save app state", "app", p.App, "error", err)
		}

		endedTTL := int(h.config.CleanupDelay.Seconds())
		staleTTL := int(h.config.StaleTimeout.Seconds())
		if err := pw.CreateActivity(ctx, slug, p.App, overrides.FromContext(ctx).PriorityOr(h.config.Priority), endedTTL, staleTTL); err != nil {
			log.Error("failed to create activity", "slug", slug, "error", err)
			h.deleteApp(ctx, log, userKey, p.App)
			return err
		}
		log.Info("created activity (untracked sync-succeeded)", "slug", slug, "app", p.App)
	} else {
		app.Step = 2
		if err := h.saveApp(ctx, userKey, p.App, app); err != nil {
			log.Error("failed to save app state", "app", p.App, "error", err)
		}
	}

	step := 2
	total := totalSteps
	url, secondaryURL := h.contentURLs(p.App, p.RepoURL, p.Revision)
	req := pushward.UpdateRequest{
		State: pushward.StateOngoing,
		Content: pushward.Content{
			Template:     "steps",
			Progress:     float64(step) / float64(total),
			State:        "Rolling out...",
			Icon:         "arrow.triangle.2.circlepath",
			Subtitle:     "ArgoCD" + text.SepDot + p.App,
			AccentColor:  pushward.ColorBlue,
			CurrentStep:  &step,
			TotalSteps:   &total,
			URL:          url,
			SecondaryURL: secondaryURL,
		},
	}

	if err := pw.UpdateActivity(ctx, slug, req); err != nil {
		log.Error("failed to update activity", "slug", slug, "error", err)
		return err
	}
	log.Info("updated activity", "slug", slug, "step", "2/3", "state", "Rolling out...")
	return nil
}

func (h *Handler) handleDeployed(ctx context.Context, userKey string, log *slog.Logger, p *argocdPayload) error {
	slug := slugForApp(p.App)
	tk := timerKey(userKey, p.App)

	unlock := h.lockApp(userKey, p.App)
	defer unlock()

	app, exists, err := h.loadApp(ctx, userKey, p.App)
	if err != nil {
		log.Error("failed to load app state", "app", p.App, "error", err)
		return nil
	}

	// Past its grace period the sync was not a no-op: it gets its activity, and
	// the tracked path below ends it.
	if exists && h.overdue(app) {
		if err := h.materialize(ctx, log, userKey, p.App, app, "overdue deployed"); err != nil {
			return err
		}
	}

	// Completed during grace period - no-op sync, skip entirely
	if exists && app.Pending {
		h.mu.Lock()
		if ge, ok := h.graceTimers[tk]; ok {
			ge.timer.Stop()
			delete(h.graceTimers, tk)
		}
		h.mu.Unlock()
		h.deleteApp(ctx, log, userKey, p.App)

		// Record tombstone so a late sync-succeeded is also skipped
		if h.config.SyncGracePeriod > 0 {
			h.setTombstone(ctx, log, userKey, p.App)
		}

		log.Info("skipped no-op sync", "slug", slug, "app", p.App)
		return nil
	}

	if !exists {
		// Untracked deployed
		if h.config.SyncGracePeriod > 0 {
			h.setTombstone(ctx, log, userKey, p.App)
			log.Info("recorded untracked deployed", "slug", slug, "app", p.App)
			return nil
		}

		// No grace period - create and immediately end (original behavior)
		app = &trackedAppState{
			Slug:     slug,
			Revision: p.Revision,
			RepoURL:  p.RepoURL,
			Step:     3,
		}
		if err := h.saveApp(ctx, userKey, p.App, app); err != nil {
			log.Error("failed to save app state", "app", p.App, "error", err)
		}

		pw := h.clients.Get(userKey)
		endedTTL := int(h.config.CleanupDelay.Seconds())
		staleTTL := int(h.config.StaleTimeout.Seconds())
		if err := pw.CreateActivity(ctx, slug, p.App, overrides.FromContext(ctx).PriorityOr(h.config.Priority), endedTTL, staleTTL); err != nil {
			log.Error("failed to create activity", "slug", slug, "error", err)
			h.deleteApp(ctx, log, userKey, p.App)
			return err
		}
		log.Info("created activity (untracked deployed)", "slug", slug, "app", p.App)
	} else {
		app.Step = 3
		if err := h.saveApp(ctx, userKey, p.App, app); err != nil {
			log.Error("failed to save app state", "app", p.App, "error", err)
		}
	}

	step := 3
	total := totalSteps
	url, secondaryURL := h.contentURLs(p.App, app.RepoURL, app.Revision)
	content := pushward.Content{
		Template:     "steps",
		Progress:     1.0,
		State:        "Deployed",
		Icon:         "checkmark.circle.fill",
		Subtitle:     "ArgoCD" + text.SepDot + p.App,
		AccentColor:  pushward.ColorGreen,
		CurrentStep:  &step,
		TotalSteps:   &total,
		URL:          url,
		SecondaryURL: secondaryURL,
	}

	h.ender.ScheduleEnd(userKey, p.App, slug, content)
	log.Info("scheduled end", "slug", slug, "state", "Deployed")
	return nil
}

// errorPreamble loads app state, clears grace timers if pending, and ensures
// an activity exists on PushWard. It is the shared entry path for
// handleSyncFailed and handleHealthDegraded.
type errorPreambleResult struct {
	slug        string
	currentStep int
	exists      bool
	wasPending  bool
}

// loadedApp lets a caller that already read app state under the per-app lock
// hand it to errorPreamble, avoiding a redundant DB round-trip for the same row.
type loadedApp struct {
	app    *trackedAppState
	exists bool
}

func (h *Handler) errorPreamble(ctx context.Context, userKey string, log *slog.Logger, p *argocdPayload, event string, pre *loadedApp) (*errorPreambleResult, error) {
	slug := slugForApp(p.App)
	tk := timerKey(userKey, p.App)

	var (
		app    *trackedAppState
		exists bool
	)
	if pre != nil {
		app, exists = pre.app, pre.exists
	} else {
		var err error
		app, exists, err = h.loadApp(ctx, userKey, p.App)
		if err != nil {
			log.Error("failed to load app state", "app", p.App, "error", err)
			// Surface the error (not nil,nil) so the caller propagates it as a
			// 502 and ArgoCD retries - otherwise a transient DB read silently
			// drops the sync-failed / health-degraded alert (the most important
			// class).
			return nil, err
		}
	}
	currentStep := 1
	wasPending := false
	if exists {
		currentStep = app.Step
		wasPending = app.Pending
		if app.Pending {
			h.mu.Lock()
			if ge, ok := h.graceTimers[tk]; ok {
				ge.timer.Stop()
				delete(h.graceTimers, tk)
			}
			h.mu.Unlock()
			app.Pending = false
			app.PendingSince = 0
			if err := h.saveApp(ctx, userKey, p.App, app); err != nil {
				log.Error("failed to save app state", "app", p.App, "error", err)
			}
		}
	} else {
		app = &trackedAppState{
			Slug:     slug,
			Revision: p.Revision,
			RepoURL:  p.RepoURL,
			Step:     1,
		}
		if err := h.saveApp(ctx, userKey, p.App, app); err != nil {
			log.Error("failed to save app state", "app", p.App, "error", err)
		}
	}

	// Create activity if untracked or was pending (activity never created on PushWard)
	if !exists || wasPending {
		pw := h.clients.Get(userKey)
		endedTTL := int(h.config.CleanupDelay.Seconds())
		staleTTL := int(h.config.StaleTimeout.Seconds())
		if err := pw.CreateActivity(ctx, slug, p.App, overrides.FromContext(ctx).PriorityOr(h.config.Priority), endedTTL, staleTTL); err != nil {
			log.Error("failed to create activity", "slug", slug, "error", err)
			h.deleteApp(ctx, log, userKey, p.App)
			return nil, err
		}
		log.Info("created activity ("+event+")", "slug", slug, "app", p.App)
	}

	return &errorPreambleResult{
		slug:        slug,
		currentStep: currentStep,
		exists:      exists,
		wasPending:  wasPending,
	}, nil
}

func (h *Handler) handleSyncFailed(ctx context.Context, userKey string, log *slog.Logger, p *argocdPayload) error {
	unlock := h.lockApp(userKey, p.App)
	defer unlock()

	res, err := h.errorPreamble(ctx, userKey, log, p, "sync-failed", nil)
	if res == nil {
		return err
	}

	total := totalSteps
	url, secondaryURL := h.contentURLs(p.App, p.RepoURL, p.Revision)
	content := pushward.Content{
		Template:     "steps",
		Progress:     float64(res.currentStep) / float64(total),
		State:        "Sync Failed",
		Icon:         "xmark.circle.fill",
		Subtitle:     "ArgoCD" + text.SepDot + p.App,
		AccentColor:  pushward.ColorRed,
		CurrentStep:  &res.currentStep,
		TotalSteps:   &total,
		URL:          url,
		SecondaryURL: secondaryURL,
	}

	h.ender.ScheduleEnd(userKey, p.App, res.slug, content)
	log.Info("scheduled end", "slug", res.slug, "state", "Sync Failed")
	return nil
}

func (h *Handler) handleHealthDegraded(ctx context.Context, userKey string, log *slog.Logger, p *argocdPayload) error {
	slug := slugForApp(p.App)

	unlock := h.lockApp(userKey, p.App)
	defer unlock()

	// Transient degradation during rolling update (step 2, tracked, not pending):
	// must check before errorPreamble which would create an activity.
	app, exists, err := h.loadApp(ctx, userKey, p.App)
	if err != nil {
		log.Error("failed to load app state", "app", p.App, "error", err)
		// Surface as 502 so ArgoCD retries; otherwise a transient DB read here
		// swallows the degraded alert before errorPreamble even runs.
		return err
	}
	isTransient := exists && !app.Pending && app.Step == 2

	if isTransient {
		pw := h.clients.Get(userKey)
		step := 2
		total := totalSteps
		url, secondaryURL := h.contentURLs(p.App, p.RepoURL, p.Revision)
		req := pushward.UpdateRequest{
			State: pushward.StateOngoing,
			Content: pushward.Content{
				Template:     "steps",
				Progress:     float64(step) / float64(total),
				State:        "Degraded",
				Icon:         "exclamationmark.triangle.fill",
				Subtitle:     "ArgoCD" + text.SepDot + p.App,
				AccentColor:  pushward.ColorOrange,
				CurrentStep:  &step,
				TotalSteps:   &total,
				URL:          url,
				SecondaryURL: secondaryURL,
			},
		}
		if err := pw.UpdateActivity(ctx, slug, req); err != nil {
			log.Error("failed to update activity", "slug", slug, "error", err)
			return err
		}
		log.Info("updated activity (transient degraded)", "slug", slug, "step", "2/3", "state", "Degraded")
		return nil
	}

	// Reuse the app state already loaded above (under the lock) so errorPreamble
	// doesn't re-read the same row from the DB.
	res, err := h.errorPreamble(ctx, userKey, log, p, "health-degraded", &loadedApp{app: app, exists: exists})
	if res == nil {
		return err
	}

	total := totalSteps
	url, secondaryURL := h.contentURLs(p.App, p.RepoURL, p.Revision)
	content := pushward.Content{
		Template:     "steps",
		Progress:     float64(res.currentStep) / float64(total),
		State:        "Degraded",
		Icon:         "exclamationmark.triangle.fill",
		Subtitle:     "ArgoCD" + text.SepDot + p.App,
		AccentColor:  pushward.ColorOrange,
		CurrentStep:  &res.currentStep,
		TotalSteps:   &total,
		URL:          url,
		SecondaryURL: secondaryURL,
	}

	h.ender.ScheduleEnd(userKey, p.App, res.slug, content)
	log.Info("scheduled end", "slug", res.slug, "state", "Degraded")
	return nil
}

// graceExpired is called when the sync grace period expires. It creates
// the activity and sends an update for whatever step the sync is currently at.
func (h *Handler) graceExpired(ge *graceEntry) {
	userKey, appName := ge.userKey, ge.appName
	tk := timerKey(userKey, appName)
	log := slog.With("tenant", auth.KeyHash(userKey))

	unlock := h.lockApp(userKey, appName)
	defer unlock()

	// A timer replaced or stopped after it fired no longer speaks for the
	// app: whoever replaced or removed it owns the pending sync now.
	h.mu.Lock()
	current := h.graceTimers[tk] == ge
	h.mu.Unlock()
	if !current {
		return
	}

	// Bound every DB and API call so a slow or unreachable backend cannot hold
	// the per-app lock indefinitely and wedge all concurrent webhooks for this
	// app. 15s comfortably covers the DB round-trips plus the activity calls.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	app, ok, err := h.loadApp(ctx, userKey, appName)
	if err != nil {
		log.Error("failed to load app state, re-arming grace retry", "app", appName, "error", err)
		// The timer already fired; without re-arming, a transient DB error here
		// would leave the app pending until another webhook promotes it. Re-arm
		// only while the entry is still ours: a webhook that resolved the app,
		// or StopAll on shutdown, removed it.
		h.mu.Lock()
		if h.graceTimers[tk] == ge {
			ge.timer = time.AfterFunc(5*time.Second, func() { h.graceExpired(ge) })
		}
		h.mu.Unlock()
		return
	}
	if !ok || !app.Pending {
		// No longer pending (a webhook resolved it); drop the dead timer entry.
		h.mu.Lock()
		if h.graceTimers[tk] == ge {
			delete(h.graceTimers, tk)
		}
		h.mu.Unlock()
		return
	}
	if err := h.materialize(ctx, log, userKey, appName, app, "grace expired"); err != nil {
		return
	}
	slug := app.Slug
	step := app.Step
	revision := app.Revision
	repoURL := app.RepoURL

	pw := h.clients.Get(userKey)

	var stateText string
	switch step {
	case 1:
		stateText = "Syncing..."
	case 2:
		stateText = "Rolling out..."
	default:
		stateText = fmt.Sprintf("Step %d", step)
	}

	total := totalSteps
	url, secondaryURL := h.contentURLs(appName, repoURL, revision)
	req := pushward.UpdateRequest{
		State: pushward.StateOngoing,
		Content: pushward.Content{
			Template:     "steps",
			Progress:     float64(step) / float64(total),
			State:        stateText,
			Icon:         "arrow.triangle.2.circlepath",
			Subtitle:     "ArgoCD" + text.SepDot + appName,
			AccentColor:  pushward.ColorBlue,
			CurrentStep:  &step,
			TotalSteps:   &total,
			URL:          url,
			SecondaryURL: secondaryURL,
		},
	}

	if err := pw.UpdateActivity(ctx, slug, req); err != nil {
		log.Error("failed to update activity", "slug", slug, "error", err)
		return
	}
	log.Info("updated activity", "slug", slug, "step", fmt.Sprintf("%d/%d", step, total), "state", stateText)
}
