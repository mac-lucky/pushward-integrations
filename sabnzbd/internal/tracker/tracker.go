package tracker

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/mac-lucky/pushward-integrations/sabnzbd/internal/config"
	"github.com/mac-lucky/pushward-integrations/sabnzbd/internal/sabnzbd"
	sharedauth "github.com/mac-lucky/pushward-integrations/shared/auth"
	sharedconfig "github.com/mac-lucky/pushward-integrations/shared/config"
	"github.com/mac-lucky/pushward-integrations/shared/pushward"
	"github.com/mac-lucky/pushward-integrations/shared/text"
)

const (
	slug      = "sabnzbd"
	seriesKey = "Speed" // timeline values/units/history map key

	// Mode keys for the change-detection guard. These are the semantic dedup
	// keys - different from the human-readable state string passed to send(),
	// which for downloads is "%.1f MB/s" and would defeat speed bucketing.
	modeDownloading = "downloading"
	modePaused      = "paused"
	modePropagating = "propagating"

	// Change-detection thresholds for the polling loops. Send when any
	// threshold is crossed, otherwise skip until heartbeatInterval elapses so
	// the server's stale_ttl doesn't auto-end the activity.
	heartbeatInterval  = 30 * time.Second
	progressChangeFrac = 0.02

	// A propagation hold is static and can run for the user's whole configured
	// delay, so the 30s heartbeat above would spend hundreds of pushes saying
	// nothing. Resend just often enough to outrun stale_ttl instead.
	propagationHeartbeatMax = 5 * time.Minute

	// SABnzbd derives the release time from the NZB's average article date, so
	// an NZB dated in the future never clears. Without a cap the tracker would
	// poll it forever and, because it stays active, drop every later webhook
	// until the process restarts.
	maxPropagationHold = 2 * time.Hour

	// A SABnzbd restart answers again within a minute; one gone for longer
	// most likely shut itself down after its queue finished.
	maxHistoryOutage = 5 * time.Minute
)

var ppStatuses = map[string]bool{
	"Queued":     true,
	"QuickCheck": true,
	"Verifying":  true,
	"Repairing":  true,
	"Fetching":   true,
	"Extracting": true,
	"Moving":     true,
	"Running":    true,
}

var ppIcons = map[string]string{
	"Verifying":  "checkmark.shield",
	"Repairing":  "wrench.and.screwdriver",
	"Extracting": "archivebox",
	"Moving":     "folder",
}

type Tracker struct {
	cfg    *config.Config
	sab    *sabnzbd.Client
	pw     *pushward.Client
	mu     sync.Mutex // guards active
	active bool
	wg     sync.WaitGroup
	// historySent, maxSlots, propagatingSince and the last* fields are owned by
	// the tracker goroutine; do not access from other goroutines.
	historySent  bool
	maxSlots     int
	lastProgress float64
	lastSpeedMB  float64
	lastMode     string
	lastSubtitle string
	lastSendTime time.Time
	// Zero whenever the queue is not held; otherwise when the hold started.
	propagatingSince time.Time
	// sessionStart is when this session began: history entries finished
	// before it are not the session's jobs.
	sessionStart time.Time
	shuttingDown atomic.Bool
}

func New(cfg *config.Config, sab *sabnzbd.Client, pw *pushward.Client) *Tracker {
	return &Tracker{cfg: cfg, sab: sab, pw: pw}
}

// Cleanup ends any stale activity left over from a previous run (e.g. crash).
func (t *Tracker) Cleanup(ctx context.Context) {
	req := pushward.UpdateRequest{
		State:   pushward.StateEnded,
		Content: pushward.Content{Template: t.cfg.SABnzbd.Template, Progress: 0, State: "Dismissed"},
		// The card is provably stale - it survived a crash and says so - and
		// without this it lingers on the Lock Screen for another cleanup_delay
		// after every restart.
		DismissalTTL: pushward.IntPtr(0),
	}
	if req.Content.Template == pushward.TemplateQueue {
		// A queue needs a row, even to end; a card left from another template has none.
		req.Content.Rows = []pushward.QueueRow{{Label: "Dismissed", Status: pushward.QueueRowDone}}
	}
	if err := t.pw.UpdateActivity(ctx, slug, req); err != nil {
		slog.Info("no stale activity to clean up")
		return
	}
	slog.Info("cleaned up stale activity from previous run")
}

