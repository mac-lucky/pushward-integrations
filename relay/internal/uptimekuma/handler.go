package uptimekuma

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/mac-lucky/pushward-integrations/relay/internal/ack"
	"github.com/mac-lucky/pushward-integrations/relay/internal/auth"
	"github.com/mac-lucky/pushward-integrations/relay/internal/client"
	"github.com/mac-lucky/pushward-integrations/relay/internal/config"
	"github.com/mac-lucky/pushward-integrations/relay/internal/healthwidget"
	"github.com/mac-lucky/pushward-integrations/relay/internal/humautil"
	"github.com/mac-lucky/pushward-integrations/relay/internal/lifecycle"
	"github.com/mac-lucky/pushward-integrations/relay/internal/metrics"
	"github.com/mac-lucky/pushward-integrations/relay/internal/overrides"
	"github.com/mac-lucky/pushward-integrations/relay/internal/selftest"
	"github.com/mac-lucky/pushward-integrations/relay/internal/state"
	"github.com/mac-lucky/pushward-integrations/shared/pushward"
	"github.com/mac-lucky/pushward-integrations/shared/text"
)

type Handler struct {
	store   state.Store
	clients *client.Pool
	config  *config.UptimeKumaConfig
	ender   *lifecycle.Ender
}

// severityLabel replaces the stock Info/Warning/Critical badge with the monitor
// type - HTTP, PING, PORT, DNS, DOCKER - which is the one thing about the check
// the card does not otherwise say. The same label rides the DOWN, PENDING and
// resolve frames so the badge does not change under the user mid-incident.
//
// Empty when Uptime Kuma sent no type. That shows the stock badge on a fresh
// card only: severity_label is omitempty and the server merge-patches, so a
// slug reused inside the cleanup window keeps the label it last received.
func severityLabel(p *uptimekumaPayload) string {
	return pushward.SeverityLabel(strings.ToUpper(p.Monitor.Type))
}

// RegisterRoutes registers the Uptime Kuma webhook endpoint and returns the Handler.
func RegisterRoutes(api huma.API, store state.Store, clients *client.Pool, cfg *config.UptimeKumaConfig) *Handler {
	h := &Handler{
		store:   store,
		clients: clients,
		config:  cfg,
		ender: lifecycle.NewEnder(clients, store, "uptimekuma", lifecycle.EndConfig{
			EndDelay:       cfg.EndDelay,
			EndDisplayTime: cfg.EndDisplayTime,
		}),
	}
	humautil.RegisterWebhook(api, "/uptimekuma", "post-uptimekuma-webhook",
		"Receive Uptime Kuma webhook",
		"Processes Uptime Kuma monitor status events (DOWN/UP/PENDING/MAINTENANCE).",
		[]string{"Uptime Kuma"}, h.handleWebhook, humautil.HealthWidget)
	return h
}

func (h *Handler) Ender() *lifecycle.Ender {
	return h.ender
}

func (h *Handler) handleWebhook(ctx context.Context, input *struct {
	Body uptimekumaPayload
},
) (*humautil.WebhookResponse, error) {
	ctx = metrics.WithProvider(ctx, "uptimekuma")
	userKey := auth.KeyFromContext(ctx)
	log := slog.With("tenant", auth.KeyHash(userKey))
	pwClient := h.clients.Get(userKey)
	payload := &input.Body

	// The Test button in Uptime Kuma's notification settings sends no
	// monitor and no heartbeat.
	if payload.Heartbeat == nil || payload.Monitor == nil {
		if err := selftest.SendTest(ctx, pwClient, log, "uptimekuma"); err != nil {
			return nil, humautil.UpstreamError(err)
		}
		return humautil.NewOK(), nil
	}

	if sev, ok := widgetSeverity[payload.Heartbeat.Status]; ok {
		defer healthwidget.Update(ctx, h.store, h.clients, userKey, log, healthwidget.Check{
			Source: "Uptime Kuma", ID: strconv.Itoa(payload.Monitor.ID), Label: payload.Monitor.Name, Severity: sev,
		})
	}

	var err error
	switch payload.Heartbeat.Status {
	case 0: // DOWN
		err = h.handleDown(ctx, userKey, log, pwClient, payload)
	case 1: // UP
		err = h.handleUp(ctx, userKey, log, pwClient, payload)
	case 2: // PENDING
		err = h.handlePending(ctx, userKey, log, pwClient, payload)
	case 3: // MAINTENANCE - used as test event
		err = selftest.SendTest(ctx, pwClient, log, "uptimekuma")
	default:
		log.Warn("unknown heartbeat status", "status", payload.Heartbeat.Status, "monitor_id", payload.Monitor.ID)
	}

	if err != nil {
		return nil, humautil.UpstreamError(err)
	}
	return humautil.NewOK(), nil
}

