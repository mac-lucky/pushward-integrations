package gatus

import (
	"context"
	"encoding/json"
	"log/slog"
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
	"github.com/mac-lucky/pushward-integrations/relay/internal/state"
	"github.com/mac-lucky/pushward-integrations/shared/pushward"
	"github.com/mac-lucky/pushward-integrations/shared/text"
)

type Handler struct {
	store   state.Store
	clients *client.Pool
	config  *config.GatusConfig
	ender   *lifecycle.Ender
}

// severityLabel replaces the stock Info/Warning/Critical badge with the Gatus
// endpoint group - prod, homelab - which is routing information the card does
// not otherwise carry; the endpoint name is already the activity name. The
// firing and resolve frames use the same label so the badge is stable across
// the transition.
//
// Empty when the payload carries no group. That shows the stock badge on a
// fresh card only: severity_label is omitempty and the server merge-patches, so
// a slug reused inside the cleanup window keeps the label it last received.
func severityLabel(p *gatusPayload) string {
	return pushward.SeverityLabel(p.EndpointGroup)
}

// RegisterRoutes registers the Gatus webhook endpoint and returns the Handler.
func RegisterRoutes(api huma.API, store state.Store, clients *client.Pool, cfg *config.GatusConfig) *Handler {
	h := &Handler{
		store:   store,
		clients: clients,
		config:  cfg,
		ender: lifecycle.NewEnder(clients, store, "gatus", lifecycle.EndConfig{
			EndDelay:       cfg.EndDelay,
			EndDisplayTime: cfg.EndDisplayTime,
		}),
	}
	humautil.RegisterWebhook(api, "/gatus", "post-gatus-webhook",
		"Receive Gatus health check webhook",
		"Processes Gatus endpoint health check alerts (TRIGGERED/RESOLVED).",
		[]string{"Gatus"}, h.handleWebhook, humautil.HealthWidget)
	return h
}

func (h *Handler) Ender() *lifecycle.Ender {
	return h.ender
}

func (h *Handler) handleWebhook(ctx context.Context, input *struct {
	Body gatusPayload
},
) (*humautil.WebhookResponse, error) {
	ctx = metrics.WithProvider(ctx, "gatus")
	userKey := auth.KeyFromContext(ctx)
	log := slog.With("tenant", auth.KeyHash(userKey))
	pwClient := h.clients.Get(userKey)
	payload := &input.Body

	if sev, ok := widgetSeverity[payload.Status]; ok {
		slug, _ := h.slugAndKey(payload)
		defer healthwidget.Update(ctx, h.store, h.clients, userKey, log, healthwidget.Check{
			Source: "Gatus", ID: slug, Label: payload.EndpointName, Severity: sev,
		})
	}

	var err error
	switch payload.Status {
	case "TRIGGERED":
		err = h.handleTriggered(ctx, userKey, log, pwClient, payload)
	case "RESOLVED":
		err = h.handleResolved(ctx, userKey, log, pwClient, payload)
	default:
		log.Warn("unknown gatus status", "status", payload.Status, "endpoint", payload.EndpointName)
	}

	if err != nil {
		return nil, humautil.UpstreamError(err)
	}
	return humautil.NewOK(), nil
}

// widgetSeverity is an alert status's mark on the ?widget health widget.
// Gatus posts an endpoint only once it alerts, so the widget counts the
// endpoints that alerted at least once, not every endpoint.
var widgetSeverity = map[string]string{"TRIGGERED": pushward.SeverityCritical, "RESOLVED": pushward.SeveritySuccess}

func (h *Handler) slugAndKey(p *gatusPayload) (string, string) {
	identifier := p.EndpointName
	if p.EndpointGroup != "" {
		identifier = p.EndpointGroup + "/" + p.EndpointName
	}
	slug := text.SlugHash("gatus", identifier, 6)
	mapKey := "gatus:" + slug[len("gatus-"):]
	return slug, mapKey
}

func (h *Handler) subtitle(p *gatusPayload) string {
	name := p.EndpointName
	if p.EndpointGroup != "" {
		name = p.EndpointGroup + "/" + p.EndpointName
	}
	return "Gatus" + text.SepDot + text.TruncateHard(name, 50)
}

func (h *Handler) buildMetadata(p *gatusPayload, slug string) map[string]string {
	meta := map[string]string{
		"alert_name":    p.EndpointName,
		"endpoint_name": p.EndpointName,
		"fingerprint":   slug,
	}
	if p.EndpointGroup != "" {
		meta["endpoint_group"] = p.EndpointGroup
	}
	return meta
}

func (h *Handler) buildNotification(p *gatusPayload, slug, subtitle string) pushward.SendNotificationRequest {
	return pushward.SendNotificationRequest{
		Title:      text.TruncateHard(p.EndpointName, 100),
		Subtitle:   subtitle,
		ThreadID:   "gatus",
		CollapseID: slug,
		Source:     "gatus",
		Push:       pushward.BoolPtr(true),
		Metadata:   h.buildMetadata(p, slug),
	}
}

