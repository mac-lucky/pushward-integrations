package starr

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/mac-lucky/pushward-integrations/relay/internal/client"
	"github.com/mac-lucky/pushward-integrations/relay/internal/config"
	"github.com/mac-lucky/pushward-integrations/relay/internal/humautil"
	"github.com/mac-lucky/pushward-integrations/relay/internal/lifecycle"
	"github.com/mac-lucky/pushward-integrations/relay/internal/metrics"
	"github.com/mac-lucky/pushward-integrations/relay/internal/overrides"
	"github.com/mac-lucky/pushward-integrations/relay/internal/state"
	"github.com/mac-lucky/pushward-integrations/shared/poster"
	"github.com/mac-lucky/pushward-integrations/shared/pushward"
	"github.com/mac-lucky/pushward-integrations/shared/text"
)

// trackedSlug is stored in the state store as JSON.
type trackedSlug struct {
	Slug string `json:"slug"`
}

type Handler struct {
	store   state.Store
	clients *client.Pool
	config  *config.StarrConfig
	ender   *lifecycle.Ender
	posters poster.Source
}

// RegisterRoutes registers the Radarr, Sonarr, and Prowlarr webhook endpoints
// and returns the Handler so the caller can collect the Ender for graceful shutdown.
func RegisterRoutes(api huma.API, store state.Store, clients *client.Pool, cfg *config.StarrConfig, posters poster.Source) *Handler {
	h := &Handler{
		store:   store,
		clients: clients,
		config:  cfg,
		posters: posters,
		ender: lifecycle.NewEnder(clients, store, "starr", lifecycle.EndConfig{
			EndDelay:       cfg.EndDelay,
			EndDisplayTime: cfg.EndDisplayTime,
		}),
	}

	humautil.RegisterWebhook(api, "/radarr", "post-radarr-webhook",
		"Receive Radarr webhook",
		"Processes Radarr movie download and library events.",
		[]string{"Starr", "Radarr"}, h.handleRadarrHuma)

	humautil.RegisterWebhook(api, "/sonarr", "post-sonarr-webhook",
		"Receive Sonarr webhook",
		"Processes Sonarr TV show download and library events.",
		[]string{"Starr", "Sonarr"}, h.handleSonarrHuma)

	humautil.RegisterWebhook(api, "/prowlarr", "post-prowlarr-webhook",
		"Receive Prowlarr webhook",
		"Processes Prowlarr indexer health and application update events.",
		[]string{"Starr", "Prowlarr"}, h.handleProwlarrHuma)

	return h
}

func (h *Handler) Ender() *lifecycle.Ender {
	return h.ender
}

func (h *Handler) handleRadarrHuma(ctx context.Context, input *struct {
	RawBody []byte
},
) (*humautil.WebhookResponse, error) {
	return h.handleRadarrWebhook(ctx, input.RawBody)
}

func (h *Handler) handleSonarrHuma(ctx context.Context, input *struct {
	RawBody []byte
},
) (*humautil.WebhookResponse, error) {
	return h.handleSonarrWebhook(ctx, input.RawBody)
}

func (h *Handler) handleProwlarrHuma(ctx context.Context, input *struct {
	RawBody []byte
},
) (*humautil.WebhookResponse, error) {
	if err := h.handleProwlarrWebhook(ctx, input.RawBody); err != nil {
		return nil, err
	}
	return humautil.NewOK(), nil
}

// errActivityLimited stands in for a CreateActivity error at the account's
// activity limit on a Grab or Download whose notification already went out.
var errActivityLimited = errors.New("activity limit reached")

// createFailed maps a CreateActivity error on a Grab or Download. Both send
// their notification before creating the activity, so at the activity limit
// the event is already delivered and only the card is missing, unless the
// request turned notifications off and the card was the only delivery.
func createFailed(ov *overrides.Overrides, err error) error {
	var limitErr *pushward.ActivityLimitError
	if errors.As(err, &limitErr) && ov.AllowsNotification() {
		return errActivityLimited
	}
	return err
}

