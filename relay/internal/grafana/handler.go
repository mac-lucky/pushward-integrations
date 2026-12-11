package grafana

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"

	"github.com/mac-lucky/pushward-integrations/relay/internal/ack"
	"github.com/mac-lucky/pushward-integrations/relay/internal/auth"
	"github.com/mac-lucky/pushward-integrations/relay/internal/client"
	"github.com/mac-lucky/pushward-integrations/relay/internal/config"
	"github.com/mac-lucky/pushward-integrations/relay/internal/humautil"
	"github.com/mac-lucky/pushward-integrations/relay/internal/metrics"
	"github.com/mac-lucky/pushward-integrations/relay/internal/overrides"
	"github.com/mac-lucky/pushward-integrations/relay/internal/state"
	"github.com/mac-lucky/pushward-integrations/shared/pushward"
	"github.com/mac-lucky/pushward-integrations/shared/text"
)

// Handler processes Grafana alerting webhooks.
type Handler struct {
	clients *client.Pool
	config  *config.GrafanaConfig
	store   state.Store
}

// RegisterRoutes registers the Grafana webhook endpoint with the Huma API.
func RegisterRoutes(api huma.API, store state.Store, clients *client.Pool, cfg *config.GrafanaConfig) {
	h := &Handler{clients: clients, config: cfg, store: store}
	humautil.RegisterWebhook(api, "/grafana", "post-grafana-webhook",
		"Receive Grafana alert webhook",
		"Processes Grafana alerting webhook payloads and sends push notifications for each alert.",
		[]string{"Grafana"}, h.handleWebhook)
}

type grafanaPayload struct {
	Alerts   []alert `json:"alerts"`
	GroupKey string  `json:"groupKey"`
}

type alert struct {
	Status       string            `json:"status"`
	Labels       map[string]string `json:"labels"`
	Annotations  map[string]string `json:"annotations"`
	StartsAt     string            `json:"startsAt"`
	Fingerprint  string            `json:"fingerprint"`
	GeneratorURL string            `json:"generatorURL"`
	DashboardURL string            `json:"dashboardURL"`
	PanelURL     string            `json:"panelURL"`
	SilenceURL   string            `json:"silenceURL"`
	Values       map[string]any    `json:"values"`
	ValueString  string            `json:"valueString"`
	ImageURL     string            `json:"imageURL"`
}

// alertGroup collects alerts sharing the same alertname within a single webhook payload.
type alertGroup struct {
	alertname string
	firing    []alert
	resolved  []alert
}

// alertGroupState is the JSON-serialized state stored for dedup.
type alertGroupState struct {
	Firing   []string `json:"firing"`
	Resolved []string `json:"resolved"`
	// Unsent marks a last push whose send failed: it equals no state, so the
	// next webhook goes out, and its alerts firing are still those of the push
	// before, or none after a resolve.
	Unsent bool `json:"unsent,omitempty"`
	// Keyed marks a "" row written since every push names an instance and
	// the group records track them. A row without it is from before, and
	// carriedOver reads what its push left in the apps.
	Keyed bool `json:"keyed,omitempty"`
}

// With ?retract=1 an alert name keeps its state in rows by sub key. lastSub
// holds the name's last push, which the dedup check and the ack repeats
// compare against, as the "" row does without retract=1. A push without
// retract=1 drops it, and the "" row it writes is the last push again. Each
// notification group of the name has a row of its own (groupSubPrefix plus
// its hashed groupKey) with the alerts it reported firing, and a webhook
// writes only its own group's row, so concurrent groups of one name never
// overwrite each other.
const (
	lastSub        = "last"
	groupSubPrefix = "g-"
)

// groupSub is the sub key of a notification group's row. A payload without a
// groupKey counts as one group.
func groupSub(groupKey string) string { return groupSubPrefix + text.HashHex(groupKey, 8) }