// ResumeIfActive checks SABnzbd for in-progress downloads or post-processing
// and starts tracking if found. Returns true if tracking was resumed.
func (t *Tracker) ResumeIfActive(ctx context.Context) bool {
	queue, err := t.sab.GetQueue(ctx)
	if err != nil {
		slog.Warn("failed to check SABnzbd queue on startup", "error", err)
		return false
	}

	mb, _ := strconv.ParseFloat(queue.MB, 64)
	// Deliberately not queueHasWork: that would latch propagatingSince, which
	// is owned by the tracker goroutine (see the field comment on Tracker).
	// This runs on the main goroutine before that goroutine exists, and
	// track() resets the latch anyway. A raw, stateless read is the right check.
	propagating := queue.Propagating()
	if (queue.Status != sabnzbd.StatusIdle && mb > 0) || propagating > 0 {
		slog.Info("active download found on startup, resuming tracking", "status", queue.Status, "total_mb", mb, "propagating", propagating)
		t.mu.Lock()
		t.active = true
		t.mu.Unlock()
		t.launchTracker(ctx, true)
		return true
	}

	ppStatus, _, err := t.getPPStatus(ctx)
	if err != nil {
		slog.Warn("failed to fetch history", "error", err)
	}
	if ppStatus != "" {
		slog.Info("active post-processing found on startup, resuming tracking", "status", ppStatus)
		t.mu.Lock()
		t.active = true
		t.mu.Unlock()
		t.launchTracker(ctx, true)
		return true
	}

	return false
}

// Wait marks the tracker as shutting down and blocks until all active
// tracking goroutines finish. After Wait is called, launchTracker is a no-op.
func (t *Tracker) Wait() {
	t.shuttingDown.Store(true)
	t.wg.Wait()
}

// WebhookHandler returns the HTTP handler for POST /webhook. The returned
// handler launches tracking goroutines on the provided lifecycle context - not
// the request context, which is cancelled when the HTTP response completes.
func (t *Tracker) WebhookHandler(lifecycleCtx context.Context) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)

		// Webhook secret validation
		if t.cfg.SABnzbd.WebhookSecret != "" {
			if !sharedauth.CheckHeader(r, "X-Webhook-Secret", t.cfg.SABnzbd.WebhookSecret) {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}

		t.mu.Lock()
		if t.active {
			t.mu.Unlock()
			slog.Info("tracking already active, skipping webhook")
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprintln(w, `{"status":"already_tracking"}`)
			return
		}
		t.active = true
		t.mu.Unlock()

		slog.Info("webhook received, starting tracker")
		t.launchTracker(lifecycleCtx, false)

		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintln(w, `{"status":"tracking_started"}`)
	}
}

func (t *Tracker) launchTracker(ctx context.Context, resumed bool) {
	if t.shuttingDown.Load() {
		t.mu.Lock()
		t.active = false
		t.mu.Unlock()
		slog.Info("tracker shutting down, skipping launch")
		return
	}
	t.wg.Add(1)
	go func() {
		defer t.wg.Done()
		defer func() {
			t.mu.Lock()
			t.active = false
			t.mu.Unlock()
		}()
		t.track(ctx, resumed)
	}()
}

func (t *Tracker) applyTimelineSpeed(content *pushward.Content, sample float64) {
	content.Value = map[string]float64{seriesKey: sample}
	content.Units = map[string]string{seriesKey: "MB/s"}
	t.cfg.SABnzbd.Timeline.Apply(content)
}

// timelineSample returns the sample value to emit for timeline ticks. Non-
// download callers pass value=nil; the server requires a labeled value map
// on every timeline update, so we substitute 0.
func timelineSample(value *float64) float64 {
	if value != nil {
		return *value
	}
	return 0
}

// buildSeedHistory returns a bootstrap history for the first non-zero sample,
// or nil when history has already been seeded or sample is 0. It does NOT flip
// t.historySent - callers commit that only after the send succeeds, so a failed
// first tick doesn't consume the one-shot seed without ever delivering it.
func (t *Tracker) buildSeedHistory(sample float64) map[string][]pushward.HistoryPoint {
	if t.historySent || sample <= 0 {
		return nil
	}
	now := time.Now().Unix()
	return map[string][]pushward.HistoryPoint{
		seriesKey: {
			{Timestamp: now - 10, Value: sample},
			{Timestamp: now - 5, Value: sample},
		},
	}
}

// positiveRemaining passes a pointer through only when it points to a positive
// value, so zero/negative remaining times don't land in the payload.
func positiveRemaining(p *int) *int {
	if p == nil || *p <= 0 {
		return nil
	}
	return p
}