// respond answers a Radarr or Sonarr webhook from its handler's error. The
// activity limit answers 200 ignored_activity: a bulk import past the limit
// is the account's state, not a failed delivery, and an error status would
// count every such import as an upstream failure.
func respond(apiErr error) (*humautil.WebhookResponse, error) {
	switch {
	case apiErr == nil:
		return humautil.NewOK(), nil
	case errors.Is(apiErr, errActivityLimited):
		metrics.WebhookIgnoredTotal.WithLabelValues("starr", string(humautil.StatusIgnoredActivity)).Inc()
		return humautil.NewIgnored(humautil.StatusIgnoredActivity, "activity limit reached"), nil
	}
	return nil, humautil.UpstreamError(apiErr)
}

// shouldNotify returns true if the given event type should send a push notification
// instead of (or in addition to) creating a Live Activity.
func (h *Handler) shouldNotify(eventType string) bool {
	switch h.config.Mode {
	case "", config.ModeActivity:
		return false
	case config.ModeNotify:
		return true
	default: // smart
		return eventType == "Grab" || eventType == "Download"
	}
}

func slugForDownload(prefix, downloadID string) string {
	return text.Slug(prefix, downloadID)
}

// maxSlugLen matches the server's activity slug maxLength (openapi/activity model).
const maxSlugLen = 128

// radarrContentKey derives a stable (slug, mapKey) from a Radarr movie so that
// retries of the same movie (different downloadId) collapse into one Live
// Activity. Falls back to the internal movie ID and finally to downloadId.
func radarrContentKey(m RadarrMovie, downloadID string) (slug, mapKey string) {
	switch {
	case m.TmdbID > 0:
		suffix := strconv.Itoa(m.TmdbID)
		return "radarr-movie-" + suffix, "radarr:movie:tmdb:" + suffix
	case m.ID > 0:
		suffix := strconv.Itoa(m.ID)
		return "radarr-movie-id-" + suffix, "radarr:movie:id:" + suffix
	default:
		return slugForDownload("radarr-", downloadID), "radarr:" + downloadID
	}
}

// sonarrContentKey derives a stable (slug, mapKey) from a Sonarr series and
// its episode list. Different episode sets for the same series produce
// different slugs; a huge season-pack list is collapsed via a deterministic
// hash so the slug stays within the 128-char server limit.
func sonarrContentKey(s SonarrSeries, eps []SonarrEpisode, downloadID string) (slug, mapKey string) {
	var seriesID string
	switch {
	case s.TvdbID > 0:
		seriesID = "series-" + strconv.Itoa(s.TvdbID)
	case s.ID > 0:
		seriesID = "series-id-" + strconv.Itoa(s.ID)
	default:
		return slugForDownload("sonarr-", downloadID), "sonarr:" + downloadID
	}

	ids := make([]int, 0, len(eps))
	for _, e := range eps {
		if e.ID > 0 {
			ids = append(ids, e.ID)
		}
	}
	contentID := seriesID
	if len(ids) > 0 {
		slices.Sort(ids)
		parts := make([]string, len(ids))
		for i, id := range ids {
			parts[i] = strconv.Itoa(id)
		}
		joined := strings.Join(parts, "-")
		contentID = seriesID + "-e-" + joined
		if len("sonarr-")+len(contentID) > maxSlugLen {
			contentID = seriesID + "-e-" + text.HashHex(joined, 8)
		}
	}
	return "sonarr-" + contentID, "sonarr:" + contentID
}

// decodeEnvelope unmarshals the webhook body into the shared eventType envelope.
// Request body size is bounded by huma's MaxBodyBytes default (1 MiB).
func decodeEnvelope(raw []byte) (starrPayload, error) {
	var envelope starrPayload
	if err := json.Unmarshal(raw, &envelope); err != nil {
		slog.Error("failed to decode webhook payload", "error", err)
		return envelope, huma.Error400BadRequest("invalid payload")
	}
	return envelope, nil
}