func (s *alertGroupState) equals(other *alertGroupState) bool {
	if other == nil || other.Unsent {
		return false
	}
	a := slices.Clone(s.Firing)
	b := slices.Clone(other.Firing)
	slices.Sort(a)
	slices.Sort(b)
	if !slices.Equal(a, b) {
		return false
	}
	a = slices.Clone(s.Resolved)
	b = slices.Clone(other.Resolved)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

// PushWard's metadata limits, all four of which the server enforces on
// POST /notifications and any one of which rejects the whole request with a 400
// - the notification is then simply lost, since the relay has nowhere to retry
// a rejected payload to.
//
// maxMetaBytes is the one that actually binds. The per-value cap is 4096, but
// twenty values at even 512 come to 10 KB, which is over the aggregate budget:
// filling the slots with long Grafana annotations used to build a payload the
// server refused. So the budget is tracked as it is spent rather than
// approximated by a per-value constant, and maxMetaValueLen is now only a
// readability cap on any single entry.
const (
	maxMetaEntries  = 20
	maxMetaKeyLen   = 64
	maxMetaValueLen = 512
	maxMetaBytes    = 8 * 1024
)

// metaMap is a capped metadata map that silently drops entries once either the
// slot count or the byte budget is exhausted. Dropping the tail is deliberate:
// callers add the fixed, most useful entries first (see buildGroupedMetadata),
// so what gets dropped is the least important detail rather than the alert.
type metaMap struct {
	m     map[string]string
	bytes int
}

func newMetaMap() *metaMap { return &metaMap{m: make(map[string]string, maxMetaEntries)} }

func (m *metaMap) add(k, v string) {
	if v == "" || m.full() {
		return
	}
	k = metaKey(k)
	// Bail before TruncateHard, which walks the whole string and allocates a
	// []rune over it: a kept value is at least one byte, so if the key alone
	// does not fit there is nothing to truncate for. Grafana annotations are
	// routinely kilobytes, and a big alert group drops far more than it keeps.
	if m.bytes+len(k)+1 > maxMetaBytes {
		return
	}
	v = text.TruncateHard(v, maxMetaValueLen)
	// Same accounting the server does: key plus value, in bytes not runes.
	cost := len(k) + len(v)
	if m.bytes+cost > maxMetaBytes {
		return
	}
	m.m[k] = v
	m.bytes += cost
}

// full reports whether neither a slot nor a single byte remains. Entries are
// only ever added, never evicted, so a caller looping over alerts can stop
// building values once this is true.
func (m *metaMap) full() bool {
	return len(m.m) >= maxMetaEntries || m.bytes+1 > maxMetaBytes
}

// metaKey is the stored form of a key. buildGroupedMetadata synthesises keys
// from Grafana labels (`instance (firing)`, `instance fingerprint`), which run
// past the server's 64-rune key cap.
func metaKey(k string) string { return text.TruncateHard(k, maxMetaKeyLen) }

// has reports whether a key is already taken, so callers can disambiguate
// before spending a slot on an entry that would overwrite another. It applies
// the same truncation `add` does - otherwise two keys that differ only past
// rune 64 would look distinct here and collide in the map.
func (m *metaMap) has(k string) bool {
	_, ok := m.m[metaKey(k)]
	return ok
}

func (m *metaMap) result() map[string]string {
	if len(m.m) > 0 {
		return m.m
	}
	return nil
}

// formatGroupSubtitle builds subtitle like "Grafana · 3 firing, 1 resolved".
func formatGroupSubtitle(firing, resolved int) string {
	var parts []string
	if firing > 0 {
		parts = append(parts, fmt.Sprintf("%d firing", firing))
	}
	if resolved > 0 {
		parts = append(parts, fmt.Sprintf("%d resolved", resolved))
	}
	if len(parts) == 0 {
		return "Grafana"
	}
	return "Grafana" + text.SepDot + strings.Join(parts, ", ")
}

func (h *Handler) handleWebhook(ctx context.Context, input *struct {
	Body grafanaPayload
},
) (*humautil.WebhookResponse, error) {
	arrived := time.Now()
	ctx = metrics.WithProvider(ctx, "grafana")
	userKey := auth.KeyFromContext(ctx)
	log := slog.With("tenant", auth.KeyHash(userKey))
	cl := h.clients.Get(userKey)

	// Grafana is notification-only, so channels=activity leaves nothing to send.
	ov := overrides.FromContext(ctx)
	if !ov.AllowsNotification() {
		return humautil.NewOK(), nil
	}

	// Group alerts by alertname, preserving insertion order.
	groups, groupOrder := h.groupAlerts(log, input.Body.Alerts)

	var apiErr error
	retract := ov.Retract()
	// pairing sends each alert name's pairing rows once every push of the
	// webhook went out, so near the end of the account's quota the rows of
	// one name do not use up what a later name's push needs. Each takes the
	// contexts its rows go out on and its record is written on, and with
	// skip only counts the rows.
	var pairing []func(rctx, writes context.Context, skip bool) (rowsLeft, bool)
	// full lists the alert names whose groups past maxNameRecords go
	// unpaired in this webhook, logged once at its end.
	var full []string
	markFull := func(alertname string) {
		if !slices.Contains(full, alertname) {
			full = append(full, alertname)
		}
	}
	for _, alertname := range groupOrder {
		g := groups[alertname]

		// Check state for dedup. Use the collision-resistant hash (matching the
		// CollapseID derivation) - text.Slug collapses distinct alertnames like
		// "High CPU"/"high_cpu" to one key, cross-contaminating dedup.
		stateKey := text.SlugHash("grafana", alertname, 6)

		// A group with nothing firing left stops the repeats of its alert
		// (?ack=1) ahead of the dedup check. The tag comes from the collapse
		// id, so this needs no state and works after a restart.
		firing := len(g.firing) > 0
		if !firing {
			ack.Cancel(ctx, cl, log, stateKey)
		}

		currentState := h.buildState(g)
		ownSub := groupSub(input.Body.GroupKey)
		keys := instanceKeysOf(g)
		var prev *alertGroupState
		var tracked, elsewhere bool
		// recs is nil with ?retract=1, whose pushes the apps do not count, and
		// when the rows could not be read.
		var recs *nameRecords
		if ov.Retract() {
			prev, tracked, elsewhere = h.loadName(ctx, userKey, stateKey, ownSub, g, log)
			if firing {
				// Written before the push goes out, so another group of the
				// name resolving meanwhile sees it and does not retract.
				h.updateState(ctx, userKey, stateKey, ownSub, currentState, log)
			}
		} else {
			var past bool
			prev, recs, past = h.loadLast(ctx, userKey, stateKey, recordSub(input.Body.GroupKey), log)
			if past {
				markFull(alertname)
			}
		}
		if currentState.equals(prev) {
			if ov.Retract() && !firing {
				// The name's last push already resolved these alerts, so
				// this group's row goes as it would after its own resolve.
				h.updateState(ctx, userKey, stateKey, ownSub, currentState, log)
			}
			// Grafana's repeats keep the group's record alive while its
			// alerts fire, as the last push's row is not. A record whose
			// webhook is still pairing is left to that webhook's last write:
			// a repeat, such as a second delivery of that webhook, built from
			// the record as read would write over what the rows recorded.
			if recs != nil && !recs.inFlight() {
				recs.next(g, keys, nil, log)
				h.saveRecord(ctx, userKey, recs, false, log)
			}
			log.Debug("alert state unchanged, skipping", "alertname", stateKey)
			continue
		}

		// ?retract=1 takes the alert name's push back instead of sending
		// Resolved over it, when this group was recorded firing and no other
		// group of the name may still fire. Any doubt, and a retract that
		// reached no device, sends the Resolved. The collapse id is stateKey.
		if !firing && retract && tracked && !elsewhere {
			if h.clients.Retract(ctx, userKey, log, stateKey) {
				h.saveName(ctx, userKey, stateKey, ownSub, currentState, log)
				continue
			}
			// The rest of this webhook resolves without retracting: what kept
			// this one from reaching (the account's rate limit, no device)
			// holds for them too, and each would wait out its own timeout.
			retract = false
		}

		// Build and send notification.
		var older *instanceKey
		if recs != nil {
			var pinned *instanceKey
			pinned, older = carriedOver(prev, g)
			recs.next(g, keys, pinned, log)
		}
		named := keys.pick(recs, firing)
		var req pushward.SendNotificationRequest
		if len(g.firing)+len(g.resolved) == 1 {
			req = h.buildSingleNotification(g)
		} else {
			req = h.buildGroupedNotification(g, named)
		}
		if ov.Retract() {
			// The apps keep a retracted push in their history with its
			// firing body, and no resolved push follows it. Named, the alert
			// would count as firing for good; unnamed, the apps list the
			// source's pushes by thread.
			delete(req.Metadata, "alertname")
		}
		req.Level = ov.LevelOr(req.Level)

		// Only a fingerprint that was not firing before starts repeats. A
		// group that changed by resolving some of its alerts goes out plain,
		// so an alert already acknowledged does not start over.
		identity := ""
		if newlyFiring(g, prev) {
			identity = stateKey
		}
		if recs != nil {
			// Written before the push goes out, so a group that changes the
			// same instance at the same moment reads what fires here once its
			// own push is out.
			h.saveRecord(ctx, userKey, recs, true, log)
		}
		if err := ack.Send(ctx, cl, log, req, identity); err != nil {
			log.Error("failed to send notification", "alertname", alertname, "error", err)
			apiErr = err
			if recs != nil {
				// No rows follow, so the record is written again as one no
				// webhook is pairing, which a repeat before Grafana's retry
				// builds again. Detached, as the push may have ended with
				// the caller gone.
				wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), detachedWriteTimeout)
				h.saveRecord(wctx, userKey, recs, false, log)
				cancel()
			}
			// With no last push read (none, or the read failed) there are no
			// alerts to keep, and writing over a row that was not read would
			// drop the ones acknowledged repeats compare against.
			if ov.Retract() && prev != nil {
				// The push may have reached the devices or not, so the last
				// push is marked unsent: it compares as changed, keeps the
				// alerts acknowledged repeats compare against, and unlike no
				// row at all keeps a "" row from standing in for it.
				failed := *prev
				failed.Unsent = true
				// A resolve has stopped the name's repeats already, so its
				// alerts firing again repeat again.
				if !firing {
					failed.Firing = nil
				}
				// Detached, as a send cut short by the caller leaving ends
				// with its context already done.
				wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), detachedWriteTimeout)
				h.setState(wctx, userKey, stateKey, lastSub, &failed, log)
				cancel()
			}
			continue
		}
		log.Info("notification sent", "alertname", alertname,
			"firing", len(g.firing), "resolved", len(g.resolved))

		// The pairing rows wait for the webhook's other pushes. A push that
		// fails sends none, so an instance the apps count as firing stays so
		// until Grafana's retry.
		if recs != nil {
			if named != nil && !recs.mark(named, stamp(), firing) {
				log.Warn("open keys capped, instance not recorded", "alertname", alertname, "cap", maxRecordKeys)
			}
			pairing = append(pairing, func(rctx, writes context.Context, skip bool) (left rowsLeft, failed bool) {
				if skip {
					left.count(pairingRows(recs, g, keys, named, older, firing), maxPairingRows)
				} else {
					left, failed = h.sendPairingRows(rctx, cl, log, userKey, recs, g, keys, named, older, firing)
				}
				if recs.trimmed {
					markFull(alertname)
				}
				// Not on the rows' context, so rows that ran out of time
				// still leave what they sent recorded.
				wctx, cancel := context.WithTimeout(writes, detachedWriteTimeout)
				h.saveRecord(wctx, userKey, recs, false, log)
				cancel()
				return left, failed
			})
		}

		// Store state after successful send.
		if ov.Retract() {
			h.saveName(ctx, userKey, stateKey, ownSub, currentState, log)
		} else {
			currentState.Keyed = true
			h.updateState(ctx, userKey, stateKey, "", currentState, log)
			// The "" row is the last push now. Only this row: the g- rows
			// still show what other groups have firing.
			if err := h.store.Delete(ctx, "grafana", userKey, stateKey, lastSub); err != nil {
				log.Warn("failed to delete alert state", "key", stateKey, "error", err)
			}
		}
	}
	// Detached: Grafana may have hung up by now, say while a later name's
	// push waited on retries, and its retry skips the pushes already sent,
	// so nothing else would send their rows. Once one row is refused or runs
	// out of retries or time, the rows after it would fail the same way and
	// are only counted.
	rctx, cancel := context.WithDeadline(context.WithoutCancel(ctx), arrived.Add(pairingWithin))
	// The record writes after the rows share a bound of their own. When the
	// pushes alone ran close to it, the writes still get lateRecordsWithin:
	// a record left unwritten loses which instance its push named, and the
	// answer cannot come before the pushes anyway.
	recordsBy := arrived.Add(recordsWithin)
	if late := time.Now().Add(lateRecordsWithin); late.After(recordsBy) {
		recordsBy = late
	}
	writes, wcancel := context.WithDeadline(context.WithoutCancel(ctx), recordsBy)
	var left rowsLeft
	failed := false
	for _, send := range pairing {
		l, f := send(rctx, writes, failed)
		left.add(l)
		failed = failed || f
	}
	cancel()
	wcancel()
	if failed {
		log.Warn("pairing rows dropped after a failed one", "rows", left.firing+left.resolved,
			"instances_left_firing", left.firing, "instances_left_resolved", left.resolved)
	}
	if len(full) > 0 {
		log.Warn("alert records full, groups past the cap left unpaired", "alertnames", full, "cap", maxNameRecords)
	}

	// The loop above keeps going after a failure, so apiErr holds the last one.
	// Any of them being an upstream refusal of this caller's key means the rest
	// were too, so mapping the last is as good as mapping the first.
	if apiErr != nil {
		return nil, humautil.UpstreamError(apiErr)
	}
	return humautil.NewOK(), nil
}