// liveProgress derives the generic template's live_progress + end_date pair from
// the current ETA. When there is a genuine positive remaining time, iOS
// interpolates the bar toward end_date and shows a counting-down ETA between
// pushes. It returns (false, nil) for a generic frame without a positive ETA so
// a prior live_progress=true is explicitly cleared (the server preserves omitted
// fields under merge-patch), and (nil, nil) off the generic template. The server
// also accepts the field on steps, but there the window spans the current step
// only, and this bridge has no per-step deadline to anchor it with.
func liveProgress(template string, remainingSeconds *int) (*bool, *int64) {
	if template != pushward.TemplateGeneric {
		return nil, nil
	}
	if rem := positiveRemaining(remainingSeconds); rem != nil {
		return pushward.BoolPtr(true), pushward.Int64Ptr(time.Now().Unix() + int64(*rem))
	}
	return pushward.BoolPtr(false), nil
}

func (t *Tracker) sendSeed(ctx context.Context, progress float64, state, icon, accentColor string, remainingSeconds *int, subtitle string, activityState string, value *float64) error {
	template := t.cfg.SABnzbd.Template
	content := pushward.Content{
		Template:      template,
		Progress:      progress,
		State:         state,
		Icon:          icon,
		Subtitle:      subtitle,
		AccentColor:   accentColor,
		RemainingTime: positiveRemaining(remainingSeconds),
	}
	seeded := false
	if template == pushward.TemplateTimeline {
		sample := timelineSample(value)
		t.applyTimelineSpeed(&content, sample)
		if h := t.buildSeedHistory(sample); h != nil {
			content.History = h
			seeded = true
		}
	}
	content.LiveProgress, content.EndDate = liveProgress(template, remainingSeconds)
	if template == pushward.TemplateQueue {
		// The bridge waits out post-processing and ends the card itself, so the
		// server's auto-end must not end it when the last download is done.
		content.Rows, content.Subtitle = t.queueFrame(ctx, state, remainingSeconds)
		if len(content.Rows) == 0 {
			content.Rows = []pushward.QueueRow{{Label: state, Status: pushward.QueueRowPending}}
		}
		content.State, content.RemainingTime = "", nil
		content.Order, content.RowProgress, content.AutoEnd = pushward.QueueOrderStatus, pushward.QueueRowProgressBar, pushward.BoolPtr(false)
	}

	if err := t.pw.UpdateActivity(ctx, slug, pushward.UpdateRequest{
		State:   activityState,
		Content: content,
	}); err != nil {
		return err
	}
	if seeded {
		t.historySent = true
	}
	return nil
}

// sendPatchOption tweaks the PatchRequest send builds, for the top-level fields
// that are not part of the content frame.
type sendPatchOption func(*pushward.PatchRequest)

// dismissImmediately clears the card off the Lock Screen as the end frame lands
// rather than letting it linger for cleanup_delay.
func dismissImmediately(r *pushward.PatchRequest) { r.DismissalTTL = pushward.IntPtr(0) }

// send issues a merge-patch tick. It returns the PatchActivity error so callers
// can avoid recording dedup state for an update the server never received
// (e.g. retries exhausted or the circuit breaker is open).
func (t *Tracker) send(ctx context.Context, progress float64, state, icon, accentColor string, remainingSeconds *int, subtitle string, activityState string, value *float64, opts ...sendPatchOption) error {
	template := t.cfg.SABnzbd.Template
	contentPatch := &pushward.ContentPatch{
		Progress:      pushward.Float64Ptr(progress),
		State:         pushward.StringPtr(state),
		AccentColor:   pushward.StringPtr(accentColor),
		RemainingTime: positiveRemaining(remainingSeconds),
	}
	if icon != "" {
		contentPatch.Icon = pushward.StringPtr(icon)
	}
	if subtitle != "" {
		contentPatch.Subtitle = pushward.StringPtr(subtitle)
	}
	seeded := false
	if template == pushward.TemplateTimeline {
		sample := timelineSample(value)
		contentPatch.Value = map[string]float64{seriesKey: sample}
		if h := t.buildSeedHistory(sample); h != nil {
			contentPatch.History = h
			seeded = true
		}
	}
	contentPatch.LiveProgress, contentPatch.EndDate = liveProgress(template, remainingSeconds)
	if template == pushward.TemplateQueue {
		var sub string
		contentPatch.Rows, sub = t.queueFrame(ctx, state, remainingSeconds)
		contentPatch.Subtitle = pushward.StringPtr(sub)
		contentPatch.Progress, contentPatch.State, contentPatch.RemainingTime = nil, nil, nil
	}

	req := pushward.PatchRequest{
		State:   activityState,
		Content: contentPatch,
	}
	for _, opt := range opts {
		opt(&req)
	}
	if err := t.pw.PatchActivity(ctx, slug, req); err != nil {
		slog.Error("failed to send update", "error", err)
		return err
	}
	if seeded {
		t.historySent = true
	}
	return nil
}

