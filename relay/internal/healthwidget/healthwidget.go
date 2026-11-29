// Package healthwidget keeps the status widget a webhook URL names with
// ?widget=<slug>: one check per monitor, endpoint or app the relay has heard
// about, each at the severity of its last event. Several providers can feed
// one widget by naming the same slug with the same key: checks are stored per
// key, while the server keeps one widget per account.
package healthwidget

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"reflect"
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
	// maxStored caps the checks one widget keeps, and with it the read every
	// webhook does, against a source that keeps posting new names (preview
	// apps of an ApplicationSet). Past it the best severity goes first, the
	// one heard from longest ago within it.
	maxStored = 100
	// restartAge is how old a check must be to go when the widget has to be
	// created again. Deleting the widget in the app thereby clears the marks
	// of services that no longer report, while a burst of webhooks that
	// re-creates it together keeps all of its checks.
	restartAge = time.Minute
	// maxSends bounds the writes of one update (see sync).
	maxSends = 3
	// mixedName is the widget's name when its checks come from more than one
	// source.
	mixedName = "Health"
)

// timeout bounds the widget writes, which the webhook waits for. It is under
// the 7.5 s the client sleeps at least before its 5th attempt, so a write the
// server keeps failing always ends on this deadline, which the breaker counts
// as an abort and not as a fault. A var so tests can shorten it.
var timeout = 5 * time.Second

// Check is one service's state as of the event in hand.
type Check struct {
	Source   string // the provider's display name, also the widget's name
	ID       string // stable within Source: a monitor id, an endpoint, an app
	Label    string // read by VoiceOver and listed in the app; ID when blank
	Severity string // a widget severity: critical, warning, info or success
}

type record struct {
	Source   string    `json:"source"`
	Label    string    `json:"label"`
	Severity string    `json:"severity"`
	At       time.Time `json:"at"` // when the webhook came in
}

// entry is a stored check under its store sub-key.
type entry struct {
	key string
	record
}