// groupAlerts partitions alerts by alertname, skipping unknown statuses.
func (h *Handler) groupAlerts(log *slog.Logger, alerts []alert) (map[string]*alertGroup, []string) {
	groups := make(map[string]*alertGroup)
	var order []string

	for _, a := range alerts {
		if a.Status != "firing" && a.Status != "resolved" {
			log.Warn("unknown alert status", "status", a.Status, "fingerprint", a.Fingerprint)
			continue
		}

		alertname := a.Labels["alertname"]
		if alertname == "" {
			alertname = "Grafana Alert"
		}

		g, exists := groups[alertname]
		if !exists {
			g = &alertGroup{alertname: alertname}
			groups[alertname] = g
			order = append(order, alertname)
		}

		if a.Status == "firing" {
			g.firing = append(g.firing, a)
		} else {
			g.resolved = append(g.resolved, a)
		}
	}
	return groups, order
}

// buildState creates the fingerprint-set state for a group.
func (h *Handler) buildState(g *alertGroup) *alertGroupState {
	s := &alertGroupState{
		Firing:   make([]string, 0, len(g.firing)),
		Resolved: make([]string, 0, len(g.resolved)),
	}
	for _, a := range g.firing {
		s.Firing = append(s.Firing, a.Fingerprint)
	}
	for _, a := range g.resolved {
		s.Resolved = append(s.Resolved, a.Fingerprint)
	}
	return s
}

// loadLast returns the alert name's last push, or nil when there is none, and
// the records of its notification groups as the group at sub reads them. Both
// are nil when the rows cannot be read. A nil last push compares as changed,
// so a store error never drops a notification. full reports that groups past
// maxNameRecords go unpaired: this one, which then gets no record and a nil
// recs, as the name holds that many records and none is its own, or others
// left out of recs.
func (h *Handler) loadLast(ctx context.Context, userKey, stateKey, sub string, log *slog.Logger) (last *alertGroupState, recs *nameRecords, full bool) {
	rows, err := h.store.GetGroup(ctx, "grafana", userKey, stateKey)
	if err != nil {
		log.Warn("failed to read alert state", "key", stateKey, "error", err)
		return nil, nil, false
	}
	if raw, ok := rows[""]; ok {
		last = decodeState(raw, stateKey, log)
	}
	_, stored := rows[sub]
	if !stored && len(recordSubs(rows)) >= maxNameRecords {
		return last, nil, true
	}
	trimmed := trimRecords(rows, sub)
	recs = &nameRecords{stateKey: stateKey, sub: sub, all: decodeRecords(rows, stateKey, log), stored: stored, trimmed: trimmed}
	return last, recs, trimmed
}

func decodeState(raw json.RawMessage, stateKey string, log *slog.Logger) *alertGroupState {
	var s alertGroupState
	if err := json.Unmarshal(raw, &s); err != nil {
		log.Warn("failed to decode alert state", "key", stateKey, "error", err)
		return nil
	}
	return &s
}

// loadName reads every row of an alert name (?retract=1) in one query. last is
// the name's last push. tracked reports that this group's row has alerts
// firing. elsewhere reports that another alert of the name may still fire:
// another group's row lists one this webhook does not resolve, a row could not
// be read, or there is a "" row. That one was written without retract=1 or
// before groups had rows of their own, and shows only the group that posted
// last, so other groups may fire unrecorded until it expires. Until the
// name's first push or retract writes the "last" row it is also the last push,
// so a name already pushed is not pushed again, nor its acknowledged repeats
// started over.
func (h *Handler) loadName(ctx context.Context, userKey, stateKey, ownSub string, g *alertGroup, log *slog.Logger) (last *alertGroupState, tracked, elsewhere bool) {
	rows, err := h.store.GetGroup(ctx, "grafana", userKey, stateKey)
	if err != nil {
		log.Warn("failed to read alert state", "key", stateKey, "error", err)
		return nil, false, true
	}
	older, elsewhere := rows[""]
	if raw, ok := rows[lastSub]; ok {
		last = decodeState(raw, stateKey, log)
	} else if elsewhere {
		last = decodeState(older, stateKey, log)
	}
	for sub, raw := range rows {
		if !strings.HasPrefix(sub, groupSubPrefix) {
			continue
		}
		switch s := decodeState(raw, stateKey, log); {
		case s == nil:
			elsewhere = true
		case sub == ownSub:
			tracked = len(s.Firing) > 0
		case len(firingElsewhere(g, s)) > 0:
			elsewhere = true
		}
	}
	return last, tracked, elsewhere
}

// saveName stores the alert name's last push once it went out or was
// retracted, and drops this group's row once nothing in it fires. A resolve
// is kept as the last push too: without it a "" row would count as the last
// push again, and the alert firing anew would be skipped as a repeat of it.
func (h *Handler) saveName(ctx context.Context, userKey, stateKey, ownSub string, current *alertGroupState, log *slog.Logger) {
	h.setState(ctx, userKey, stateKey, lastSub, current, log)
	if len(current.Firing) == 0 {
		h.updateState(ctx, userKey, stateKey, ownSub, current, log)
	}
}

// newlyFiring reports whether g fires an alert that prev did not have firing.
// A nil prev (no state, or an unreadable one) makes every firing alert new.
func newlyFiring(g *alertGroup, prev *alertGroupState) bool {
	for _, a := range g.firing {
		if prev == nil || !slices.Contains(prev.Firing, a.Fingerprint) {
			return true
		}
	}
	return false
}

// firingElsewhere lists the alerts prev had firing that g neither fires nor
// resolves: those of another group under the same alert name. An alert g
// resolves is resolved for every group that holds it.
func firingElsewhere(g *alertGroup, prev *alertGroupState) []string {
	if prev == nil {
		return nil
	}
	var out []string
	for _, fp := range prev.Firing {
		in := func(a alert) bool { return a.Fingerprint == fp }
		if !slices.ContainsFunc(g.firing, in) && !slices.ContainsFunc(g.resolved, in) {
			out = append(out, fp)
		}
	}
	return out
}