func (t *Tracker) track(ctx context.Context, resumed bool) {
	t.historySent = false
	t.maxSlots = 0
	t.lastProgress = 0
	t.lastSpeedMB = 0
	t.lastMode = ""
	t.lastSubtitle = ""
	t.lastSendTime = time.Time{}
	t.propagatingSince = time.Time{}

	t.sessionStart = time.Now()
	sessionStart := t.sessionStart

	endedTTL := int(t.cfg.PushWard.CleanupDelay.Seconds())
	staleTTL := int(t.cfg.PushWard.StaleTimeout.Seconds())
	if err := t.pw.CreateActivity(ctx, slug, "SABnzbd", t.cfg.PushWard.Priority, endedTTL, staleTTL, t.cfg.PushWard.CreateOptions()...); err != nil {
		slog.Error("failed to create activity", "error", err)
		return
	}

	// Phase 1: Wait for SABnzbd to start downloading. The "Starting..." frame
	// is the session seed - subsequent ticks merge-patch against it.
	slog.Info("waiting for download to start")
	if err := t.sendSeed(ctx, 0.0, "Starting...", "arrow.down.circle", pushward.ColorBlue, nil, "", pushward.StateOngoing, nil); err != nil {
		slog.Error("failed to seed activity", "error", err)
		return
	}

	if !t.waitForQueueActive(ctx, 12) {
		// The queue can be idle because the item is already in post-processing
		// (resumed mid-unpack); waitForQueueActive only inspects the queue. Only
		// give up when there is also no active post-processing - otherwise fall
		// through to the main loop, which tracks the unpack and ends with the
		// real completion summary.
		if !t.workAtStart(ctx) {
			slog.Warn("SABnzbd never started downloading, giving up")
			// Nothing happened, so there is nothing to come back and read.
			_ = t.send(ctx, 0.0, "No downloads", "checkmark.circle.fill", pushward.ColorGreen, nil, "", pushward.StateEnded, nil, dismissImmediately)
			return
		}
		slog.Info("work found after an idle queue, tracking it")
	}

	var totalPPElapsed time.Duration

	// Main loop: download -> post-processing -> check for more
	for {
		// Download phase
		t.trackDownloads(ctx)

		// Post-processing phase
		ppDuration := t.trackPostProcessing(ctx)
		totalPPElapsed += ppDuration

		// Check if queue has more downloads
		if !t.waitForQueueActive(ctx, 10) {
			break
		}
		slog.Info("more downloads in queue, continuing")
	}

	ppSecs := int(totalPPElapsed.Seconds())

	totalBytes, totalDownloadTime, latestName := t.getCompletedSummary(ctx, sessionStart)
	totalMB := float64(totalBytes) / (1024 * 1024)

	avgSpeed := float64(0)
	if totalDownloadTime > 0 {
		avgSpeed = totalMB / float64(totalDownloadTime)
	}

	// Build state line: "1.2 GB · 45 MB/s avg · unpack 1m 30s"
	// (icon already conveys "done", no need for a "Done" prefix)
	var stateParts []string
	if totalMB > 0 {
		stateParts = append(stateParts, formatSize(totalMB))
	}
	if avgSpeed > 0 {
		stateParts = append(stateParts, fmt.Sprintf("%.0f MB/s avg", avgSpeed))
	}
	if ppSecs > 0 {
		stateParts = append(stateParts, fmt.Sprintf("unpack %s", formatDuration(ppSecs)))
	}
	stateStr := strings.Join(stateParts, text.SepDot)

	subtitle := text.Truncate(latestName, 30)

	slog.Info("complete", "total_mb", totalMB, "pp_secs", ppSecs, "avg_speed_mb", avgSpeed, "state", stateStr, "subtitle", subtitle)

	// Keep the "Speed" series so the server retains the accumulated download
	// history. Switching series keys here would cause AccumulateHistory to
	// prune the prior series and leave the chart with only the final points.
	// Download is done, so the final sample is 0 - chart tapers to zero.
	finalContent := pushward.Content{
		Template:    t.cfg.SABnzbd.Template,
		Progress:    1.0,
		State:       stateStr,
		Icon:        "checkmark.circle.fill",
		AccentColor: pushward.ColorGreen,
		Subtitle:    subtitle,
	}
	if t.cfg.SABnzbd.Template == pushward.TemplateTimeline {
		t.applyTimelineSpeed(&finalContent, 0)
	}
	// Download is done: clear any live_progress carried over from the last
	// downloading tick so the completed frame renders a static full bar.
	finalContent.LiveProgress, finalContent.EndDate = liveProgress(t.cfg.SABnzbd.Template, nil)
	if t.cfg.SABnzbd.Template == pushward.TemplateQueue {
		// The summary moves to the subtitle; the rows say what finished and what failed.
		finalContent.Rows, finalContent.Subtitle = t.queueFrame(ctx, stateStr, nil)
		finalContent.State = ""
	}

	// Two-phase end: ONGOING with final content -> short display -> ENDED
	if resumed {
		req := pushward.UpdateRequest{State: pushward.StateEnded, Content: finalContent}
		if err := t.pw.UpdateActivity(ctx, slug, req); err != nil {
			slog.Error("failed to send final update", "error", err)
		}
		slog.Info("tracking complete (resumed, skipping two-phase end)")
	} else {
		endDelay := t.cfg.PushWard.EndDelay
		displayTime := t.cfg.PushWard.EndDisplayTime

		// Phase 1: ONGOING with final content (push-update token delivers it)
		select {
		case <-ctx.Done():
			return
		case <-time.After(endDelay):
		}
		req := pushward.UpdateRequest{State: pushward.StateOngoing, Content: finalContent}
		if err := t.pw.UpdateActivity(ctx, slug, req); err != nil {
			slog.Error("failed to send final update", "error", err)
		}
		slog.Info("two-phase end: sent ONGOING with final content", "display_time", displayTime)

		// Phase 2: ENDED (dismisses Live Activity)
		select {
		case <-ctx.Done():
			return
		case <-time.After(displayTime):
		}
		req = pushward.UpdateRequest{State: pushward.StateEnded, Content: finalContent}
		if err := t.pw.UpdateActivity(ctx, slug, req); err != nil {
			slog.Error("failed to send final update", "error", err)
		}
		slog.Info("tracking complete")
	}
}