// widgetSeverity is a heartbeat status's mark on the ?widget health widget:
// DOWN, UP and PENDING; maintenance is the test event and draws none.
var widgetSeverity = map[int]string{0: pushward.SeverityCritical, 1: pushward.SeveritySuccess, 2: pushward.SeverityWarning}

func (h *Handler) slugAndKey(p *uptimekumaPayload) (slug, mapKey, monitorIDStr string) {
	monitorIDStr = strconv.Itoa(p.Monitor.ID)
	slug = "uptime-" + monitorIDStr
	mapKey = "uptimekuma:" + monitorIDStr
	return
}

// collapseID is the collapse id of a monitor's notifications and the identity
// its DOWN alert repeats under with ?ack=1, so UP can cancel it with no state.
func collapseID(p *uptimekumaPayload) string {
	return text.SlugHash("uptimekuma", strconv.Itoa(p.Monitor.ID), 6)
}

func (h *Handler) subtitle(p *uptimekumaPayload) string {
	return "Uptime Kuma" + text.SepDot + text.TruncateHard(p.Monitor.Name, 50)
}

func (h *Handler) buildNotification(p *uptimekumaPayload, subtitle string, monitorIDStr string) pushward.SendNotificationRequest {
	return pushward.SendNotificationRequest{
		Title:      text.TruncateHard(p.Monitor.Name, 100),
		Subtitle:   subtitle,
		ThreadID:   "uptimekuma",
		CollapseID: collapseID(p),
		Source:     "uptimekuma",
		Push:       pushward.BoolPtr(true),
		Metadata: map[string]string{
			"alert_name":  p.Monitor.Name,
			"monitor_id":  monitorIDStr,
			"fingerprint": monitorIDStr,
		},
	}
}