func unmarshalPayload[T any](raw []byte) (*T, error) {
	var p T
	if err := json.Unmarshal(raw, &p); err != nil {
		slog.Error("failed to decode payload", "type", fmt.Sprintf("%T", p), "error", err)
		return nil, huma.Error400BadRequest("invalid payload")
	}
	return &p, nil
}

// getTrackedSlug retrieves a tracked download slug from the state store.
func (h *Handler) getTrackedSlug(ctx context.Context, userKey, mapKey string) (string, bool) {
	raw, err := h.store.Get(ctx, "starr", userKey, mapKey, "")
	if err != nil || raw == nil {
		return "", false
	}
	var ts trackedSlug
	if err := json.Unmarshal(raw, &ts); err != nil {
		return "", false
	}
	return ts.Slug, true
}

// setTrackedSlug stores a tracked slug in the state store for ttl. A tracked
// download passes the config's StaleTimeout (not a hardcoded 60m) so the dedup
// record can never outlive the server-side activity: otherwise a retry Grab
// between the activity expiry and the dedup expiry would skip CreateActivity
// and PATCH a slug the server already evicted (404 -> 502).
func (h *Handler) setTrackedSlug(ctx context.Context, userKey, mapKey, slug string, ttl time.Duration) error {
	data, err := json.Marshal(trackedSlug{Slug: slug})
	if err != nil {
		return err
	}
	return h.store.Set(ctx, "starr", userKey, mapKey, "", data, ttl)
}

// deleteTrackedSlug removes a tracked download from the state store.
func (h *Handler) deleteTrackedSlug(ctx context.Context, userKey, mapKey string) {
	if err := h.store.Delete(ctx, "starr", userKey, mapKey, ""); err != nil {
		slog.Warn("state store delete failed", "error", err, "provider", "starr")
	}
}

// handleHealth sends a push notification for a health issue.
func (h *Handler) handleHealth(ctx context.Context, userKey string, log *slog.Logger, provider string, p *HealthPayload) error {
	level := "Warning"
	if p.Level == "error" {
		level = "Critical"
	}
	body := level + text.SepDot + text.Truncate(p.Message, 100)

	req := pushward.SendNotificationRequest{
		Title:      text.Capitalize(provider) + " Health",
		Subtitle:   text.Truncate(p.Message, 80),
		Body:       body,
		ThreadID:   provider + "-health",
		CollapseID: healthCollapseID(provider, p.Type),
		Level:      pushward.LevelActive,
		Source:     provider,
		Push:       pushward.BoolPtr(true),
		URL:        p.WikiURL,
	}
	meta := map[string]string{"level": p.Level}
	if p.Type != "" {
		meta["type"] = p.Type
	}
	req.Metadata = meta
	return h.sendNotification(ctx, userKey, log, req)
}

// handleHealthRestored sends a push notification when a health issue resolves,
// under the issue's own collapse id so it replaces the alert. With ?retract=1
// the alert is taken back instead, and the Restored goes out only when the
// retract reached no device.
func (h *Handler) handleHealthRestored(ctx context.Context, userKey string, log *slog.Logger, provider string, p *HealthRestoredPayload) error {
	id := healthCollapseID(provider, p.Type)
	if ov := overrides.FromContext(ctx); ov.Retract() && ov.AllowsNotification() && h.clients.Retract(ctx, userKey, log, id) {
		return nil
	}
	return h.sendNotification(ctx, userKey, log, pushward.SendNotificationRequest{
		Title:      text.Capitalize(provider) + " Health",
		Subtitle:   text.Truncate(p.Message, 80),
		Body:       "Resolved" + text.SepDot + text.Truncate(p.Message, 100),
		ThreadID:   provider + "-health",
		CollapseID: id,
		Level:      pushward.LevelPassive,
		Source:     provider,
		Push:       pushward.BoolPtr(true),
	})
}