// waitForQueueActive polls the queue for up to maxPolls iterations waiting for
// an active download. Returns true if the queue became active.
func (t *Tracker) waitForQueueActive(ctx context.Context, maxPolls int) bool {
	interval := t.cfg.Polling.Interval
	maxBackoff := 5 * interval
	consecutiveErrs := 0

	timer := time.NewTimer(0) // fire immediately on first iteration
	defer timer.Stop()

	for i := 0; i < maxPolls; i++ {
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
		}

		queue, err := t.sab.GetQueue(ctx)
		if err != nil {
			consecutiveErrs++
			backoff := backoffDuration(consecutiveErrs, interval, maxBackoff)
			slog.Warn("failed to fetch queue", "error", err, "backoff", backoff)
			timer.Reset(backoff)
			continue
		}
		consecutiveErrs = 0

		// A propagation hold reads "Idle" and can run 15 minutes, far past maxPolls.
		if hasWork, _ := t.queueHasWork(queue); hasWork {
			return true
		}
		timer.Reset(interval)
	}
	return false
}

// workAtStart reports whether a session whose queue stayed idle has anything
// to track: post-processing in history, or a queue that became active. A
// failed history read is not "no post-processing", so it is retried, checking
// the queue too, until either answers; a SABnzbd that stays unreachable for
// the stale timeout releases the session.
func (t *Tracker) workAtStart(ctx context.Context) bool {
	interval := t.cfg.Polling.Interval
	since := time.Now()
	for errs := 1; ; errs++ {
		pp, _, err := t.getPPStatus(ctx)
		if err == nil {
			return pp != ""
		}
		if ctx.Err() != nil || time.Since(since) >= t.historyGiveUp() {
			slog.Warn("history unreachable at session start, giving up", "error", err, "since", since)
			return false
		}
		backoff := backoffDuration(errs, interval, 5*interval)
		slog.Warn("failed to fetch history at session start", "error", err, "backoff", backoff)
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
		if t.waitForQueueActive(ctx, 1) {
			return true
		}
	}
}

