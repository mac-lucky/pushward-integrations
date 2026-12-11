package grafana

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	neturl "net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mac-lucky/pushward-integrations/relay/internal/ack/acktest"
	"github.com/mac-lucky/pushward-integrations/relay/internal/state"
	"github.com/mac-lucky/pushward-integrations/shared/pushward"
	"github.com/mac-lucky/pushward-integrations/shared/testutil"
	"github.com/mac-lucky/pushward-integrations/shared/text"
)

// appsFiring replays what the released PushWard apps (iOS 1.36.0, Android
// 1.10.0) show for a source, given every notification it got, oldest first. A
// retract leaves a notification in their history, so it changes nothing here.
// The source is listed as alerts when its newest notification names an alert;
// then the newest notification per alert name and instance counts as firing
// unless its body starts with "Resolved" and the dot separator. The instance
// is the first of instance, pod, job, job_name, container, service and
// namespace that is set, else the fingerprint, else the notification itself.
// Notifications without an alert name count too, under the name "". firing
// counts the instances that fire per alert name.
func appsFiring(ns []pushward.SendNotificationRequest) (alerts bool, firing map[string]int) {
	if len(ns) == 0 {
		return false, nil
	}
	if _, alerts = appsAlertName(ns[len(ns)-1]); !alerts {
		return false, nil
	}
	newest := map[appsKey]pushward.SendNotificationRequest{}
	for i, n := range ns {
		newest[appsKeyOf(i, n)] = n
	}
	firing = map[string]int{}
	for k, n := range newest {
		if appsCountFiring(n) {
			firing[k.alert]++
		}
	}
	return true, firing
}

// appsKey is what the apps keep the newest notification of.
type appsKey struct{ alert, instance string }

func appsAlertName(n pushward.SendNotificationRequest) (string, bool) {
	for _, k := range []string{"alert_name", "alertname"} {
		if v, ok := n.Metadata[k]; ok {
			return v, true
		}
	}
	return "", false
}

// appsKeyOf is the key of n, the i-th notification of the source.
func appsKeyOf(i int, n pushward.SendNotificationRequest) appsKey {
	name, _ := appsAlertName(n)
	k := appsKey{alert: name, instance: fmt.Sprintf("unknown-%d", i)}
	if fp, ok := n.Metadata["fingerprint"]; ok {
		k.instance = fp
	}
	for _, l := range []string{"instance", "pod", "job", "job_name", "container", "service", "namespace"} {
		if v := n.Metadata[l]; v != "" {
			k.instance = v
			break
		}
	}
	return k
}

func appsCountFiring(n pushward.SendNotificationRequest) bool {
	return !strings.HasPrefix(n.Body, "Resolved · ")
}

// answersFiring reports whether ns[j] is resolved and the newest notification
// before it under its key counts as firing.
func answersFiring(ns []pushward.SendNotificationRequest, j int) bool {
	if appsCountFiring(ns[j]) {
		return false
	}
	k := appsKeyOf(j, ns[j])
	for i := j - 1; i >= 0; i-- {
		if appsKeyOf(i, ns[i]) == k {
			return appsCountFiring(ns[i])
		}
	}
	return false
}

func TestAppsFiringReplaysTheAppsRule(t *testing.T) {
	n := func(body string, meta map[string]string) pushward.SendNotificationRequest {
		return pushward.SendNotificationRequest{Body: body, Metadata: meta}
	}
	tests := []struct {
		name   string
		ns     []pushward.SendNotificationRequest
		alerts bool
		want   map[string]int
	}{
		{"no alert name on the newest", []pushward.SendNotificationRequest{
			n("x", map[string]string{"alertname": "A", "instance": "a"}), n("y", nil),
		}, false, nil},
		{"newest per name and instance", []pushward.SendNotificationRequest{
			n("x", map[string]string{"alertname": "A", "instance": "a"}),
			n("Resolved · x", map[string]string{"alertname": "A", "instance": "a"}),
			n("x", map[string]string{"alertname": "A", "instance": "b"}),
			n("x", map[string]string{"alertname": "B", "instance": "b"}),
		}, true, map[string]int{"A": 1, "B": 1}},
		{"instance before job, fingerprint last", []pushward.SendNotificationRequest{
			n("x", map[string]string{"alertname": "A", "job": "j", "instance": "a"}),
			n("Resolved · x", map[string]string{"alertname": "A", "job": "j"}),
			n("x", map[string]string{"alertname": "A", "fingerprint": "f"}),
			n("Resolved · x", map[string]string{"alertname": "A", "fingerprint": "f"}),
		}, true, map[string]int{"A": 1}},
		{"without any key each counts alone", []pushward.SendNotificationRequest{
			n("x", map[string]string{"alertname": "A"}),
			n("Resolved · x", map[string]string{"alertname": "A"}),
		}, true, map[string]int{"A": 1}},
		{"resolved needs the separator", []pushward.SendNotificationRequest{
			n("Resolved", map[string]string{"alertname": "A", "instance": "a"}),
		}, true, map[string]int{"A": 1}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			alerts, firing := appsFiring(tc.ns)
			if alerts != tc.alerts || !maps.Equal(firing, tc.want) {
				t.Errorf("alerts %v firing %v, want %v %v", alerts, firing, tc.alerts, tc.want)
			}
		})
	}
}

// fa is one alert of a test webhook: its name, instance and status. Its
// fingerprint is name-instance.
type fa struct{ name, instance, status string }