// updateState stores current in the row sub of the alert name, or deletes the
// row when nothing in current fires.
func (h *Handler) updateState(ctx context.Context, userKey, stateKey, sub string, current *alertGroupState, log *slog.Logger) {
	if len(current.Firing) == 0 {
		// All resolved - delete state.
		if err := h.store.Delete(ctx, "grafana", userKey, stateKey, sub); err != nil {
			log.Warn("failed to delete alert state", "key", stateKey, "error", err)
		}
		return
	}
	h.setState(ctx, userKey, stateKey, sub, current, log)
}

// setState stores current in the row sub of the alert name for StaleTimeout.
func (h *Handler) setState(ctx context.Context, userKey, stateKey, sub string, current *alertGroupState, log *slog.Logger) {
	data, err := json.Marshal(current)
	if err != nil {
		log.Warn("failed to marshal alert state", "key", stateKey, "error", err)
		return
	}
	if err := h.store.Set(ctx, "grafana", userKey, stateKey, sub, data, h.config.StaleTimeout); err != nil {
		log.Warn("failed to store alert state", "key", stateKey, "error", err)
	}
}

// The PushWard apps show a source as alerts while its newest notification
// names one (the alertname entry). They keep the newest notification per
// alert name and instance and count it firing unless its body starts with
// "Resolved" and the dot separator. The instance is the first of
// instanceKeyLabels set in the metadata, else the fingerprint, else none, and
// then the notification counts on its own. A push about one alert names its
// own instance, so its resolved push replaces it. A push about a group names
// one instance of the group, so the group's next push replaces that one, but
// the apps would count an instance that pushed before and resolved inside a
// group as firing for good. Such an instance gets a resolved notification of
// its own without a push (a pairing row).
//
// Several notification groups of one alert name fire under one instance when
// a policy groups by a label the apps do not tell instances apart by, and the
// apps file their notifications together. Each group keeps a record of the
// alerts it lists firing and of the notifications it filed, by instance, and
// the records of all the name's groups tell whether anything still fires
// under an instance and whether the apps count it. A group that fires under
// an instance copies into its own record the newest notification another
// group filed there while it reads as firing, so the group's repeats keep it
// known after the other group's record expired. An instance gets a pairing row
// only once nothing fires there in any group, and a resolved push about an
// instance where another group still fires is followed by a notification
// without a push that files it as firing again.
const (
	// recordSubPrefix starts the sub key of a notification group's record.
	recordSubPrefix = "o-"
	// maxPairingRows caps the notifications without a push one alert name
	// sends per webhook.
	maxPairingRows = 32
	// maxRecordKeys caps the instances a group's record holds, and
	// maxRecordAlerts both the alerts it lists firing and those it keeps as
	// resolved for the records of other groups.
	maxRecordKeys   = 256
	maxRecordAlerts = 256
	// maxNameRecords caps the group records an alert name holds, and so the
	// records each of its webhooks reads and decodes. A group without one
	// when the name holds that many gets none: its pushes go out as they
	// would without records, and it sends no pairing rows and leaves the
	// other groups nothing to read. Groups that many are nearly always
	// groups of one alert, whose resolved push replaces their firing one.
	maxNameRecords = 64
	// pendingFor is how long a record written before its webhook's push went
	// out stands for a webhook still pairing, unless the webhook's last
	// write of it came first. Far longer than a webhook takes: a push takes
	// up to about 30s with retries, and the rows stop pairingWithin after
	// the webhook arrived.
	pendingFor = 10 * time.Minute
)

// pairingWithin is how long after its webhook arrived a pairing row still
// goes out, and recordsWithin how long the record writes that follow the rows
// may still run, so the answer to Grafana, which waits for both, stays inside
// the server's 30s WriteTimeout however long a row retries or the store takes
// to write. A row takes milliseconds, but one send can retry for 30s (the
// client pool's 20s retry budget plus a 10s request); one cut off by the
// bound is not sent, nor are the rows after it, and their instances stay
// counted as they were. Vars so tests can shorten them.
var (
	pairingWithin = 20 * time.Second
	recordsWithin = 27 * time.Second
)

// lateRecordsWithin is how long the record writes after the rows still get
// when the pushes of their webhook alone ran past recordsWithin or close to
// it. A write takes milliseconds.
const lateRecordsWithin = time.Second

// detachedWriteTimeout bounds a state write made after the caller may have
// gone.
const detachedWriteTimeout = 5 * time.Second

// instanceKeyLabels are the labels the apps tell the instances of an alert
// apart by, the first one set winning.
var instanceKeyLabels = []string{"instance", "pod", "job", "job_name", "container", "service", "namespace"}

// keyOf returns the metadata entry the apps tell a's instance by, as a push
// about a stores it: the first instanceKeyLabels set, else the fingerprint.
// Both are "" when a has neither.
func keyOf(a alert) (label, value string) {
	for _, k := range instanceKeyLabels {
		if v := text.TruncateHard(a.Labels[k], maxMetaValueLen); v != "" {
			return k, v
		}
	}
	if v := text.TruncateHard(a.Fingerprint, maxMetaValueLen); v != "" {
		return "fingerprint", v
	}
	return "", ""
}

// instanceKey is one instance of an alert name in a webhook. alert is the one
// a push about the instance is built from: a firing one when any alert with
// that key fires, which firing reports.
type instanceKey struct {
	label, value string
	alert        alert
	firing       bool
}

// instanceKeys are the instances of a webhook's alerts, ordered by value.
type instanceKeys []instanceKey

func instanceKeysOf(g *alertGroup) instanceKeys {
	seen := make(map[string]bool, len(g.firing)+len(g.resolved))
	var out instanceKeys
	// Firing alerts first, so an instance with any alert firing is taken
	// from a firing one.
	for _, a := range slices.Concat(g.firing, g.resolved) {
		label, value := keyOf(a)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, instanceKey{label: label, value: value, alert: a, firing: a.Status == "firing"})
	}
	slices.SortFunc(out, func(x, y instanceKey) int { return strings.Compare(x.value, y.value) })
	return out
}

// pick returns the instance a push about the group names: a firing one when
// anything fires, else a resolved one. Of firing ones it takes one the apps
// count as firing, so the push replaces it. Of resolved ones it takes one
// where nothing fires in another group, so the push buries nothing still
// firing, and of those one the apps count as firing. nil when no alert has a
// key.
func (ks instanceKeys) pick(rs *nameRecords, firing bool) *instanceKey {
	var best *instanceKey
	rank := -1
	for i := range ks {
		k := &ks[i]
		if k.firing != firing {
			continue
		}
		r := 0
		if rs.open(k.value) {
			r++
		}
		if !firing && !rs.fires(k.value) {
			r += 2
		}
		if r > rank {
			best, rank = k, r
		}
	}
	return best
}

// groupRecord is what one notification group of an alert name leaves for the
// others, in a row of its own, so groups posting at the same moment never
// write over each other. Instance keys and fingerprints are hashed.
type groupRecord struct {
	// At is when the webhook that wrote it was handled, a stamp.
	At int64 `json:"at"`
	// Keys holds, by instance key, what the group has there.
	Keys map[string]keyRecord `json:"keys,omitempty"`
	// Gone holds alerts the group reported resolved, with when, while the
	// record of another group, written before, still lists them firing: one
	// whose group a policy change ended, say.
	Gone map[string]int64 `json:"gone,omitempty"`
	// Pending marks the record a webhook writes before its push goes out,
	// which it writes again once its pairing rows are sent or its push
	// failed.
	Pending bool `json:"pending,omitempty"`
}

// keyRecord is what a group has under one instance key.
type keyRecord struct {
	// Firing are the alerts the group listed firing there.
	Firing []string `json:"firing,omitempty"`
	// Sent is when the group last filed a notification there, a stamp, 0
	// for none, and Open reports that it reads as firing.
	Sent int64 `json:"sent,omitempty"`
	Open bool  `json:"open,omitempty"`
}