func (h *Handler) handleDown(ctx context.Context, userKey string, log *slog.Logger, pwClient *pushward.Client, p *uptimekumaPayload) error {
	slug, mapKey, monitorIDStr := h.slugAndKey(p)
	ov := overrides.FromContext(ctx)

	// Cancel any pending end timer from a previous UP event to prevent
	// a race where ENDED fires after this new ONGOING update. A card that was
	// being ended still holds its row, so ending makes this alert new again.
	ending := h.ender.StopTimer(userKey, mapKey)

	// Degrade to best-effort delivery on store errors: dropping a new DOWN
	// alert on a transient DB blip is worse than a possible duplicate, and
	// Uptime Kuma has no notification retry queue.
	existing, err := h.store.Get(ctx, "uptimekuma", userKey, mapKey, "")
	if err != nil {
		log.Error("failed to check state, treating alert as new", "monitor_id", p.Monitor.ID, "error", err)
		existing = nil
	}

	data, _ := json.Marshal(struct{ Slug string }{Slug: slug})
	if err := h.store.Set(ctx, "uptimekuma", userKey, mapKey, "", data, h.config.StaleTimeout); err != nil {
		log.Error("failed to store state, continuing", "monitor_id", p.Monitor.ID, "error", err)
	}

	isNew := existing == nil || ending
	// channels=notification suppresses the Live Activity; the isNew notification
	// below still fires so the outage reaches the user as a one-shot.
	if isNew && ov.AllowsActivity() {
		endedTTL := int(h.config.CleanupDelay.Seconds())
		staleTTL := int(h.config.StaleTimeout.Seconds())
		if err := pwClient.CreateActivity(ctx, slug, text.TruncateHard(p.Monitor.Name, 100), ov.PriorityOr(h.config.Priority), endedTTL, staleTTL); err != nil {
			log.Error("failed to create activity", "slug", slug, "error", err)
			if err := h.store.Delete(ctx, "uptimekuma", userKey, mapKey, ""); err != nil {
				log.Warn("state store delete failed", "error", err, "provider", "uptimekuma", "slug", slug)
			}
			return err
		}
		log.Info("created activity", "slug", slug, "monitor", p.Monitor.Name)
	}

	stateText := text.TruncateHard(p.Heartbeat.Msg, 100)
	if stateText == "" {
		stateText = "Monitor Down"
	}

	subtitle := h.subtitle(p)

	if ov.AllowsActivity() {
		var firedAtPtr *int64
		if t, err := time.Parse(time.RFC3339Nano, p.Heartbeat.Time); err == nil {
			firedAtPtr = pushward.Int64Ptr(t.Unix())
		}
		req := pushward.UpdateRequest{
			State: pushward.StateOngoing,
			Content: pushward.Content{
				Template:      "alert",
				Progress:      1.0,
				State:         stateText,
				Icon:          "exclamationmark.triangle.fill",
				Subtitle:      subtitle,
				AccentColor:   pushward.ColorRed,
				Severity:      "critical",
				SeverityLabel: severityLabel(p),
				FiredAt:       firedAtPtr,
				URL:           text.SanitizeURL(p.Monitor.URL),
			},
		}
		if err := pwClient.UpdateActivity(ctx, slug, req); err != nil {
			log.Error("failed to update activity", "slug", slug, "error", err)
			// Roll back dedup state for a brand-new alert so a retry re-seeds and
			// re-sends the (isNew-gated) notification rather than being suppressed.
			if isNew {
				if err := h.store.Delete(ctx, "uptimekuma", userKey, mapKey, ""); err != nil {
					log.Warn("state store delete failed", "error", err, "provider", "uptimekuma", "slug", slug)
				}
			}
			return err
		}
		log.Info("updated activity", "slug", slug, "state", pushward.StateOngoing, "severity", "critical")
	}

	if isNew && ov.AllowsNotification() {
		notifReq := h.buildNotification(p, subtitle, monitorIDStr)
		notifReq.Body = p.Monitor.Name + text.SepDot + stateText
		notifReq.Level = ov.LevelOr(pushward.LevelActive)
		if err := ack.Send(ctx, pwClient, log, notifReq, collapseID(p)); err != nil {
			log.Error("failed to send notification", "slug", slug, "error", err)
		}
	}
	return nil
}