// trackDownloads polls the queue until it goes idle.
func (t *Tracker) trackDownloads(ctx context.Context) {
	slog.Info("tracking downloads")

	interval := t.cfg.Polling.Interval
	maxBackoff := 5 * interval
	consecutiveErrs := 0

	timer := time.NewTimer(0) // fire immediately on first iteration
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}

		queue, err := t.sab.GetQueue(ctx)
		if err != nil {
			consecutiveErrs++
			backoff := backoffDuration(consecutiveErrs, interval, maxBackoff)
			slog.Warn("failed to fetch queue", "error", err, "backoff", backoff)
			timer.Reset(backoff)
			continue
		}
		consecutiveErrs = 0

		if !t.sendDownloadProgress(ctx, queue) {
			break
		}
		timer.Reset(interval)
	}

	slog.Info("downloads finished")
}

// trackPostProcessing polls history for active PP statuses and sends updates.
// Returns total post-processing duration.
func (t *Tracker) trackPostProcessing(ctx context.Context) time.Duration {
	slog.Info("tracking post-processing")
	_ = t.send(ctx, 1.0, "Unpacking...", "archivebox", pushward.ColorOrange, nil, "", pushward.StateOngoing, nil)
	ppStart := time.Now()

	interval := t.cfg.Polling.Interval
	maxBackoff := 5 * interval
	consecutiveErrs := 0
	var errSince time.Time

	timer := time.NewTimer(interval)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return time.Since(ppStart)
		case <-timer.C:
		}

		ppStatus, ppName, err := t.getPPStatus(ctx)
		if err != nil {
			// Only a history that answers ends post-processing. A SABnzbd
			// that stays unreachable for a whole stale timeout releases the
			// session rather than holding it forever.
			if consecutiveErrs == 0 {
				errSince = time.Now()
			}
			consecutiveErrs++
			if time.Since(errSince) >= t.historyGiveUp() {
				slog.Warn("history unreachable for the stale timeout, ending post-processing", "since", errSince)
				break
			}
			backoff := backoffDuration(consecutiveErrs, interval, maxBackoff)
			slog.Warn("failed to fetch history", "error", err, "backoff", backoff)
			timer.Reset(backoff)
			continue
		}
		consecutiveErrs = 0
		if ppStatus == "" {
			break
		}
		icon := ppIcons[ppStatus]
		if icon == "" {
			icon = "archivebox"
		}
		subtitle := text.Truncate(ppName, 30)
		stateStr := ppStatus + "..."
		if t.shouldSend(1.0, 0, ppStatus, subtitle) {
			if err := t.send(ctx, 1.0, stateStr, icon, pushward.ColorOrange, nil, subtitle, pushward.StateOngoing, nil); err == nil {
				t.recordSent(1.0, 0, ppStatus, subtitle)
			}
		}
		timer.Reset(interval)
	}

	elapsed := time.Since(ppStart)
	slog.Info("post-processing finished", "elapsed", elapsed)
	return elapsed
}

func (t *Tracker) sendDownloadProgress(ctx context.Context, queue *sabnzbd.Queue) bool {
	status := queue.Status
	mbLeft, _ := strconv.ParseFloat(queue.MBLeft, 64)
	mbTotal, _ := strconv.ParseFloat(queue.MB, 64)
	speedKB, _ := strconv.ParseFloat(queue.KBPerSec, 64)
	speedMB := speedKB / 1024

	hasWork, propagating := t.queueHasWork(queue)
	if !hasWork {
		return false
	}

	progress := float64(0)
	if mbTotal > 0 {
		progress = (mbTotal - mbLeft) / mbTotal
	}

	// Build subtitle from current slot filename. When multiple downloads are
	// queued, show "X/Y · filename" where X is the current job's position
	// (computed from the max slot count observed across polls, since SABnzbd's
	// queue is FIFO and slot[0] is the one being downloaded).
	subtitle := formatSize(mbLeft)
	if len(queue.Slots) > 0 {
		if len(queue.Slots) > t.maxSlots {
			t.maxSlots = len(queue.Slots)
		}
		name := queue.Slots[0].Filename
		if t.maxSlots > 1 {
			current := t.maxSlots - len(queue.Slots) + 1
			prefix := fmt.Sprintf("%d/%d · ", current, t.maxSlots)
			subtitle = prefix + text.Truncate(name, 30-utf8.RuneCountInString(prefix))
		} else {
			subtitle = text.Truncate(name, 30)
		}
	}

	if status == sabnzbd.StatusPaused {
		if !t.shouldSend(progress, 0, modePaused, subtitle) {
			return true
		}
		if err := t.send(ctx, progress, "Paused", "pause.circle.fill", pushward.ColorBlue, nil, subtitle, pushward.StateOngoing, pushward.Float64Ptr(0)); err == nil {
			t.recordSent(progress, 0, modePaused, subtitle)
		}
		return true
	}

	// Gate on throughput, not on Status: that string is derived from throughput
	// anyway, and it oscillates Idle/Downloading as articles land, which would
	// flip the mode every poll and defeat the heartbeat below.
	if propagating && speedMB == 0 {
		// Nothing about a hold changes between polls, so shouldSend would fall
		// through to its 30s heartbeat and spend a push a minute saying the same
		// thing for the whole delay.
		if t.lastMode == modePropagating && time.Since(t.lastSendTime) < t.propagationHeartbeat() {
			return true
		}
		if err := t.send(ctx, progress, "Waiting for propagation", "clock.arrow.circlepath", pushward.ColorBlue, nil, subtitle, pushward.StateOngoing, pushward.Float64Ptr(0)); err == nil {
			t.recordSent(progress, 0, modePropagating, subtitle)
		}
		return true
	}

	remainingSeconds := parseTimeLeft(queue.TimeLeft)
	stateStr := fmt.Sprintf("%.1f MB/s", speedMB)

	// Skip redundant polls on a steady download. Heartbeat every heartbeatInterval
	// so the server's stale_ttl doesn't auto-end the activity, and so the capped
	// MaxHistoryStorage covers a longer wall-clock window.
	if !t.shouldSend(progress, speedMB, modeDownloading, subtitle) {
		return true
	}

	if err := t.send(ctx, progress, stateStr, "arrow.down.circle.fill", pushward.ColorBlue, remainingSeconds, subtitle, pushward.StateOngoing, pushward.Float64Ptr(speedMB)); err == nil {
		t.recordSent(progress, speedMB, modeDownloading, subtitle)
	}
	return true
}