// records are the group records of an alert name, by sub key.
type records map[string]*groupRecord

// recordSub is the sub key of a notification group's record.
func recordSub(groupKey string) string { return recordSubPrefix + text.HashHex(groupKey, 8) }

// hashID is how a record keeps an instance key or a fingerprint.
func hashID(s string) string { return text.HashHex(s, 8) }

var lastStamp atomic.Int64

// stamp is the time in unix nanoseconds, after every stamp before it in this
// process, so two notifications sent one after the other never tie. Records
// from another replica compare by its clock.
func stamp() int64 {
	for {
		last := lastStamp.Load()
		t := max(time.Now().UnixNano(), last+1)
		if lastStamp.CompareAndSwap(last, t) {
			return t
		}
	}
}

// recordSubs lists the sub keys of the group records among an alert name's
// rows.
func recordSubs(rows map[string]json.RawMessage) []string {
	var subs []string
	for sub := range rows {
		if strings.HasPrefix(sub, recordSubPrefix) {
			subs = append(subs, sub)
		}
	}
	return subs
}

// trimRecords drops from an alert name's rows the group records past
// maxNameRecords, which a name holds only when groups posted their first
// webhooks at the same moment. It keeps the one at own and, of the others,
// the first by sub key, so every webhook of the name keeps the same ones, and
// reports whether it dropped any.
func trimRecords(rows map[string]json.RawMessage, own string) bool {
	others := slices.DeleteFunc(recordSubs(rows), func(sub string) bool { return sub == own })
	if len(others) < maxNameRecords {
		return false
	}
	slices.Sort(others)
	for _, sub := range others[maxNameRecords-1:] {
		delete(rows, sub)
	}
	return true
}

// decodeRecords reads the group records among an alert name's rows. One in
// an unexpected shape reads as empty.
func decodeRecords(rows map[string]json.RawMessage, stateKey string, log *slog.Logger) records {
	rs := records{}
	for sub, raw := range rows {
		if !strings.HasPrefix(sub, recordSubPrefix) {
			continue
		}
		r := &groupRecord{}
		if err := json.Unmarshal(raw, r); err != nil {
			log.Warn("failed to decode alert record", "key", stateKey, "error", err)
			r = &groupRecord{}
		}
		rs[sub] = r
	}
	return rs
}

// fires reports whether an alert fires under the instance key id as far as
// the records tell: one lists it firing, and no record written after that one
// reports it resolved.
func (rs records) fires(id string) bool {
	for _, r := range rs {
		for _, fp := range r.Keys[id].Firing {
			if !rs.goneAfter(fp, r.At) {
				return true
			}
		}
	}
	return false
}

// goneAfter reports whether a record reports the alert fp resolved after at.
func (rs records) goneAfter(fp string, at int64) bool {
	for _, r := range rs {
		if t, ok := r.Gone[fp]; ok && t > at {
			return true
		}
	}
	return false
}

// listedBefore reports whether the record of a group other than the one at
// sub, written before at, lists the alert fp firing.
func (rs records) listedBefore(sub, fp string, at int64) bool {
	for s, r := range rs {
		if s == sub || r.At >= at {
			continue
		}
		for _, k := range r.Keys {
			if slices.Contains(k.Firing, fp) {
				return true
			}
		}
	}
	return false
}

// newest returns when the newest notification filed under the instance key id
// was sent, 0 for none, and whether it reads as firing in the apps. A tie
// counts as firing.
func (rs records) newest(id string) (sent int64, open bool) {
	for _, r := range rs {
		k := r.Keys[id]
		switch {
		case k.Sent > sent:
			sent, open = k.Sent, k.Open
		case k.Sent == sent && k.Sent > 0 && k.Open:
			open = true
		}
	}
	return sent, open
}

// open reports whether the newest notification filed under the instance key
// id reads as firing in the apps.
func (rs records) open(id string) bool {
	_, open := rs.newest(id)
	return open
}

// nameRecords are the group records of an alert name as a webhook of the
// group at sub reads them and builds its own.
type nameRecords struct {
	stateKey, sub string
	// all holds the record of every group, the own one as the webhook builds
	// it.
	all records
	// stored reports that the store holds a row at sub.
	stored bool
	// trimmed reports that a read of the records left some out, as the name
	// held more than maxNameRecords.
	trimmed bool
}

// inFlight reports whether the group's record as read is one a webhook wrote
// before its push went out, which that webhook may still be pairing.
func (rs *nameRecords) inFlight() bool {
	r := rs.all[rs.sub]
	return r != nil && r.Pending && time.Now().UnixNano()-r.At < int64(pendingFor)
}

// open and fires answer records.open and records.fires for an instance key.
// A nil rs, as with retract=1, knows of nothing.
func (rs *nameRecords) open(value string) bool { return rs != nil && rs.all.open(hashID(value)) }

func (rs *nameRecords) fires(value string) bool { return rs != nil && rs.all.fires(hashID(value)) }

// next makes the group's record what g leaves: the alerts g lists firing, by
// instance; the notifications the group filed before, pinned as one the apps
// count as firing unless the group filed one there since; where g lists an
// alert firing, the newest notification any group filed there when it reads
// as firing, so the webhooks of a group that fires there keep it known after
// the group that filed it went quiet and its record expired; and the alerts g
// reports resolved that the record of another group, written before, still
// lists firing. Grafana lists every firing alert of a group in each webhook,
// so an alert the group listed before and g does not list has left it. Past
// the caps the record keeps the instances the apps count as firing first,
// then those where g lists alerts firing, each in the order of keys.
func (rs *nameRecords) next(g *alertGroup, keys instanceKeys, pinned *instanceKey, log *slog.Logger) {
	prev := rs.all[rs.sub]
	r := &groupRecord{At: stamp(), Keys: map[string]keyRecord{}, Gone: map[string]int64{}}
	// all is the record without its caps, ids its instances in order.
	all := map[string]keyRecord{}
	var ids []string
	put := func(id string, k keyRecord) {
		if _, ok := all[id]; !ok {
			ids = append(ids, id)
		}
		all[id] = k
	}
	byKey := make(map[string][]string, len(keys))
	for _, a := range g.firing {
		if _, v := keyOf(a); v != "" {
			byKey[v] = append(byKey[v], hashID(a.Fingerprint))
		}
	}
	for _, k := range keys {
		if fps := byKey[k.value]; len(fps) > 0 {
			put(hashID(k.value), keyRecord{Firing: fps})
		}
	}
	if prev != nil {
		for _, id := range slices.Sorted(maps.Keys(prev.Keys)) {
			if p := prev.Keys[id]; p.Sent > 0 {
				k := all[id]
				k.Sent, k.Open = p.Sent, p.Open
				put(id, k)
			}
		}
		maps.Copy(r.Gone, prev.Gone)
	}
	for id, k := range all {
		if sent, open := rs.all.newest(id); len(k.Firing) > 0 && open && sent > k.Sent {
			k.Sent, k.Open = sent, true
			all[id] = k
		}
	}
	if pinned != nil {
		if id := hashID(pinned.value); all[id].Sent == 0 {
			k := all[id]
			k.Sent, k.Open = 1, true
			put(id, k)
		}
	}
	rank := func(id string) int {
		switch k := all[id]; {
		case k.Sent > 0 && k.Open:
			return 0
		case len(k.Firing) > 0:
			return 1
		}
		return 2
	}
	slices.SortStableFunc(ids, func(a, b string) int { return cmp.Compare(rank(a), rank(b)) })
	capped := false
	alerts := 0
	for _, id := range ids {
		if len(r.Keys) == maxRecordKeys {
			capped = true
			break
		}
		k := all[id]
		if room := maxRecordAlerts - alerts; len(k.Firing) > room {
			k.Firing, capped = k.Firing[:room], true
		}
		if len(k.Firing) == 0 && k.Sent == 0 {
			continue
		}
		r.Keys[id] = k
		alerts += len(k.Firing)
	}
	for _, a := range g.resolved {
		if fp := hashID(a.Fingerprint); rs.all.listedBefore(rs.sub, fp, r.At) {
			r.Gone[fp] = r.At
		}
	}
	for _, k := range r.Keys {
		for _, fp := range k.Firing {
			delete(r.Gone, fp)
		}
	}
	if over := len(r.Gone) - maxRecordAlerts; over > 0 {
		// The oldest go first.
		fps := slices.SortedFunc(maps.Keys(r.Gone), func(a, b string) int { return cmp.Compare(r.Gone[a], r.Gone[b]) })
		for _, fp := range fps[:over] {
			delete(r.Gone, fp)
		}
		capped = true
	}
	rs.all[rs.sub] = r
	if capped {
		log.Warn("alert record capped, instances left out", "alertname", g.alertname,
			"instances", maxRecordKeys, "alerts", maxRecordAlerts)
	}
}