// healthCollapseID keys a health push by its check type, so the fix of one
// issue cannot replace another that is still live. A type the id cannot hold
// within the server's 64 characters is hashed.
func healthCollapseID(provider, healthType string) string {
	if healthType == "" {
		return provider + "-health"
	}
	if id := text.Slug(provider+"-health-", healthType); len(id) <= 64 {
		return id
	}
	return text.SlugHash(provider+"-health", healthType, 8)
}

// manualInteractionCollapseID gives each download its own manual-interaction
// push, so a second title does not replace the first.
func manualInteractionCollapseID(provider, downloadID string) string {
	if downloadID == "" {
		return provider + "-manual-interaction"
	}
	return text.SlugHash(provider+"-manual-interaction", downloadID, 6)
}

// manualInteractionTTL is how long a manual-interaction push sent with
// ?retract=1 stays recorded for the download's import to take back.
const manualInteractionTTL = 7 * 24 * time.Hour

func manualInteractionKey(provider, downloadID string) string {
	return "retract:" + provider + ":" + downloadID
}

// retractManualInteraction takes back the manual-interaction push of a
// download that has now imported, when one was recorded under ?retract=1.
// Without a record nothing is called. The record goes either way: no later
// event of the download could try again.
func (h *Handler) retractManualInteraction(ctx context.Context, userKey string, log *slog.Logger, provider, downloadID string) {
	key := manualInteractionKey(provider, downloadID)
	id, ok := h.getTrackedSlug(ctx, userKey, key)
	if !ok {
		return
	}
	if !h.clients.Retract(ctx, userKey, log, id) {
		log.Warn("manual-interaction push left up, the retract did not reach", "provider", provider, "collapse_id", id)
	}
	h.deleteTrackedSlug(ctx, userKey, key)
}

// manualInteractionReason returns the first status message under
// downloadInfo, or "". The tracked card and the push for an unmatched download
// read only this. Radarr and Sonarr send the reason in downloadStatusMessages
// instead, so those two keep their default text.
func manualInteractionReason(p *ManualInteractionPayload) string {
	if len(p.DownloadInfo.StatusMessages) > 0 && len(p.DownloadInfo.StatusMessages[0].Messages) > 0 {
		return p.DownloadInfo.StatusMessages[0].Messages[0]
	}
	return ""
}

// downloadStatusReason is the reason the push on the media's thread shows:
// the first message in downloadStatusMessages, else manualInteractionReason.
func downloadStatusReason(p *ManualInteractionPayload) string {
	for _, m := range p.DownloadStatusMessages {
		for _, s := range m.Messages {
			if s = strings.TrimSpace(s); s != "" {
				return s
			}
		}
	}
	return strings.TrimSpace(manualInteractionReason(p))
}

const manualInteractionDefaultReason = "Import requires manual interaction"

// mediaRef is what a push takes from the series or movie a webhook names: the
// media's thread, the line that names it, the title metadata the apps head the
// thread's group with, and the poster.
type mediaRef struct {
	threadID string
	subtitle string
	meta     map[string]string
	poster   string
}

// manualInteractionBody leads with what happened, the way the media's other
// events lead with "Grabbed" or "Imported", and keeps the reason and the
// release in view. The release goes on its own line unless the reason already
// names it, as Sonarr's "No files found are eligible for import in <path>" does.
func manualInteractionBody(reason, release string) string {
	body := "Import needs attention"
	if reason != "" {
		body += text.SepDot + reason
	}
	if release != "" && !strings.Contains(reason, release) {
		body += "\n" + release
	}
	return body
}