// labelSets are the labels the test alerts carry besides alertname, given
// the instance: what the apps can tell the instances of an alert apart by.
// Before this relay named an instance in a group's push, the push about a
// group was filed under the job its alerts shared, and with none under a key
// of its own.
var labelSets = []struct {
	name   string
	labels func(instance string) string
}{
	{"instance and job", func(i string) string { return `, "instance": "` + i + `", "job": "node"` }},
	{"instance", func(i string) string { return `, "instance": "` + i + `"` }},
	{"fingerprint", func(string) string { return "" }},
	{"one job", func(string) string { return `, "job": "node"` }},
}

// firingWebhook is a webhook of alerts with an instance and the job node.
func firingWebhook(alerts ...fa) string { return firingWebhookWith(labelSets[0].labels, alerts...) }

func firingWebhookWith(labels func(string) string, alerts ...fa) string {
	parts := make([]string, len(alerts))
	for i, a := range alerts {
		parts[i] = `{"status": "` + a.status + `", "labels": {"alertname": "` + a.name + `"` + labels(a.instance) +
			`}, "annotations": {"summary": "` + a.name + ` on ` + a.instance + `"}, "fingerprint": "` + a.name + "-" + a.instance + `"}`
	}
	return `{"groupKey": "{}:{}", "alerts": [` + strings.Join(parts, ",") + `]}`
}

func fire(name, instance string) fa    { return fa{name, instance, "firing"} }
func resolve(name, instance string) fa { return fa{name, instance, "resolved"} }

type firingStep struct {
	alerts []fa
	// want is what the apps count firing per alert name afterwards, with the
	// relay's pushes carrying the alert name.
	want map[string]int
}

// firingSequences are webhooks as a Grafana notification group sends them:
// every alert of the group that fires, and those that resolved since the
// last one.
var firingSequences = []struct {
	name  string
	steps []firingStep
}{
	{"one alert fires and resolves", []firingStep{
		{[]fa{fire("X", "a")}, map[string]int{"X": 1}},
		{[]fa{resolve("X", "a")}, map[string]int{}},
	}},
	{"a group fires and resolves in one webhook each", []firingStep{
		{[]fa{fire("X", "a"), fire("X", "b")}, map[string]int{"X": 1}},
		{[]fa{resolve("X", "a"), resolve("X", "b")}, map[string]int{}},
	}},
	{"resolves arrive one by one", []firingStep{
		{[]fa{fire("X", "a"), fire("X", "b"), fire("X", "c")}, map[string]int{"X": 1}},
		{[]fa{resolve("X", "a"), fire("X", "b"), fire("X", "c")}, map[string]int{"X": 1}},
		{[]fa{resolve("X", "b"), fire("X", "c")}, map[string]int{"X": 1}},
		{[]fa{resolve("X", "c")}, map[string]int{}},
	}},
	{"resolved alerts listed again", []firingStep{
		{[]fa{fire("X", "a"), fire("X", "b"), fire("X", "c")}, map[string]int{"X": 1}},
		{[]fa{resolve("X", "a"), fire("X", "b"), fire("X", "c")}, map[string]int{"X": 1}},
		{[]fa{resolve("X", "a"), resolve("X", "b"), fire("X", "c")}, map[string]int{"X": 1}},
		{[]fa{resolve("X", "a"), resolve("X", "b"), resolve("X", "c")}, map[string]int{}},
	}},
	{"fired alone, resolves inside the group", []firingStep{
		{[]fa{fire("X", "a")}, map[string]int{"X": 1}},
		{[]fa{fire("X", "a"), fire("X", "b")}, map[string]int{"X": 1}},
		{[]fa{resolve("X", "a"), resolve("X", "b")}, map[string]int{}},
	}},
	{"fired alone, resolves inside the group while another fires", []firingStep{
		{[]fa{fire("X", "a")}, map[string]int{"X": 1}},
		{[]fa{fire("X", "a"), fire("X", "b")}, map[string]int{"X": 1}},
		{[]fa{resolve("X", "a"), fire("X", "b")}, map[string]int{"X": 1}},
		{[]fa{resolve("X", "b")}, map[string]int{}},
	}},
	{"fired inside the group, resolves alone", []firingStep{
		{[]fa{fire("X", "a"), fire("X", "b")}, map[string]int{"X": 1}},
		{[]fa{fire("X", "a"), resolve("X", "b")}, map[string]int{"X": 1}},
		{[]fa{resolve("X", "a")}, map[string]int{}},
	}},
	{"fired inside the group, the other resolves alone", []firingStep{
		{[]fa{fire("X", "a"), fire("X", "b")}, map[string]int{"X": 1}},
		{[]fa{resolve("X", "a"), fire("X", "b")}, map[string]int{"X": 1}},
		{[]fa{resolve("X", "b")}, map[string]int{}},
	}},
	{"the group shrinks", []firingStep{
		{[]fa{fire("X", "a"), fire("X", "b"), fire("X", "c")}, map[string]int{"X": 1}},
		{[]fa{fire("X", "a"), fire("X", "b"), resolve("X", "c")}, map[string]int{"X": 1}},
		{[]fa{fire("X", "a"), resolve("X", "b")}, map[string]int{"X": 1}},
		{[]fa{resolve("X", "a")}, map[string]int{}},
	}},
	{"the group grows", []firingStep{
		{[]fa{fire("X", "a"), fire("X", "b")}, map[string]int{"X": 1}},
		{[]fa{fire("X", "a"), fire("X", "b"), fire("X", "c")}, map[string]int{"X": 1}},
		{[]fa{resolve("X", "a"), resolve("X", "b"), resolve("X", "c")}, map[string]int{}},
	}},
	{"the group grows after its first instance resolved", []firingStep{
		{[]fa{fire("X", "a"), fire("X", "b")}, map[string]int{"X": 1}},
		{[]fa{resolve("X", "a"), fire("X", "b")}, map[string]int{"X": 1}},
		{[]fa{fire("X", "b"), fire("X", "c")}, map[string]int{"X": 1}},
		{[]fa{resolve("X", "b"), resolve("X", "c")}, map[string]int{}},
	}},
	{"one webhook mixes alert names", []firingStep{
		{[]fa{fire("X", "a"), fire("Y", "c"), fire("X", "b")}, map[string]int{"X": 1, "Y": 1}},
		{[]fa{resolve("X", "a"), fire("X", "b"), resolve("Y", "c")}, map[string]int{"X": 1}},
		{[]fa{resolve("X", "b"), fire("Y", "c"), fire("Y", "d")}, map[string]int{"Y": 1}},
		{[]fa{resolve("Y", "c"), resolve("Y", "d")}, map[string]int{}},
	}},
}