// mark records in the group's record that it filed a notification under k at
// t, firing or not. It reports false when k is left out, as the record holds
// maxRecordKeys others.
func (rs *nameRecords) mark(k *instanceKey, t int64, firing bool) bool {
	r := rs.all[rs.sub]
	id := hashID(k.value)
	m, ok := r.Keys[id]
	if !ok && len(r.Keys) >= maxRecordKeys {
		return false
	}
	if r.Keys == nil {
		r.Keys = map[string]keyRecord{}
	}
	m.Sent, m.Open = t, firing
	r.Keys[id] = m
	return true
}

// prune drops from the group's record what tells the others nothing: a
// notification another group filed after it under the same instance, a
// resolved one that no older firing one of another group sits under, and an
// alert reported resolved that no record written before lists any more.
func (rs *nameRecords) prune() {
	r := rs.all[rs.sub]
	for id, k := range r.Keys {
		if k.Sent > 0 {
			newer, olderOpen := false, false
			for sub, o := range rs.all {
				if sub == rs.sub {
					continue
				}
				switch m := o.Keys[id]; {
				case m.Sent > k.Sent:
					newer = true
				case m.Sent > 0 && m.Open:
					olderOpen = true
				}
			}
			if newer || (!k.Open && !olderOpen) {
				k.Sent, k.Open = 0, false
			}
		}
		if k.Sent == 0 && len(k.Firing) == 0 {
			delete(r.Keys, id)
		} else {
			r.Keys[id] = k
		}
	}
	for fp, t := range r.Gone {
		if !rs.all.listedBefore(rs.sub, fp, t) {
			delete(r.Gone, fp)
		}
	}
}

// reread reads the records of the other groups again and keeps the own one
// as built. When they cannot be read they stay as they were.
func (h *Handler) reread(ctx context.Context, userKey string, rs *nameRecords, log *slog.Logger) {
	rows, err := h.store.GetGroup(ctx, "grafana", userKey, rs.stateKey)
	if err != nil {
		log.Warn("failed to read alert state", "key", rs.stateKey, "error", err)
		return
	}
	delete(rows, rs.sub)
	if trimRecords(rows, rs.sub) {
		rs.trimmed = true
	}
	all := decodeRecords(rows, rs.stateKey, log)
	all[rs.sub] = rs.all[rs.sub]
	rs.all = all
}

// saveRecord stores the group's record for StaleTimeout once pruned, or
// deletes its row when nothing is left in it. pending marks the write a
// webhook makes before its push goes out.
func (h *Handler) saveRecord(ctx context.Context, userKey string, rs *nameRecords, pending bool, log *slog.Logger) {
	rs.prune()
	r := rs.all[rs.sub]
	r.Pending = pending
	if len(r.Keys) == 0 && len(r.Gone) == 0 {
		if !rs.stored {
			return
		}
		if err := h.store.Delete(ctx, "grafana", userKey, rs.stateKey, rs.sub); err != nil {
			log.Warn("failed to delete alert record", "key", rs.stateKey, "error", err)
			return
		}
		rs.stored = false
		return
	}
	data, err := json.Marshal(r)
	if err != nil {
		log.Warn("failed to marshal alert record", "key", rs.stateKey, "error", err)
		return
	}
	rs.stored = true
	if err := h.store.Set(ctx, "grafana", userKey, rs.stateKey, rs.sub, data, h.config.StaleTimeout); err != nil {
		log.Warn("failed to store alert record", "key", rs.stateKey, "error", err)
	}
}

// carriedOver reads the alert name's last push when a relay from before the
// group records sent it (prev has no Keyed), as far as g lists the alerts
// that push was about. A push about one alert named its instance, which is
// returned as pinned: the apps count it as firing. A push about a group named
// the first of job, job_name and namespace its alerts had in common, or
// nothing the apps could pair; that key is returned as older, with one of
// those alerts, for a pairing row of its own. Grafana lists a resolved alert
// in one webhook only, so those the push reported resolved are mostly gone
// from g, and the alerts g still lists stand in for them.
func carriedOver(prev *alertGroupState, g *alertGroup) (pinned, older *instanceKey) {
	if prev == nil || prev.Keyed || len(prev.Firing) == 0 {
		return nil, nil
	}
	all := slices.Concat(g.firing, g.resolved)
	var pushed []alert
	for _, fp := range slices.Concat(prev.Firing, prev.Resolved) {
		if i := slices.IndexFunc(all, func(a alert) bool { return a.Fingerprint == fp }); i >= 0 {
			pushed = append(pushed, all[i])
		}
	}
	if len(pushed) == 0 {
		return nil, nil
	}
	if len(prev.Firing)+len(prev.Resolved) == 1 {
		if label, value := keyOf(pushed[0]); value != "" {
			return &instanceKey{label: label, value: value, firing: true}, nil
		}
		return nil, nil
	}
	for _, label := range []string{"job", "job_name", "namespace"} {
		if v := text.TruncateHard(commonLabelValue(pushed, label), maxMetaValueLen); v != "" {
			return nil, &instanceKey{label: label, value: v, alert: pushed[0]}
		}
	}
	return nil, nil
}

// pairingRow is a notification without a push that files k as firing or,
// unless firing, as resolved. older marks the row of the key a push from
// before the group records named.
type pairingRow struct {
	k      *instanceKey
	firing bool
	older  bool
}

// rowsLeft counts pairing rows not sent after one failed, by how the apps
// then count their instances: as firing for a resolved row, as resolved for
// a firing one.
type rowsLeft struct{ firing, resolved int }

func (l *rowsLeft) add(o rowsLeft) {
	l.firing += o.firing
	l.resolved += o.resolved
}

// count adds the first n of rows.
func (l *rowsLeft) count(rows []pairingRow, n int) {
	for _, r := range rows[:min(n, len(rows))] {
		if r.firing {
			l.resolved++
		} else {
			l.firing++
		}
	}
}

// pairingRows lists the pairing rows of g, notifications without a push, in
// the order they go out. The instance the push named resolved gets one that
// reads as firing when an alert of another group still fires there. older,
// the key a push from before the group records named, gets a resolved one
// unless the push names it too. Each other instance of g that the apps count
// as firing, has nothing firing in any group and is not the one the push
// names gets a resolved one.
func pairingRows(rs *nameRecords, g *alertGroup, keys instanceKeys, named, older *instanceKey, pushFiring bool) []pairingRow {
	var rows []pairingRow
	if named != nil && !pushFiring && rs.fires(named.value) {
		rows = append(rows, pairingRow{k: named, firing: true})
	}
	if older != nil && (named == nil || named.value != older.value) {
		rows = append(rows, pairingRow{k: older, older: true})
	} else {
		older = nil
	}
	for i := range keys {
		k := &keys[i]
		if k.firing || k == named || (older != nil && k.value == older.value) || !rs.open(k.value) || rs.fires(k.value) {
			continue
		}
		rows = append(rows, pairingRow{k: k})
	}
	return rows
}