// Update records c and sends the widget the request names. Without ?widget it
// does nothing. Every failure is logged and dropped, so the widget never fails
// the webhook it rides on, and none counts as a fault on the tenant's breaker:
// a 403 for a key without the widgets scope is a 4xx, which counts as
// reachable, and a server error runs into timeout.
func Update(ctx context.Context, store state.Store, clients *client.Pool, userKey string, log *slog.Logger, c Check) {
	slug := overrides.FromContext(ctx).Widget()
	if slug == "" {
		return
	}
	log = log.With("widget", slug)
	label := text.TruncateHard(cmp.Or(strings.TrimSpace(c.Label), c.ID), pushward.MaxWidgetCheckLabelRune)
	data, _ := json.Marshal(record{Source: c.Source, Label: label, Severity: c.Severity, At: time.Now()})
	if err := store.Set(ctx, storeProvider, userKey, slug, c.Source+":"+c.ID, data, checkTTL); err != nil {
		log.Warn("failed to store widget check", "error", err)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	w := &widget{store: store, cl: clients.Get(userKey), userKey: userKey, slug: slug, log: log}
	if err := w.sync(ctx); err != nil {
		log.Warn("failed to update health widget", "error", err)
		return
	}
	log.Info("health widget updated", "check", label, "severity", c.Severity)
}

type widget struct {
	store   state.Store
	cl      *pushward.Client
	userKey string
	slug    string
	log     *slog.Logger
}

// errNoChecks is a group that came back empty right after this update's own
// write, which only a failing store does.
var errNoChecks = errors.New("no widget checks stored")

// sync sends the widget built from the stored checks, then reads them again
// and sends again while they changed in the meantime. Webhooks for one widget
// run at once, on one replica or several, and the server keeps whichever
// write lands last; since each update stops only once a read taken after its
// own write landed matches what it sent, the last write to land carries every
// check stored before it.
func (w *widget) sync(ctx context.Context) error {
	var sent *pushward.CreateWidgetRequest
	for i := 0; ; i++ {
		entries, err := w.load(ctx)
		if err != nil {
			return err
		}
		req := request(w.slug, entries)
		if sent != nil && reflect.DeepEqual(req, *sent) || i == maxSends {
			return nil
		}
		if err := w.send(ctx, &req); err != nil {
			return err
		}
		sent = &req
	}
}

// load reads the widget's checks and drops the ones past maxStored from the
// store.
func (w *widget) load(ctx context.Context) ([]entry, error) {
	group, err := w.store.GetGroup(ctx, storeProvider, w.userKey, w.slug)
	if err != nil {
		return nil, err
	}
	entries := make([]entry, 0, len(group))
	for k, v := range group {
		var r record
		if json.Unmarshal(v, &r) == nil {
			entries = append(entries, entry{key: k, record: r})
		}
	}
	if len(entries) == 0 {
		return nil, errNoChecks
	}
	if len(entries) <= maxStored {
		return entries, nil
	}
	slices.SortFunc(entries, func(a, b entry) int {
		return cmp.Or(cmp.Compare(pushward.CheckRank(b.Severity), pushward.CheckRank(a.Severity)), a.At.Compare(b.At))
	})
	drop := len(entries) - maxStored
	w.delete(ctx, entries[:drop])
	return entries[drop:], nil
}

// send PATCHes the widget, which reloads it on the devices. A POST to a slug
// that exists stores the content but pushes nothing, so it is only for a
// widget the server does not have: a new one, or one deleted in the app,
// which starts over from the checks heard just now.
func (w *widget) send(ctx context.Context, req *pushward.CreateWidgetRequest) error {
	content := req.Content
	patch := pushward.UpdateWidgetRequest{Name: req.Name, Content: &content}
	if content.Subtitle == "" {
		patch.ClearContent = []string{"subtitle"}
	}
	var herr *pushward.HTTPError
	if err := w.cl.UpdateWidget(ctx, w.slug, patch); !errors.As(err, &herr) || herr.StatusCode != http.StatusNotFound {
		return err
	}
	entries, err := w.load(ctx)
	if err != nil {
		return err
	}
	var kept, gone []entry
	for _, e := range entries {
		if time.Since(e.At) > restartAge {
			gone = append(gone, e)
		} else {
			kept = append(kept, e)
		}
	}
	w.delete(ctx, gone)
	if len(kept) == 0 {
		return errNoChecks
	}
	*req = request(w.slug, kept)
	return w.cl.CreateWidget(ctx, *req)
}

func (w *widget) delete(ctx context.Context, entries []entry) {
	for _, e := range entries {
		if err := w.store.Delete(ctx, storeProvider, w.userKey, w.slug, e.key); err != nil {
			w.log.Warn("failed to drop widget check", "error", err)
		}
	}
}

// request builds the status widget from the stored checks: the worst first
// (alphabetical within a severity), cut to the server's 20, with the
// summary over all of them as the label and severity older apps draw, and
// the checks that are down as the subtitle.
func request(slug string, entries []entry) pushward.CreateWidgetRequest {
	slices.SortFunc(entries, func(a, b entry) int {
		return cmp.Or(cmp.Compare(pushward.CheckRank(a.Severity), pushward.CheckRank(b.Severity)),
			strings.Compare(a.Label, b.Label), strings.Compare(a.key, b.key))
	})
	checks := make([]pushward.WidgetCheck, 0, len(entries))
	var down []string
	name := ""
	for _, e := range entries {
		checks = append(checks, pushward.WidgetCheck{Label: e.Label, Severity: e.Severity})
		if e.Severity == pushward.SeverityCritical || e.Severity == pushward.SeverityWarning {
			down = append(down, e.Label)
		}
		switch name {
		case "":
			name = e.Source
		case e.Source:
		default:
			name = mixedName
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