func (h *Handler) handleTriggered(ctx context.Context, userKey string, log *slog.Logger, pwClient *pushward.Client, p *gatusPayload) error {
	slug, mapKey := h.slugAndKey(p)
	ov := overrides.FromContext(ctx)

	// Cancel any pending end timer from a previous RESOLVED event. A card that
	// was being ended still holds its row, so ending makes this alert new again.
	ending := h.ender.StopTimer(userKey, mapKey)

	// Degrade to best-effort delivery on store errors: dropping a new outage
	// alert on a transient DB blip is worse than a possible duplicate, and
	// neither Gatus nor this bridge reliably retries the alert.
	existing, err := h.store.Get(ctx, "gatus", userKey, mapKey, "")
	if err != nil {
		log.Error("failed to check state, treating alert as new", "endpoint", p.EndpointName, "error", err)
		existing = nil
	}

	data, _ := json.Marshal(struct{ Slug string }{Slug: slug})
	if err := h.store.Set(ctx, "gatus", userKey, mapKey, "", data, h.config.StaleTimeout); err != nil {
		log.Error("failed to store state, continuing", "endpoint", p.EndpointName, "error", err)
	}

	isNew := existing == nil || ending
	// channels=notification suppresses the Live Activity; the isNew notification
	// below still fires so the outage reaches the user as a one-shot.
	if isNew && ov.AllowsActivity() {
		endedTTL := int(h.config.CleanupDelay.Seconds())
		staleTTL := int(h.config.StaleTimeout.Seconds())
		if err := pwClient.CreateActivity(ctx, slug, text.TruncateHard(p.EndpointName, 100), ov.PriorityOr(h.config.Priority), endedTTL, staleTTL); err != nil {
			log.Error("failed to create activity", "slug", slug, "error", err)
			if err := h.store.Delete(ctx, "gatus", userKey, mapKey, ""); err != nil {
				log.Warn("state store delete failed", "error", err, "provider", "gatus", "slug", slug)
			}
			return err
		}
		log.Info("created activity", "slug", slug, "endpoint", p.EndpointName)
	}

	stateText := text.TruncateHard(p.ResultErrors, 100)
	if stateText == "" {
		stateText = text.TruncateHard(p.Description, 100)
	}
	if stateText == "" {
		stateText = "Health Check Failed"
	}

	subtitle := h.subtitle(p)

	if ov.AllowsActivity() {
		firedAt := pushward.Int64Ptr(time.Now().Unix())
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
				FiredAt:       firedAt,
				URL:           text.SanitizeURL(p.EndpointURL),
			},
		}
		if err := pwClient.UpdateActivity(ctx, slug, req); err != nil {
			log.Error("failed to update activity", "slug", slug, "error", err)
			// Roll back the dedup state for a brand-new alert so a retry re-seeds
			// and re-sends the (isNew-gated) notification instead of being
			// permanently suppressed by the orphaned state row.
			if isNew {
				if err := h.store.Delete(ctx, "gatus", userKey, mapKey, ""); err != nil {
					log.Warn("state store delete failed", "error", err, "provider", "gatus", "slug", slug)
				}
			}
			return err
		}
		log.Info("updated activity", "slug", slug, "state", pushward.StateOngoing, "severity", "error")
	}

	if isNew && ov.AllowsNotification() {
		notifReq := h.buildNotification(p, slug, subtitle)
		notifReq.Body = p.EndpointName + text.SepDot + stateText
		notifReq.Level = ov.LevelOr(pushward.LevelActive)
		if err := ack.Send(ctx, pwClient, log, notifReq, slug); err != nil {
			log.Error("failed to send notification", "slug", slug, "error", err)
		}
	}
	return nil
}

func (h *Handler) handleResolved(ctx context.Context, userKey string, log *slog.Logger, pwClient *pushward.Client, p *gatusPayload) error {
	slug, mapKey := h.slugAndKey(p)
	// Before the state check, so a restart since TRIGGERED still stops it.
	ack.Cancel(ctx, pwClient, log, slug)

	existing, err := h.store.Get(ctx, "gatus", userKey, mapKey, "")
	if err != nil {
		log.Error("failed to check state", "endpoint", p.EndpointName, "error", err)
		return nil
	}
	if existing == nil {
		return nil // No prior TRIGGERED - skip routine RESOLVED
	}

	ov := overrides.FromContext(ctx)
	subtitle := h.subtitle(p)

	if ov.AllowsActivity() {
		content := pushward.Content{
			Template:      "alert",
			Progress:      1.0,
			State:         "Resolved",
			Icon:          "checkmark.circle.fill",
			Subtitle:      subtitle,
			AccentColor:   pushward.ColorGreen,
			Severity:      "info",
			SeverityLabel: severityLabel(p),
			URL:           text.SanitizeURL(p.EndpointURL),
		}
		h.ender.ScheduleEnd(userKey, mapKey, slug, content)
	} else {
		// ScheduleEnd normally clears the dedup row after the two-phase end.
		// With the activity suppressed it never runs, so drop the row here or
		// the next alert within the stale timeout would be deduped into silence.
		if err := h.store.Delete(ctx, "gatus", userKey, mapKey, ""); err != nil {
			log.Warn("state store delete failed", "error", err, "provider", "gatus", "slug", slug)
		}
	}

	// ?retract=1 takes the alert back instead of sending Resolved over it; the
	// Resolved still goes out when the retract reached no device.
	if ov.AllowsNotification() && (!ov.Retract() || !h.clients.Retract(ctx, userKey, log, slug)) {
		notifReq := h.buildNotification(p, slug, subtitle)
		notifReq.Body = "Resolved" + text.SepDot + p.EndpointName
		notifReq.Level = ov.LevelOr(pushward.LevelPassive)
		if err := pwClient.SendNotification(ctx, notifReq); err != nil {
			log.Error("failed to send notification", "slug", slug, "error", err)
		}
	}

	log.Info("scheduled end for activity", "slug", slug, "endpoint", p.EndpointName)
	return nil
}