// sendPairingRows sends the pairing rows of g and records each in the group's
// record. The records of the other groups are read first, since a group that
// changes an instance at the same moment writes its record before its push,
// and again after the rows: one that what they then say contradicts is
// followed by its opposite. A row that fails, refused or out of retries or
// time, stops the rest, and left counts those the cap would have let
// through.
func (h *Handler) sendPairingRows(ctx context.Context, cl *pushward.Client, log *slog.Logger, userKey string, rs *nameRecords, g *alertGroup, keys instanceKeys, named, older *instanceKey, pushFiring bool) (left rowsLeft, failed bool) {
	if len(g.resolved) > 0 || older != nil {
		h.reread(ctx, userKey, rs, log)
	}
	ov := overrides.FromContext(ctx)
	budget := maxPairingRows
	// send sends rows in order and returns those it sent.
	send := func(rows []pairingRow) []pairingRow {
		var sent []pairingRow
		for i, r := range rows {
			if budget == 0 {
				// A resolved row left out leaves its instance counted as
				// firing, a firing one as resolved.
				msg := "pairing rows capped, instances left firing in the apps"
				if r.firing {
					msg = "pairing rows capped, instances left resolved in the apps"
				}
				log.Warn(msg, "alertname", g.alertname, "cap", maxPairingRows)
				break
			}
			budget--
			var req pushward.SendNotificationRequest
			switch {
			case r.firing:
				req = firingRow(g, r.k)
			case r.older:
				req = olderRow(g, r.k)
			default:
				req = h.buildSingleNotification(&alertGroup{alertname: g.alertname, resolved: []alert{r.k.alert}})
			}
			req.Push = pushward.BoolPtr(false)
			req.Level = ov.LevelOr(req.Level)
			if err := cl.SendNotification(ctx, req); err != nil {
				log.Warn("failed to send pairing row", "alertname", g.alertname, "error", err)
				failed = true
				left.count(rows[i+1:], budget)
				break
			}
			if !rs.mark(r.k, stamp(), r.firing) {
				log.Warn("open keys capped, instance not recorded", "alertname", g.alertname, "cap", maxRecordKeys)
			}
			sent = append(sent, r)
		}
		return sent
	}
	sent := send(pairingRows(rs, g, keys, named, older, pushFiring))
	if failed || len(sent) == 0 {
		return left, failed
	}
	h.reread(ctx, userKey, rs, log)
	var opposite []pairingRow
	for _, r := range sent {
		if rs.fires(r.k.value) != r.firing {
			opposite = append(opposite, pairingRow{k: r.k, firing: !r.firing})
		}
	}
	send(opposite)
	return left, failed
}

// firingRow is the pairing row that files k as firing again after a
// resolved notification there, while an alert of another notification group
// still fires under it: a notification about the alert name on that
// instance.
func firingRow(g *alertGroup, k *instanceKey) pushward.SendNotificationRequest {
	meta := newMetaMap()
	meta.add("alertname", k.alert.Labels["alertname"])
	meta.add(k.label, k.value)
	subtitle := "Grafana"
	if k.label == "instance" {
		subtitle = "Grafana" + text.SepDot + k.value
	}
	return pushward.SendNotificationRequest{
		Title:      g.alertname,
		Subtitle:   text.Truncate(subtitle, 80),
		Body:       text.Truncate(g.alertname+text.SepDot+k.value, 120),
		ThreadID:   "grafana",
		CollapseID: text.SlugHash("grafana", g.alertname, 6),
		Source:     "grafana",
		Level:      pushward.LevelActive,
		Metadata:   meta.result(),
	}
}

// olderRow is the pairing row for k, the key a push about a group named
// before the group records: a resolved notification filed under that key
// alone.
func olderRow(g *alertGroup, k *instanceKey) pushward.SendNotificationRequest {
	meta := newMetaMap()
	meta.add("alertname", k.alert.Labels["alertname"])
	meta.add(k.label, k.value)
	return pushward.SendNotificationRequest{
		Title:      g.alertname,
		Subtitle:   "Grafana",
		Body:       "Resolved" + text.SepDot + g.alertname,
		ThreadID:   "grafana",
		CollapseID: text.SlugHash("grafana", g.alertname, 6),
		Source:     "grafana",
		Level:      pushward.LevelPassive,
		Metadata:   meta.result(),
	}
}

// buildSingleNotification constructs a notification for a group with exactly one alert.
func (h *Handler) buildSingleNotification(g *alertGroup) pushward.SendNotificationRequest {
	var a alert
	if len(g.firing) > 0 {
		a = g.firing[0]
	} else {
		a = g.resolved[0]
	}

	summary := a.Annotations["summary"]

	subtitle := "Grafana"
	if instance := a.Labels["instance"]; instance != "" {
		subtitle = "Grafana" + text.SepDot + instance
	}

	req := pushward.SendNotificationRequest{
		Title:      g.alertname,
		Subtitle:   text.Truncate(subtitle, 80),
		ThreadID:   "grafana",
		CollapseID: text.SlugHash("grafana", g.alertname, 6),
		Source:     "grafana",
		Push:       pushward.BoolPtr(true),
	}

	switch a.Status {
	case "firing":
		req.Body = text.Truncate(summary, 120)
		req.Level = pushward.LevelActive
	case "resolved":
		req.Body = "Resolved" + text.SepDot + g.alertname
		if summary != "" {
			req.Body = "Resolved" + text.SepDot + g.alertname + text.SepDot + text.Truncate(summary, 80)
		}
		req.Level = pushward.LevelPassive
	}

	h.setURL(&req, a)
	req.Media = pushward.MediaImage(text.SanitizeURL(a.ImageURL))
	req.Metadata = h.buildAlertMetadata(a)
	return req
}

// buildGroupedNotification constructs a notification for a group with 2+
// alerts. Its metadata names the instance named, when there is one.
func (h *Handler) buildGroupedNotification(g *alertGroup, named *instanceKey) pushward.SendNotificationRequest {
	// Pick the representative alert (first firing, or first resolved if none firing).
	var representative alert
	if len(g.firing) > 0 {
		representative = g.firing[0]
	} else {
		representative = g.resolved[0]
	}

	subtitle := formatGroupSubtitle(len(g.firing), len(g.resolved))

	req := pushward.SendNotificationRequest{
		Title:      g.alertname,
		Subtitle:   text.Truncate(subtitle, 80),
		ThreadID:   "grafana",
		CollapseID: text.SlugHash("grafana", g.alertname, 6),
		Source:     "grafana",
		Push:       pushward.BoolPtr(true),
	}

	if len(g.firing) > 0 {
		req.Level = pushward.LevelActive
		req.Body = formatGroupedBody(g.firing, g.alertname+text.SepDot, "firing", 120)
	} else {
		req.Level = pushward.LevelPassive
		req.Body = formatGroupedBody(g.resolved, "Resolved"+text.SepDot+g.alertname+text.SepDot, "resolved", 100)
	}

	h.setURL(&req, representative)
	req.Media = pushward.MediaImage(text.SanitizeURL(representative.ImageURL))
	req.Metadata = h.buildGroupedMetadata(g, representative, named)
	return req
}

