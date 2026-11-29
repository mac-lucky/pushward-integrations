// Package healthwidget keeps the status widget a webhook URL names with
// ?widget=<slug>: one check per monitor, endpoint or app the relay has heard
// about, each at the severity of its last event. Several providers can feed
// one widget by naming the same slug.
package healthwidget

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/mac-lucky/pushward-integrations/relay/internal/client"
	"github.com/mac-lucky/pushward-integrations/relay/internal/overrides"
	"github.com/mac-lucky/pushward-integrations/relay/internal/state"
	"github.com/mac-lucky/pushward-integrations/shared/pushward"
	"github.com/mac-lucky/pushward-integrations/shared/text"
)

const (
	// storeProvider is the store namespace every source shares, so two
	// providers naming one slug add to one widget instead of overwriting it.
	storeProvider = "widget"
	// checkTTL is how long a check stays without a webhook. These sources
	// report changes only, so a healthy check can be quiet for weeks; one
	// that was deleted at the source drops off after this.
	checkTTL = 30 * 24 * time.Hour
	// timeout bounds the widget write, which the webhook waits for.
	timeout = 5 * time.Second
	// mixedName is the widget's name when its checks come from more than one
	// source.
	mixedName = "Health"
)

// Check is one service's state as of the event in hand.
type Check struct {
	Source   string // the provider's display name, also the widget's name
	ID       string // stable within Source: a monitor id, an endpoint, an app
	Label    string // read by VoiceOver and listed in the app; ID when blank
	Severity string // a widget severity: critical, warning, info or success
}

type record struct {
	Source   string `json:"source"`
	Label    string `json:"label"`
	Severity string `json:"severity"`
}

// Update records c and posts the widget the request names. Without ?widget it
// does nothing. Every failure is logged and dropped, so the widget never fails
// the webhook it rides on; a key without the widgets scope gets a 403, which
// like any 4xx counts as reachable, not as a fault, on the tenant's breaker.
func Update(ctx context.Context, store state.Store, clients *client.Pool, userKey string, log *slog.Logger, c Check) {
	slug := overrides.FromContext(ctx).Widget()
	if slug == "" {
		return
	}
	log = log.With("widget", slug)
	label := text.TruncateHard(cmp.Or(strings.TrimSpace(c.Label), c.ID), pushward.MaxWidgetCheckLabelRune)
	data, _ := json.Marshal(record{Source: c.Source, Label: label, Severity: c.Severity})
	if err := store.Set(ctx, storeProvider, userKey, slug, c.Source+":"+c.ID, data, checkTTL); err != nil {
		log.Warn("failed to store widget check", "error", err)
		return
	}
	// Read after the write, so a check another webhook stored meanwhile is in.
	group, err := store.GetGroup(ctx, storeProvider, userKey, slug)
	if err != nil || len(group) == 0 {
		log.Warn("failed to read widget checks", "error", err)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := clients.Get(userKey).CreateWidget(ctx, request(slug, group)); err != nil {
		log.Warn("failed to update health widget", "error", err)
		return
	}
	log.Info("health widget updated", "check", label, "severity", c.Severity)
}

// request builds the status widget from the stored checks: the worst first
// (alphabetical within a severity), cut to the server's 20, with the
// summary over all of them as the label and severity older apps draw, and
// the checks that are down as the subtitle.
func request(slug string, group map[string]json.RawMessage) pushward.CreateWidgetRequest {
	var checks []pushward.WidgetCheck
	var down []string
	name := ""
	for _, k := range slices.Sorted(maps.Keys(group)) {
		var r record
		if json.Unmarshal(group[k], &r) != nil {
			continue
		}
		checks = append(checks, pushward.WidgetCheck{Label: r.Label, Severity: r.Severity})
		switch name {
		case "":
			name = r.Source
		case r.Source:
		default:
			name = mixedName
		}
	}
	slices.SortStableFunc(checks, func(a, b pushward.WidgetCheck) int {
		return cmp.Or(cmp.Compare(pushward.CheckRank(a.Severity), pushward.CheckRank(b.Severity)), strings.Compare(a.Label, b.Label))
	})
	for _, c := range checks {
		if c.Severity == pushward.SeverityCritical || c.Severity == pushward.SeverityWarning {
			down = append(down, c.Label)
		}
	}
	severity, label := pushward.SummarizeChecks(checks)
	return pushward.CreateWidgetRequest{
		Slug: slug,
		Name: name,
		Content: pushward.WidgetContent{
			Template: pushward.WidgetTemplateStatus,
			Label:    label,
			Severity: severity,
			Subtitle: text.Truncate(strings.Join(down, ", "), 256),
			Checks:   checks[:min(len(checks), pushward.MaxWidgetChecks)],
		},
	}
}