// queueHasWork reports whether the queue still has anything worth tracking: an
// active download or a live propagation hold. propagating is returned alongside
// because sendDownloadProgress renders a hold differently from a download.
// Tracker goroutine only: propagationActive latches/resets propagatingSince.
func (t *Tracker) queueHasWork(queue *sabnzbd.Queue) (hasWork, propagating bool) {
	propagating = t.propagationActive(queue)
	mb, _ := strconv.ParseFloat(queue.MB, 64)
	hasWork = (queue.Status != sabnzbd.StatusIdle && mb > 0) || propagating
	return hasWork, propagating
}

// propagationActive reports whether the queue is held by the propagation delay
// and the hold is still worth waiting out. It latches the start on first sight
// and gives up past maxPropagationHold, so a delay that never clears ends the
// session instead of pinning the tracker.
func (t *Tracker) propagationActive(queue *sabnzbd.Queue) bool {
	if queue.Propagating() == 0 {
		t.propagatingSince = time.Time{}
		return false
	}
	if t.propagatingSince.IsZero() {
		t.propagatingSince = time.Now()
	}
	if held := time.Since(t.propagatingSince); held > maxPropagationHold {
		slog.Warn("propagation hold exceeded cap, giving up", "held", held)
		return false
	}
	return true
}

// propagationHeartbeat is how often a static hold reasserts itself, kept a third
// of the way inside stale_ttl so the server never auto-ends mid-wait.
func (t *Tracker) propagationHeartbeat() time.Duration {
	hb := t.cfg.PushWard.StaleTimeout / 3
	if hb > propagationHeartbeatMax {
		hb = propagationHeartbeatMax
	}
	if hb < heartbeatInterval {
		hb = heartbeatInterval
	}
	return hb
}

func (t *Tracker) shouldSend(progress, speedMB float64, mode, subtitle string) bool {
	if t.lastSendTime.IsZero() {
		return true
	}
	if mode != t.lastMode {
		return true
	}
	if subtitle != t.lastSubtitle {
		return true
	}
	if math.Round(speedMB) != math.Round(t.lastSpeedMB) {
		return true
	}
	if math.Abs(progress-t.lastProgress) >= progressChangeFrac {
		return true
	}
	return time.Since(t.lastSendTime) >= heartbeatInterval
}

func (t *Tracker) recordSent(progress, speedMB float64, mode, subtitle string) {
	t.lastProgress = progress
	t.lastSpeedMB = speedMB
	t.lastMode = mode
	t.lastSubtitle = subtitle
	t.lastSendTime = time.Now()
}