// handleManualInteractionNotify sends a push notification when a download
// needs manual import. Callers (Radarr/Sonarr wrappers) invoke this in
// addition to updating any tracked Live Activity. With media set the push goes
// on that series' or movie's thread with its title and poster, so it stacks
// with the media's other pushes; without it, on the provider's own thread.
func (h *Handler) handleManualInteractionNotify(ctx context.Context, userKey string, log *slog.Logger, provider string, p *ManualInteractionPayload, media *mediaRef) error {
	id := manualInteractionCollapseID(provider, p.DownloadID)
	req := pushward.SendNotificationRequest{
		Title:      text.Capitalize(provider),
		CollapseID: id,
		Level:      pushward.LevelActive,
		Source:     provider,
		Push:       pushward.BoolPtr(true),
	}
	if media != nil {
		req.Subtitle = text.Truncate(media.subtitle, 100)
		req.Body = manualInteractionBody(downloadStatusReason(p), p.DownloadInfo.Title)
		req.ThreadID = media.threadID
		req.Metadata = media.meta
		req.Media = pushward.MediaImage(media.poster)
	} else {
		req.Subtitle = text.Truncate(p.DownloadInfo.Title, 80)
		req.Body = cmp.Or(manualInteractionReason(p), manualInteractionDefaultReason)
		req.ThreadID = provider
	}
	if err := h.sendNotification(ctx, userKey, log, req); err != nil {
		return err
	}
	// With ?retract=1 the download's import takes the push back.
	if ov := overrides.FromContext(ctx); ov.Retract() && ov.AllowsNotification() && p.DownloadID != "" {
		if err := h.setTrackedSlug(ctx, userKey, manualInteractionKey(provider, p.DownloadID), id, manualInteractionTTL); err != nil {
			log.Warn("state store write failed", "error", err, "provider", "starr")
		}
	}
	return nil
}

// manualInteractionUpdate returns the UpdateRequest used to flip a tracked
// activity into a "Needs attention" state on manual-interaction events.
func manualInteractionUpdate(subtitle string) pushward.UpdateRequest {
	step, total := 1, 2
	return pushward.UpdateRequest{
		State: pushward.StateOngoing,
		Content: pushward.Content{
			Template:    "steps",
			Progress:    0.5,
			State:       "Needs attention",
			Icon:        "exclamationmark.triangle.fill",
			Subtitle:    subtitle,
			AccentColor: pushward.ColorOrange,
			CurrentStep: &step,
			TotalSteps:  &total,
		},
	}
}

func (h *Handler) sendNotification(ctx context.Context, userKey string, log *slog.Logger, req pushward.SendNotificationRequest) error {
	ov := overrides.FromContext(ctx)
	if !ov.AllowsNotification() {
		return nil
	}
	req.Level = ov.LevelOr(req.Level)
	return h.clients.SendNotification(ctx, userKey, log, req)
}

func (h *Handler) handleApplicationUpdate(ctx context.Context, userKey string, log *slog.Logger, provider string, p *ApplicationUpdatePayload) error {
	meta := map[string]string{
		"previous_version": p.PreviousVersion,
		"new_version":      p.NewVersion,
	}
	return h.sendNotification(ctx, userKey, log, pushward.SendNotificationRequest{
		Title:      text.Capitalize(provider),
		Subtitle:   p.PreviousVersion + text.SepArrow + p.NewVersion,
		Body:       "Updated" + text.SepDot + p.PreviousVersion + text.SepArrow + p.NewVersion,
		ThreadID:   provider,
		CollapseID: provider + "-update",
		Level:      pushward.LevelPassive,
		Source:     provider,
		Push:       pushward.BoolPtr(true),
		Metadata:   meta,
	})
}

// deleteReasonText converts a Radarr/Sonarr delete reason to human-readable text.
func deleteReasonText(reason string) string {
	switch reason {
	case "upgrade":
		return "Upgrade"
	case "manual":
		return "Manual"
	case "missingFromDisk":
		return "Missing from disk"
	case "noLinkedEpisodes":
		return "No linked episodes"
	default:
		return text.Capitalize(reason)
	}
}