func (h *Handler) handleUp(ctx context.Context, userKey string, log *slog.Logger, pwClient *pushward.Client, p *uptimekumaPayload) error {
	// Before the state check, so a restart since the DOWN still stops it.
	ack.Cancel(ctx, pwClient, log, collapseID(p))

	_, mapKey, _ := h.slugAndKey(p)

	existing, err := h.store.Get(ctx, "uptimekuma", userKey, mapKey, "")
	if err != nil {
		log.Error("failed to check state", "monitor_id", p.Monitor.ID, "error", err)
		return nil
	}
	if existing == nil {
		return nil // No prior DOWN - skip routine UP checks
	}

	slug, _, monitorIDStr := h.slugAndKey(p)
	ov := overrides.FromContext(ctx)
	subtitle := h.subtitle(p)

	activityState := "Resolved"
	notifBody := "Resolved" + text.SepDot + p.Monitor.Name
	if p.Heartbeat.Ping != nil {
		activityState = fmt.Sprintf("Resolved · %dms", *p.Heartbeat.Ping)
		notifBody = fmt.Sprintf("Resolved · %s · %dms", p.Monitor.Name, *p.Heartbeat.Ping)
	}

	if ov.AllowsActivity() {
		content := pushward.Content{
			Template:      "alert",
			Progress:      1.0,
			State:         activityState,
			Icon:          "checkmark.circle.fill",
			Subtitle:      subtitle,
			AccentColor:   pushward.ColorGreen,
			Severity:      "info",
			SeverityLabel: severityLabel(p),
			URL:           text.SanitizeURL(p.Monitor.URL),
		}
		h.ender.ScheduleEnd(userKey, mapKey, slug, content)
	} else {
		// ScheduleEnd normally clears the dedup row after the two-phase end.
		// With the activity suppressed it never runs, so drop the row here or
		// the next alert within the stale timeout would be deduped into silence.
		if err := h.store.Delete(ctx, "uptimekuma", userKey, mapKey, ""); err != nil {
			log.Warn("state store delete failed", "error", err, "provider", "uptimekuma", "slug", slug)
		}
	}

	// ?retract=1 takes the alert back instead of sending Resolved over it; the
	// Resolved still goes out when the retract reached no device.
	if ov.AllowsNotification() && (!ov.Retract() || !h.clients.Retract(ctx, userKey, log, collapseID(p))) {
		notifReq := h.buildNotification(p, subtitle, monitorIDStr)
		notifReq.Body = notifBody
		notifReq.Level = ov.LevelOr(pushward.LevelPassive)
		if err := pwClient.SendNotification(ctx, notifReq); err != nil {
			log.Error("failed to send notification", "slug", slug, "error", err)
		}
	}

	log.Info("scheduled end for activity", "slug", slug, "monitor", p.Monitor.Name)
	return nil
}

func (h *Handler) handlePending(ctx context.Context, userKey string, log *slog.Logger, pwClient *pushward.Client, p *uptimekumaPayload) error {
	slug, mapKey, _ := h.slugAndKey(p)
	ov := overrides.FromContext(ctx)

	// PENDING is a transient activity-only state with no notification, so
	// channels=notification has nothing to fall back to.
	if !ov.AllowsActivity() {
		return nil
	}

	// Cancel any pending end armed by a prior UP so it can't dismiss the
	// "Checking..." activity we re-create here (mirrors handleDown).
	h.ender.StopTimer(userKey, mapKey)

	data, _ := json.Marshal(struct{ Slug string }{Slug: slug})
	if err := h.store.Set(ctx, "uptimekuma", userKey, mapKey, "", data, h.config.StaleTimeout); err != nil {
		log.Error("failed to store state", "monitor_id", p.Monitor.ID, "error", err)
		return nil
	}

	endedTTL := int(h.config.CleanupDelay.Seconds())
	staleTTL := int(h.config.StaleTimeout.Seconds())
	if err := pwClient.CreateActivity(ctx, slug, text.TruncateHard(p.Monitor.Name, 100), ov.PriorityOr(h.config.Priority), endedTTL, staleTTL); err != nil {
		log.Error("failed to create activity", "slug", slug, "error", err)
		if err := h.store.Delete(ctx, "uptimekuma", userKey, mapKey, ""); err != nil {
			log.Warn("state store delete failed", "error", err, "provider", "uptimekuma", "slug", slug)
		}
		return err
	}

	stateText := "Checking..."
	subtitle := h.subtitle(p)

	req := pushward.UpdateRequest{
		State: pushward.StateOngoing,
		Content: pushward.Content{
			Template:      "alert",
			Progress:      1.0,
			State:         stateText,
			Icon:          "hourglass",
			Subtitle:      subtitle,
			AccentColor:   pushward.ColorOrange,
			Severity:      "warning",
			SeverityLabel: severityLabel(p),
			URL:           text.SanitizeURL(p.Monitor.URL),
		},
	}
	if err := pwClient.UpdateActivity(ctx, slug, req); err != nil {
		log.Error("failed to update activity", "slug", slug, "error", err)
		return err
	}
	log.Info("created pending activity", "slug", slug, "monitor", p.Monitor.Name)
	return nil
}