// historyGiveUp is how long post-processing keeps waiting on a history that
// does not answer: half the stale timeout (the shared default when it is
// unset), at most maxHistoryOutage. Nothing is sent while it waits, so the
// session must end before the server's stale_ttl does, or the final ONGOING
// frame would open the stale-ended card again.
func (t *Tracker) historyGiveUp() time.Duration {
	stale := t.cfg.PushWard.StaleTimeout
	if stale <= 0 {
		stale = sharedconfig.DefaultPushWardConfig().StaleTimeout
	}
	return min(stale/2, maxHistoryOutage)
}

// getPPStatus checks history for active post-processing jobs.
// Returns the status and name, or empty strings if none found. A failed
// history read returns the error, never "none found".
func (t *Tracker) getPPStatus(ctx context.Context) (string, string, error) {
	history, err := t.sab.GetHistory(ctx, 0, 5)
	if err != nil {
		return "", "", err
	}
	for _, slot := range history.Slots {
		if ppStatuses[slot.Status] {
			return slot.Status, slot.Name, nil
		}
	}
	return "", "", nil
}

// historyPageSize is the page size used when paginating the SABnzbd history to
// total up a session's completed downloads.
const historyPageSize = 50

// maxHistoryPages bounds the paging in getCompletedSummary. In the common case
// a session's items sit on the first page or two; this cap is a backstop so a
// backend that ignores the `start` offset (a caching reverse proxy, an older
// SABnzbd) cannot spin the loop forever.
const maxHistoryPages = 20

// getCompletedSummary pages through the SABnzbd history (most-recently-completed
// first) and returns aggregate bytes, download time (seconds), and the most
// recently completed item's name for slots completed in the current session. It
// stops as soon as it reaches a slot older than sessionStart, so a session with
// more than one page of completed items is counted in full rather than truncated
// at a fixed limit.
func (t *Tracker) getCompletedSummary(ctx context.Context, sessionStart time.Time) (totalBytes int64, totalDownloadTime int, latestName string) {
	cutoff := sessionStart.Unix()
	for page := 0; page < maxHistoryPages; page++ {
		start := page * historyPageSize
		history, err := t.sab.GetHistory(ctx, start, historyPageSize)
		if err != nil {
			slog.Warn("failed to fetch history for stats", "error", err, "start", start)
			return
		}
		if len(history.Slots) == 0 {
			return
		}
		for _, slot := range history.Slots {
			// History is newest-first and Failed/Deleted slots also carry a
			// Completed timestamp, so use the timestamp (not just Completed
			// status) as the cutoff - otherwise a run of leading terminal-but-
			// not-Completed slots would page through the entire history. The
			// `!= 0` guard still skips genuinely in-progress slots (no end time).
			if slot.Completed != 0 && slot.Completed < cutoff {
				return
			}
			if slot.Status != "Completed" {
				continue
			}
			totalBytes += slot.Bytes
			totalDownloadTime += slot.DownloadTime
			if latestName == "" {
				latestName = slot.Name
			}
		}
		if len(history.Slots) < historyPageSize {
			return // last page
		}
	}
	slog.Warn("history paging hit page cap; session stats may be incomplete", "max_pages", maxHistoryPages)
	return
}

func parseTimeLeft(timeleft string) *int {
	parts := strings.Split(timeleft, ":")
	if len(parts) != 3 {
		return nil
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	s, err3 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil || err3 != nil {
		return nil
	}
	total := h*3600 + m*60 + s
	return &total
}

func formatDuration(seconds int) string {
	if seconds < 60 {
		return fmt.Sprintf("%ds", seconds)
	}
	minutes := seconds / 60
	if minutes < 60 {
		return fmt.Sprintf("%dm %ds", minutes, seconds%60)
	}
	hours := minutes / 60
	return fmt.Sprintf("%dh %dm", hours, minutes%60)
}

func formatSize(mb float64) string {
	if mb >= 1024 {
		return fmt.Sprintf("%.1f GB", mb/1024)
	}
	return fmt.Sprintf("%.0f MB", mb)
}

// backoffDuration returns an exponentially increasing duration with +/-10% jitter,
// capped at maxBackoff. n is the number of consecutive errors (1-indexed).
func backoffDuration(n int, base, maxBackoff time.Duration) time.Duration {
	shift := n - 1
	if shift > 10 {
		shift = 10
	}
	d := base * (1 << shift)
	if d > maxBackoff || d <= 0 {
		d = maxBackoff
	}
	jitter := time.Duration(rand.Float64()*0.2*float64(d)) - d/10 // #nosec G404 -- backoff jitter doesn't need cryptographic randomness
	d += jitter
	if d < base {
		d = base
	}
	return d
}