// Nothing the relay sends leaves an alert counted as firing once it resolved.
// With the alert name in the pushes the apps count an alert as firing while
// any of its instances fires. With retract=1 the pushes leave the name out,
// since a retracted push stays in the apps' history with its firing body, so
// the apps never count them.
func TestAppsCountGrafanaAlertsFiring(t *testing.T) {
	for _, query := range []string{"", "retract=1"} {
		for _, set := range labelSets {
			for _, seq := range firingSequences {
				t.Run(cmpOr(query, "plain")+"/"+set.name+"/"+seq.name, func(t *testing.T) {
					testFiringSequence(t, query, set.labels, state.NewMemoryStore(), nil, seq.steps)
				})
			}
		}
	}
}

// testFiringSequence posts each step's webhook to a handler on store, whose
// rows the relay wrote before along with the notifications in before, and
// checks what the apps count after each step.
func testFiringSequence(t *testing.T, query string, labels func(string) string, store *state.MemoryStore, before []pushward.SendNotificationRequest, steps []firingStep) {
	t.Helper()
	srv, calls, mu := testutil.MockPushWardServer(t)
	h := handlerWith(t, srv.URL, store)
	seen := 0
	for i, step := range steps {
		if w := postWith(t, h, query, firingWebhookWith(labels, step.alerts...)); w.Code != http.StatusOK {
			t.Fatalf("step %d: %d %s", i+1, w.Code, w.Body.String())
		}
		ns := acktest.Notifications(t, testutil.GetCalls(calls, mu))
		var names []string
		for _, a := range step.alerts {
			if !slices.Contains(names, a.name) {
				names = append(names, a.name)
			}
		}
		banners := 0
		for _, n := range ns[seen:] {
			if n.Push == nil || *n.Push {
				banners++
			}
		}
		// Each step changes every alert name it holds: one push each, the
		// only ones a device shows. With retract=1 the apps count nothing,
		// so nothing is sent to pair.
		if query == "" && banners != len(names) {
			t.Errorf("step %d: %d pushes, want %d", i+1, banners, len(names))
		}
		if query != "" && banners != len(ns)-seen {
			t.Errorf("step %d: %d notifications without a push", i+1, len(ns)-seen-banners)
		}
		// A notification without a push goes only to an instance the apps
		// count as firing, which it resolves.
		history := slices.Concat(before, ns)
		for j := len(before) + seen; j < len(history); j++ {
			if n := history[j]; n.Push != nil && !*n.Push && !answersFiring(history, j) {
				t.Errorf("step %d: %q filed under %v answers nothing firing", i+1, n.Body, appsKeyOf(j, n))
			}
		}
		seen = len(ns)

		alerts, firing := appsFiring(history)
		want := step.want
		if query != "" {
			want = nil
		}
		if alerts != (query == "") || !maps.Equal(firing, want) {
			t.Errorf("step %d: apps show alerts %v, firing %v; want %v, %v", i+1, alerts, firing, query == "", want)
		}
	}
	// Every sequence ends with everything resolved, which leaves nothing to
	// pair later.
	for _, r := range store.Rows() {
		if strings.HasPrefix(r.SubKey, recordSubPrefix) {
			t.Errorf("group record %s left: %s", r.Key, r.Value)
		}
	}
}