// formatGroupedBody builds a body that lists instance names, fitting within maxLen.
// prefix is prepended (e.g. "Resolved · "). status is used for the fallback count message.
func formatGroupedBody(alerts []alert, prefix, status string, maxLen int) string {
	instances := collectInstanceSlice(alerts)

	if len(instances) > 0 {
		budget := maxLen - utf8.RuneCountInString(prefix)
		var included []string
		used := 0
		for i, inst := range instances {
			if budget <= 0 {
				break
			}
			sep := 0
			if len(included) > 0 {
				sep = 2 // ", "
			}
			instLen := utf8.RuneCountInString(inst)
			remaining := len(instances) - i - 1

			if remaining > 0 {
				// Reserve space for ", +N more" suffix.
				moreLen := 8 + len(strconv.Itoa(remaining)) // len(", +") + digits + len(" more")
				if used+sep+instLen+moreLen > budget {
					break
				}
			} else {
				if used+sep+instLen > budget {
					break
				}
			}
			included = append(included, inst)
			used += sep + instLen
		}

		if len(included) > 0 {
			result := prefix + strings.Join(included, ", ")
			if len(included) < len(instances) {
				result += fmt.Sprintf(", +%d more", len(instances)-len(included))
			}
			return result
		}
	}

	// Fallback: use summary if all alerts share the same one, else count.
	summary := firstNonEmptySummary(alerts)
	if summary != "" && allSummariesEqual(alerts) {
		return text.Truncate(prefix+summary, maxLen)
	}
	return fmt.Sprintf("%s%d alerts %s", prefix, len(alerts), status)
}

// collectInstanceSlice returns instance labels from alerts (non-empty, preserving order).
func collectInstanceSlice(alerts []alert) []string {
	var out []string
	for _, a := range alerts {
		if inst := a.Labels["instance"]; inst != "" {
			out = append(out, inst)
		}
	}
	return out
}

// firstNonEmptySummary returns the first non-empty summary annotation from the given alerts.
func firstNonEmptySummary(alerts []alert) string {
	for _, a := range alerts {
		if s := a.Annotations["summary"]; s != "" {
			return s
		}
	}
	return ""
}

// allSummariesEqual returns true if all non-empty summaries in alerts are identical.
func allSummariesEqual(alerts []alert) bool {
	var first string
	found := false
	for _, a := range alerts {
		s := a.Annotations["summary"]
		if s == "" {
			continue
		}
		if !found {
			first = s
			found = true
		} else if s != first {
			return false
		}
	}
	return true
}

// setURL picks the first http(s) dashboard/panel/generator URL.
func (h *Handler) setURL(req *pushward.SendNotificationRequest, a alert) {
	for _, candidate := range []string{a.DashboardURL, a.PanelURL, a.GeneratorURL} {
		if u := text.SanitizeURL(candidate); u != "" {
			req.URL = u
			return
		}
	}
}

// buildAlertMetadata builds metadata for a single-alert notification.
func (h *Handler) buildAlertMetadata(a alert) map[string]string {
	meta := newMetaMap()
	for _, key := range []string{"alertname", "severity", "instance", "job", "job_name", "namespace", "cluster", "pod", "container", "service"} {
		meta.add(key, a.Labels[key])
	}
	meta.add("fingerprint", a.Fingerprint)
	for _, k := range slices.Sorted(maps.Keys(a.Annotations)) {
		meta.add("annotation_"+k, a.Annotations[k])
	}
	meta.add("starts_at", normalizeTimestamp(a.StartsAt))
	meta.add("silence_url", text.SanitizeURL(a.SilenceURL))
	meta.add("generator_url", text.SanitizeURL(a.GeneratorURL))
	meta.add("values", formatValues(a))
	return meta.result()
}

// buildGroupedMetadata builds metadata for a grouped notification.
// Each alert gets a dedicated metadata entry with all its details packed into
// one value, matching the level of detail that Pushover/other tools provide.
func (h *Handler) buildGroupedMetadata(g *alertGroup, representative alert, named *instanceKey) map[string]string {
	meta := newMetaMap()
	allAlerts := slices.Concat(g.firing, g.resolved)

	// Fixed entries first so they are never evicted by the slot cap.
	meta.add("firing_count", strconv.Itoa(len(g.firing)))
	meta.add("resolved_count", strconv.Itoa(len(g.resolved)))
	meta.add("alertname", representative.Labels["alertname"])
	// The instance the apps file this push under. A label common to the
	// group is set on that alert too, so it is the named label or comes after
	// it in instanceKeyLabels and does not change which instance that is.
	// The row is that alert's in the apps, so its start time and its silence
	// and rule links are too. The banner stays the representative's.
	linked := representative
	if named != nil {
		meta.add(named.label, named.value)
		linked = named.alert
	}
	meta.add("starts_at", normalizeTimestamp(linked.StartsAt))
	meta.add("silence_url", text.SanitizeURL(linked.SilenceURL))
	meta.add("generator_url", text.SanitizeURL(linked.GeneratorURL))

	for _, key := range []string{"severity", "job", "job_name", "namespace", "cluster", "grafana_folder"} {
		if v := commonLabelValue(allAlerts, key); v != "" && !meta.has(key) {
			meta.add(key, v)
		}
	}

	// Per-instance detail: fill remaining slots with packed alert data.
	// Disambiguate when the same instance appears in both firing and resolved
	// (or twice with the same status) so one entry doesn't overwrite the other.
	for _, a := range allAlerts {
		// formatAlertDetail builds a whole string per alert; stop once nothing
		// more can be stored rather than formatting a 500-alert group to throw
		// ~485 of them away.
		if meta.full() {
			break
		}
		inst := a.Labels["instance"]
		if inst == "" {
			inst = a.Fingerprint
		}
		key := inst
		if meta.has(key) {
			key = inst + " (" + a.Status + ")"
			if meta.has(key) {
				key = inst + " " + a.Fingerprint
			}
		}
		meta.add(key, formatAlertDetail(a))
	}

	return meta.result()
}

// formatAlertDetail packs all useful fields from a single alert into a
// human-readable string for display in the metadata section.
func formatAlertDetail(a alert) string {
	var b strings.Builder

	switch a.Status {
	case "firing":
		b.WriteString("Firing")
	case "resolved":
		b.WriteString("Resolved")
	default:
		b.WriteString(a.Status)
	}

	if s := a.Annotations["summary"]; s != "" {
		b.WriteString(text.SepDot)
		b.WriteString(s)
	}

	if v := formatValues(a); v != "" {
		b.WriteString("\nValues: ")
		b.WriteString(v)
	}

	// Annotations in sorted order for stable output (skip summary, already shown).
	for _, k := range slices.Sorted(maps.Keys(a.Annotations)) {
		if k == "summary" {
			continue
		}
		if v := a.Annotations[k]; v != "" {
			b.WriteString("\n")
			b.WriteString(k)
			b.WriteString(": ")
			b.WriteString(v)
		}
	}

	if s := text.SanitizeURL(a.SilenceURL); s != "" {
		b.WriteString("\nSilence: ")
		b.WriteString(s)
	}

	return b.String()
}

// formatValues returns a compact representation of an alert's metric values.
// Prefers the typed Values map over the deprecated ValueString field.
func formatValues(a alert) string {
	if len(a.Values) > 0 {
		var parts []string
		for _, k := range slices.Sorted(maps.Keys(a.Values)) {
			parts = append(parts, k+" = "+formatAny(a.Values[k]))
		}
		return strings.Join(parts, ", ")
	}
	return a.ValueString
}

// formatAny renders a value for display, using decimal notation for floats
// to avoid scientific notation (e.g. 1234567 instead of 1.234567e+06).
func formatAny(v any) string {
	if f, ok := v.(float64); ok {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return fmt.Sprintf("%v", v)
}

// normalizeTimestamp parses an RFC3339 timestamp and returns it normalised to
// UTC. Returns the original string if it cannot be parsed, so callers always
// get something displayable. Uses RFC3339Nano because Grafana emits
// fractional-second timestamps that time.RFC3339 rejects.
func normalizeTimestamp(s string) string {
	if s == "" {
		return ""
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		slog.Warn("unparseable startsAt timestamp", "value", s)
		return s
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// commonLabelValue returns the label value if it is identical across all alerts, else "".
func commonLabelValue(alerts []alert, key string) string {
	if len(alerts) == 0 {
		return ""
	}
	first := alerts[0].Labels[key]
	if first == "" {
		return ""
	}
	for _, a := range alerts[1:] {
		if a.Labels[key] != first {
			return ""
		}
	}
	return first
}