func cmpOr(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

// An alert can still be firing from pushes the relay sent before it named an
// instance in a group's push. What it recorded of its last push then tells
// which key that push left firing in the apps: the instance of a push about
// one alert, or the job a group's alerts shared.
var (
	singleBefore = pushward.SendNotificationRequest{Title: "X", Body: "X on b", Metadata: map[string]string{
		"alertname": "X", "instance": "b", "job": "node", "fingerprint": "X-b", "annotation_summary": "X on b",
	}}
	groupBefore = pushward.SendNotificationRequest{Title: "X", Body: "X · a, b", Metadata: map[string]string{
		"firing_count": "2", "resolved_count": "0", "alertname": "X", "job": "node",
		"a": "Firing · X on a", "b": "Firing · X on b",
	}}
	// groupResolvedBefore reported a resolved, which Grafana lists in that
	// one webhook only.
	groupResolvedBefore = pushward.SendNotificationRequest{Title: "X", Body: "X · b, c", Metadata: map[string]string{
		"firing_count": "2", "resolved_count": "1", "alertname": "X", "job": "node",
		"b": "Firing · X on b", "c": "Firing · X on c", "a": "Resolved · X on a",
	}}
)

// storeWithLast is a store holding the record the relay before wrote of the
// last push about X.
func storeWithLast(t *testing.T, firing, resolved []string) *state.MemoryStore {
	t.Helper()
	store := state.NewMemoryStore()
	raw, err := json.Marshal(alertGroupState{Firing: firing, Resolved: append([]string{}, resolved...)})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set(context.Background(), "grafana", testKey, text.SlugHash("grafana", "X", 6), "", raw, time.Hour); err != nil {
		t.Fatal(err)
	}
	return store
}

func TestAppsCountAlertsFiringAcrossTheUpdate(t *testing.T) {
	for _, tc := range []struct {
		name             string
		before           pushward.SendNotificationRequest
		firing, resolved []string
		steps            []firingStep
	}{
		{"one alert, then a group", singleBefore, []string{"X-b"}, nil, []firingStep{
			{[]fa{fire("X", "a"), fire("X", "b")}, map[string]int{"X": 1}},
			{[]fa{resolve("X", "a"), resolve("X", "b")}, map[string]int{}},
		}},
		{"a group that shrinks", groupBefore, []string{"X-a", "X-b"}, nil, []firingStep{
			{[]fa{resolve("X", "a"), fire("X", "b")}, map[string]int{"X": 1}},
			{[]fa{resolve("X", "b")}, map[string]int{}},
		}},
		{"a group that resolves at once", groupBefore, []string{"X-a", "X-b"}, nil, []firingStep{
			{[]fa{resolve("X", "a"), resolve("X", "b")}, map[string]int{}},
		}},
		{"a group that grows", groupBefore, []string{"X-a", "X-b"}, nil, []firingStep{
			{[]fa{fire("X", "a"), fire("X", "b"), fire("X", "c")}, map[string]int{"X": 1}},
			{[]fa{resolve("X", "a"), resolve("X", "b"), resolve("X", "c")}, map[string]int{}},
		}},
		// Grafana does not list a again, so the push before is known by the
		// alerts it had firing.
		{"a group whose resolved alert is not listed again", groupResolvedBefore, []string{"X-b", "X-c"}, []string{"X-a"}, []firingStep{
			{[]fa{resolve("X", "b"), fire("X", "c")}, map[string]int{"X": 1}},
			{[]fa{resolve("X", "c")}, map[string]int{}},
		}},
		{"a group whose resolved alert is not listed again resolves at once", groupResolvedBefore, []string{"X-b", "X-c"}, []string{"X-a"}, []firingStep{
			{[]fa{resolve("X", "b"), resolve("X", "c")}, map[string]int{}},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := storeWithLast(t, tc.firing, tc.resolved)
			testFiringSequence(t, "", labelSets[0].labels, store, []pushward.SendNotificationRequest{tc.before}, tc.steps)
		})
	}
}

// refusingServer stands in front of the mock server at url and answers 403 to
// the notification sends refuse picks, as the server answers a send over the
// account's quota (a 4xx, which the client does not retry). Every other
// request reaches the mock server, which records it.
func refusingServer(t *testing.T, url string, refuse func(pushward.SendNotificationRequest) bool) *httptest.Server {
	t.Helper()
	target, err := neturl.Parse(url)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/notifications" {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			var n pushward.SendNotificationRequest
			if json.Unmarshal(body, &n) == nil && refuse(n) {
				http.Error(w, `{"status": 403, "title": "Forbidden"}`, http.StatusForbidden)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func isPush(n pushward.SendNotificationRequest) bool { return n.Push == nil || *n.Push }

// A push that fails sends none of its resolved rows: the instances the apps
// count as firing stay so while any of them fires, and Grafana's retry pairs
// them.
func TestFailedPushSendsNoPairingRows(t *testing.T) {
	store := state.NewMemoryStore()
	srv, calls, mu := testutil.MockPushWardServer(t)
	h := handlerWith(t, srv.URL, store)
	refused := handlerWith(t, refusingServer(t, srv.URL, isPush).URL, store)
	for i, step := range []struct {
		h      http.Handler
		alerts []fa
		ok     bool
		want   map[string]int
	}{
		{h, []fa{fire("X", "a"), fire("X", "b")}, true, map[string]int{"X": 1}},
		{refused, []fa{resolve("X", "a"), fire("X", "b")}, false, map[string]int{"X": 1}},
		{h, []fa{resolve("X", "a"), fire("X", "b")}, true, map[string]int{"X": 1}},
		{h, []fa{resolve("X", "b")}, true, map[string]int{}},
	} {
		if w := postWith(t, step.h, "", firingWebhook(step.alerts...)); (w.Code == http.StatusOK) != step.ok {
			t.Fatalf("step %d: %d %s", i+1, w.Code, w.Body.String())
		}
		if _, firing := appsFiring(acktest.Notifications(t, testutil.GetCalls(calls, mu))); !maps.Equal(firing, step.want) {
			t.Errorf("step %d: firing %v, want %v", i+1, firing, step.want)
		}
	}
}

// The push goes out ahead of its resolved rows, so on the last notification
// of the account's quota the push is the one sent. The row refused leaves its
// instance counted as firing.
func TestPushGoesAheadOfItsPairingRows(t *testing.T) {
	store := state.NewMemoryStore()
	srv, calls, mu := testutil.MockPushWardServer(t)
	h := handlerWith(t, srv.URL, store)
	var left atomic.Int32
	left.Store(1)
	lastOne := handlerWith(t, refusingServer(t, srv.URL, func(pushward.SendNotificationRequest) bool {
		return left.Add(-1) < 0
	}).URL, store)
	if w := postWith(t, h, "", firingWebhook(fire("X", "a"), fire("X", "b"))); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if w := postWith(t, lastOne, "", firingWebhook(resolve("X", "a"), fire("X", "b"), fire("X", "c"))); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	ns := acktest.Notifications(t, testutil.GetCalls(calls, mu))
	if len(ns) != 2 || !isPush(ns[1]) || ns[1].Subtitle != "Grafana · 2 firing, 1 resolved" {
		t.Fatalf("notifications = %+v, want the group and its next push", ns)
	}
	if _, firing := appsFiring(ns); firing["X"] != 2 {
		t.Errorf("firing %v, want a still counted next to b", firing)
	}
}

// In a webhook with several alert names every push goes out ahead of any
// name's resolved rows, so near the end of the account's quota the rows of one
// name cannot use up what another name's push needed.
func TestPushesGoAheadOfEveryPairingRow(t *testing.T) {
	srv, calls, mu := testutil.MockPushWardServer(t)
	var left atomic.Int32
	left.Store(3)
	h := handlerAt(t, refusingServer(t, srv.URL, func(pushward.SendNotificationRequest) bool {
		return left.Add(-1) < 0
	}).URL)
	if w := postWith(t, h, "", firingWebhook(fire("X", "a"), fire("X", "b"))); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if w := postWith(t, h, "", firingWebhook(resolve("X", "a"), fire("X", "b"), fire("Y", "c"))); w.Code != http.StatusOK {
		t.Fatalf("%d %s, want both pushes sent and a's row refused", w.Code, w.Body.String())
	}
	ns := acktest.Notifications(t, testutil.GetCalls(calls, mu))
	if len(ns) != 3 || !isPush(ns[1]) || ns[1].Title != "X" || !isPush(ns[2]) || ns[2].Title != "Y" {
		t.Fatalf("notifications = %+v, want the group and the two pushes of the second webhook", ns)
	}
	if _, firing := appsFiring(ns); !maps.Equal(firing, map[string]int{"X": 2, "Y": 1}) {
		t.Errorf("firing %v, want a still counted next to b, and c", firing)
	}
}

// The rows and the record of which instance a push named wait for the
// webhook's later pushes, and Grafana may hang up meanwhile, here on Y's push.
// They go out all the same: Grafana's retry repeats pushes already sent, which
// the relay skips, so nothing else would send them.
func TestPairingOutlivesTheCaller(t *testing.T) {
	store := ctxStore{state.NewMemoryStore()}
	srv, calls, mu := testutil.MockPushWardServer(t)
	if w := postWith(t, handlerWith(t, srv.URL, store), "", firingWebhook(fire("X", "a"), fire("X", "b"))); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	ctx, hangUp := context.WithCancel(context.Background())
	defer hangUp()
	refused := handlerWith(t, refusingServer(t, srv.URL, func(n pushward.SendNotificationRequest) bool {
		if n.Title != "Y" {
			return false
		}
		hangUp()
		return true
	}).URL, store)
	postWith(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		refused.ServeHTTP(w, r.WithContext(ctx))
	}), "", firingWebhook(resolve("X", "a"), fire("X", "b"), fire("Y", "c")))

	ns := acktest.Notifications(t, testutil.GetCalls(calls, mu))
	if len(ns) != 3 || isPush(ns[2]) || ns[2].Metadata["instance"] != "a" {
		t.Fatalf("notifications = %+v, want the group, its next push and a's row", ns)
	}
	if _, firing := appsFiring(ns); !maps.Equal(firing, map[string]int{"X": 1}) {
		t.Errorf("firing %v, want b alone", firing)
	}
	if open := recordedOpen(t, store, "X"); !slices.Equal(open, []string{hashID("b")}) {
		t.Errorf("recorded as firing in the apps: %v, want b alone", open)
	}
}

// recordedOpen lists the instance keys of the alert name that its group
// records tell the apps count as firing.
func recordedOpen(t *testing.T, store state.Store, alertname string) []string {
	t.Helper()
	rows, err := store.GetGroup(context.Background(), "grafana", testKey, text.SlugHash("grafana", alertname, 6))
	if err != nil {
		t.Fatal(err)
	}
	rs := decodeRecords(rows, "", slog.Default())
	var open []string
	for _, r := range rs {
		for id := range r.Keys {
			if rs.open(id) && !slices.Contains(open, id) {
				open = append(open, id)
			}
		}
	}
	slices.Sort(open)
	return open
}

// The rows of every alert name follow the webhook's last push, in the order
// of the names.
func TestPairingRowsFollowEveryPush(t *testing.T) {
	srv, calls, mu := testutil.MockPushWardServer(t)
	h := handlerAt(t, srv.URL)
	for _, payload := range []string{
		firingWebhook(fire("X", "a"), fire("X", "b"), fire("Y", "c"), fire("Y", "d")),
		firingWebhook(resolve("X", "a"), fire("X", "b"), resolve("Y", "c"), fire("Y", "d"), fire("Z", "e")),
	} {
		if w := postWith(t, h, "", payload); w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	}
	var got []string
	for _, n := range acktest.Notifications(t, testutil.GetCalls(calls, mu))[2:] {
		got = append(got, fmt.Sprintf("%s push=%v", n.Title, isPush(n)))
	}
	if want := []string{"X push=true", "Y push=true", "Z push=true", "X push=false", "Y push=false"}; !slices.Equal(got, want) {
		t.Errorf("second webhook sent %q, want %q", got, want)
	}
}

// Two notification groups of one alert name that fire on the same instance
// (a policy grouped by a label other than instance) share the key the apps
// file that instance under. A resolve in one group leaves the instance
// counted as firing while the other group still fires there, and h2, which
// the first group's push names once h1 resolves in it, is counted next to it.
func TestTwoGroupsOfOneNameOnOneInstance(t *testing.T) {
	labels := func(i string) string {
		host, mount, _ := strings.Cut(i, "/")
		return `, "instance": "` + host + `", "mountpoint": "` + mount + `"`
	}
	webhook := func(groupKey string, alerts ...fa) string {
		return strings.Replace(firingWebhookWith(labels, alerts...), `"{}:{}"`, `"`+groupKey+`"`, 1)
	}
	srv, calls, mu := testutil.MockPushWardServer(t)
	h := handlerAt(t, srv.URL)
	for i, step := range []struct {
		payload string
		want    map[string]int
	}{
		{webhook("a", fire("X", "h1/a"), fire("X", "h2/a")), map[string]int{"X": 1}},
		{webhook("b", fire("X", "h1/b")), map[string]int{"X": 1}},
		// h1/b still fires.
		{webhook("a", resolve("X", "h1/a"), fire("X", "h2/a")), map[string]int{"X": 2}},
		{webhook("a", resolve("X", "h2/a")), map[string]int{"X": 1}},
		// Its group's repeat, after the other group's push, sends it again.
		{webhook("b", fire("X", "h1/b")), map[string]int{"X": 1}},
		{webhook("b", resolve("X", "h1/b")), map[string]int{}},
	} {
		if w := postWith(t, h, "", step.payload); w.Code != http.StatusOK {
			t.Fatalf("step %d: %d %s", i+1, w.Code, w.Body.String())
		}
		if _, firing := appsFiring(acktest.Notifications(t, testutil.GetCalls(calls, mu))); !maps.Equal(firing, step.want) {
			t.Errorf("step %d: firing %v, want %v", i+1, firing, step.want)
		}
	}
}

// The row that answers a group's push from before is filed under the job
// alone, and follows the push.
func TestPairingRowForAGroupPushFromBefore(t *testing.T) {
	srv, calls, mu := testutil.MockPushWardServer(t)
	h := handlerWith(t, srv.URL, storeWithLast(t, []string{"X-a", "X-b"}, nil))
	if w := postWith(t, h, "", firingWebhook(resolve("X", "a"), fire("X", "b"))); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	ns := acktest.Notifications(t, testutil.GetCalls(calls, mu))
	if len(ns) != 2 {
		t.Fatalf("%d notifications, want the push and the row", len(ns))
	}
	if !isPush(ns[0]) || ns[0].Metadata["instance"] != "b" {
		t.Errorf("push = %+v, want the group's, filed under b", ns[0])
	}
	assertSameRequest(t, ns[1], pushward.SendNotificationRequest{
		Title: "X", Subtitle: "Grafana", Body: "Resolved · X",
		ThreadID: "grafana", CollapseID: text.SlugHash("grafana", "X", 6), Level: pushward.LevelPassive,
		Source: "grafana", SourceDisplayName: "Grafana",
		Metadata: map[string]string{"alertname": "X", "job": "node"},
		Push:     pushward.BoolPtr(false),
	})
}

// The notification a resolved instance gets so the apps stop counting it is
// the resolved push its own webhook would have sent, without the push.
func TestPairingRowIsTheResolvedPushWithoutAPush(t *testing.T) {
	srv, calls, mu := testutil.MockPushWardServer(t)
	h := handlerAt(t, srv.URL)
	for _, payload := range []string{
		firingWebhook(fire("X", "a"), fire("X", "b")),
		firingWebhook(resolve("X", "a"), fire("X", "b")),
	} {
		if w := postWith(t, h, "", payload); w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	}
	ns := acktest.Notifications(t, testutil.GetCalls(calls, mu))
	if len(ns) != 3 {
		t.Fatalf("%d notifications, want the group, the group again and a's row", len(ns))
	}
	if !isPush(ns[1]) || ns[1].Metadata["instance"] != "b" {
		t.Errorf("second = %+v, want the group's push, filed under b", ns[1])
	}

	srv2, calls2, mu2 := testutil.MockPushWardServer(t)
	if w := postWith(t, handlerAt(t, srv2.URL), "", firingWebhook(resolve("X", "a"))); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	want := acktest.Notifications(t, testutil.GetCalls(calls2, mu2))[0]
	want.Push = pushward.BoolPtr(false)
	assertSameRequest(t, ns[2], want)
}

func assertSameRequest(t *testing.T, got, want pushward.SendNotificationRequest) {
	t.Helper()
	g, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	w, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if string(g) != string(w) {
		t.Errorf("notification\n got %s\nwant %s", g, w)
	}
}

// A webhook sends at most 32 pairing rows per alert name; the instances past
// that stay counted as firing.
func TestPairingRowsCapped(t *testing.T) {
	srv, calls, mu := testutil.MockPushWardServer(t)
	h := handlerAt(t, srv.URL)
	var resolved []fa
	for i := range 40 {
		inst := fmt.Sprintf("i%02d", i)
		// One group per instance first, as a policy grouped by instance sends.
		payload := strings.Replace(firingWebhook(fire("X", inst)), `"{}:{}"`, `"`+inst+`"`, 1)
		if w := postWith(t, h, "", payload); w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
		resolved = append(resolved, resolve("X", inst))
	}
	before := len(acktest.Notifications(t, testutil.GetCalls(calls, mu)))
	logs := captureLogs(t)
	if w := postWith(t, h, "", firingWebhook(resolved...)); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	ns := acktest.Notifications(t, testutil.GetCalls(calls, mu))
	silent := 0
	for _, n := range ns[before:] {
		if n.Push != nil && !*n.Push {
			silent++
		}
	}
	const capped = 32 // the README names it
	if silent != capped || len(ns)-before != capped+1 {
		t.Errorf("%d notifications, %d without a push; want the push and %d rows", len(ns)-before, silent, capped)
	}
	if _, firing := appsFiring(ns); firing["X"] != 40-1-capped {
		t.Errorf("firing %v, want %d instances left", firing, 40-1-capped)
	}
	if !strings.Contains(logs.String(), "pairing rows capped, instances left firing in the apps") {
		t.Errorf("cap not logged: %s", logs)
	}
}

// Grafana's repeats keep the record of which instance a group's push named
// alive while the group fires, though they send nothing.
func TestPairingSurvivesTheStaleTimeoutThroughRepeats(t *testing.T) {
	srv, calls, mu := testutil.MockPushWardServer(t)
	store := &agingStore{MemoryStore: state.NewMemoryStore(), written: map[string]bool{}}
	h := handlerWith(t, srv.URL, store)
	post := func(payload string) {
		t.Helper()
		if w := postWith(t, h, "", payload); w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	}
	post(firingWebhook(fire("X", "b")))
	group := firingWebhook(fire("X", "a"), fire("X", "b"))
	post(group)
	store.age(t)
	post(group) // a repeat: deduped
	store.age(t)
	post(firingWebhook(resolve("X", "a"), resolve("X", "b")))
	if _, firing := appsFiring(acktest.Notifications(t, testutil.GetCalls(calls, mu))); len(firing) != 0 {
		t.Errorf("firing %v after everything resolved", firing)
	}
}

// The push about one alert keeps every field it had; with retract=1 it only
// leaves the alert name out.
func TestSingleAlertPushUnchanged(t *testing.T) {
	alert := func(status string) string {
		return `{"alerts": [{"status": "` + status + `",
			"labels": {"alertname": "DiskFull", "severity": "critical", "instance": "nas-01", "job": "node", "mountpoint": "/data"},
			"annotations": {"summary": "Disk 93% full", "runbook_url": "https://runbooks.example.com/disk"},
			"startsAt": "2026-02-18T10:30:00+01:00", "fingerprint": "f1",
			"generatorURL": "https://grafana.example.com/alerting/grafana/abc/view",
			"silenceURL": "https://grafana.example.com/alerting/silence/new?alertmanager=grafana",
			"dashboardURL": "https://grafana.example.com/d/abc",
			"imageURL": "https://grafana.example.com/render/abc.png",
			"values": {"A": 93.5}}]}`
	}
	meta := func(retract bool) map[string]string {
		m := map[string]string{
			"alertname": "DiskFull", "severity": "critical", "instance": "nas-01", "job": "node",
			"fingerprint": "f1", "annotation_summary": "Disk 93% full",
			"annotation_runbook_url": "https://runbooks.example.com/disk",
			"starts_at":              "2026-02-18T09:30:00Z",
			"silence_url":            "https://grafana.example.com/alerting/silence/new?alertmanager=grafana",
			"generator_url":          "https://grafana.example.com/alerting/grafana/abc/view",
			"values":                 "A = 93.5",
		}
		if retract {
			delete(m, "alertname")
		}
		return m
	}
	collapse := text.SlugHash("grafana", "DiskFull", 6)
	firing := func(retract bool) pushward.SendNotificationRequest {
		return pushward.SendNotificationRequest{
			Title: "DiskFull", Subtitle: "Grafana · nas-01", Body: "Disk 93% full",
			ThreadID: "grafana", CollapseID: collapse, Level: pushward.LevelActive, Source: "grafana", SourceDisplayName: "Grafana",
			URL: "https://grafana.example.com/d/abc", Media: pushward.MediaImage("https://grafana.example.com/render/abc.png"),
			Metadata: meta(retract), Push: pushward.BoolPtr(true),
		}
	}
	resolved := func(retract bool) pushward.SendNotificationRequest {
		r := firing(retract)
		r.Body, r.Level = "Resolved · DiskFull · Disk 93% full", pushward.LevelPassive
		return r
	}
	for _, tc := range []struct {
		query string
		// zero devices reached makes the retract send the Resolved as well
		retractDevices int
		want           []pushward.SendNotificationRequest
	}{
		{"", 1, []pushward.SendNotificationRequest{firing(false), resolved(false)}},
		{"retract=1", 0, []pushward.SendNotificationRequest{firing(true), resolved(true)}},
	} {
		t.Run(cmpOr(tc.query, "plain"), func(t *testing.T) {
			srv, calls, mu := testutil.MockPushWardServerWith(t, testutil.MockOptions{RetractDevices: &tc.retractDevices})
			h := handlerAt(t, srv.URL)
			for _, status := range []string{"firing", "resolved"} {
				if w := postWith(t, h, tc.query, alert(status)); w.Code != http.StatusOK {
					t.Fatalf("%d %s", w.Code, w.Body.String())
				}
			}
			ns := acktest.Notifications(t, testutil.GetCalls(calls, mu))
			if len(ns) != len(tc.want) {
				t.Fatalf("%d notifications, want %d", len(ns), len(tc.want))
			}
			for i := range ns {
				assertSameRequest(t, ns[i], tc.want[i])
			}
		})
	}
}

// The push about a group keeps its banner and names the instance the apps
// file it under, here the one that still fires.
func TestGroupedPushNamesAnInstance(t *testing.T) {
	srv, calls, mu := testutil.MockPushWardServer(t)
	h := handlerAt(t, srv.URL)
	if w := postWith(t, h, "", firingWebhook(resolve("X", "a"), fire("X", "b"), fire("X", "c"))); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	ns := acktest.Notifications(t, testutil.GetCalls(calls, mu))
	if len(ns) != 1 {
		t.Fatalf("%d notifications, want 1", len(ns))
	}
	assertSameRequest(t, ns[0], pushward.SendNotificationRequest{
		Title: "X", Subtitle: "Grafana · 2 firing, 1 resolved", Body: "X · b, c",
		ThreadID: "grafana", CollapseID: text.SlugHash("grafana", "X", 6), Level: pushward.LevelActive,
		Source: "grafana", SourceDisplayName: "Grafana",
		Metadata: map[string]string{
			"firing_count": "2", "resolved_count": "1", "alertname": "X", "instance": "b", "job": "node",
			"b": "Firing · X on b", "c": "Firing · X on c", "a": "Resolved · X on a",
		},
		Push: pushward.BoolPtr(true),
	})
}

// The row of a group's push in the apps is the instance it names, so its start
// time, silence and rule links are that alert's. The banner stays the group's
// first alert's: b fired alone first, so the grown group's push names b while
// listing a first.
func TestGroupedPushLinksTheNamedInstance(t *testing.T) {
	alert := func(inst, startsAt string) string {
		return `{"status": "firing", "labels": {"alertname": "X", "instance": "` + inst + `", "job": "node"},
			"annotations": {"summary": "X on ` + inst + `"}, "fingerprint": "X-` + inst + `", "startsAt": "` + startsAt + `",
			"generatorURL": "https://grafana.example.com/alerting/grafana/` + inst + `/view",
			"silenceURL": "https://grafana.example.com/alerting/silence/new?matcher=instance%3D` + inst + `",
			"dashboardURL": "https://grafana.example.com/d/` + inst + `",
			"imageURL": "https://grafana.example.com/render/` + inst + `.png"}`
	}
	a, b := alert("a", "2026-12-01T10:00:00Z"), alert("b", "2026-12-01T08:15:00Z")
	srv, calls, mu := testutil.MockPushWardServer(t)
	h := handlerAt(t, srv.URL)
	for _, payload := range []string{`{"alerts": [` + b + `]}`, `{"alerts": [` + a + `, ` + b + `]}`} {
		if w := postWith(t, h, "", payload); w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	}
	ns := acktest.Notifications(t, testutil.GetCalls(calls, mu))
	if len(ns) != 2 {
		t.Fatalf("%d notifications, want b's push and the group's", len(ns))
	}
	assertSameRequest(t, ns[1], pushward.SendNotificationRequest{
		Title: "X", Subtitle: "Grafana · 2 firing", Body: "X · a, b",
		ThreadID: "grafana", CollapseID: text.SlugHash("grafana", "X", 6), Level: pushward.LevelActive,
		Source: "grafana", SourceDisplayName: "Grafana",
		URL: "https://grafana.example.com/d/a", Media: pushward.MediaImage("https://grafana.example.com/render/a.png"),
		Metadata: map[string]string{
			"firing_count": "2", "resolved_count": "0", "alertname": "X", "instance": "b", "job": "node",
			"starts_at":     "2026-12-01T08:15:00Z",
			"silence_url":   "https://grafana.example.com/alerting/silence/new?matcher=instance%3Db",
			"generator_url": "https://grafana.example.com/alerting/grafana/b/view",
			"a":             "Firing · X on a\nSilence: https://grafana.example.com/alerting/silence/new?matcher=instance%3Da",
			"b":             "Firing · X on b\nSilence: https://grafana.example.com/alerting/silence/new?matcher=instance%3Db",
		},
		Push: pushward.BoolPtr(true),
	})
}

// A group's record keeps maxRecordKeys instances. A notification filed under
// one past that is left out, and mark says so; one already listed stays.
func TestGroupRecordCapped(t *testing.T) {
	rs := &nameRecords{stateKey: "x", sub: recordSub("g"), all: records{}}
	rs.next(&alertGroup{alertname: "X"}, nil, nil, slog.Default())
	for i := range maxRecordKeys {
		if !rs.mark(&instanceKey{value: fmt.Sprintf("i%03d", i)}, stamp(), true) {
			t.Fatalf("key %d left out below the cap", i)
		}
	}
	if rs.mark(&instanceKey{value: "new"}, stamp(), true) || rs.open("new") {
		t.Error("a key past the cap was recorded")
	}
	if !rs.mark(&instanceKey{value: "i000"}, stamp(), false) || rs.open("i000") || len(rs.all[rs.sub].Keys) != maxRecordKeys {
		t.Error("a key already listed was reported left out, or stayed firing")
	}
}
