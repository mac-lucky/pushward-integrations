package grafana

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mac-lucky/pushward-integrations/relay/internal/ack/acktest"
	"github.com/mac-lucky/pushward-integrations/relay/internal/client"
	"github.com/mac-lucky/pushward-integrations/relay/internal/state"
	"github.com/mac-lucky/pushward-integrations/shared/pushward"
	"github.com/mac-lucky/pushward-integrations/shared/testutil"
	"github.com/mac-lucky/pushward-integrations/shared/text"
)

// ga is one alert X of a webhook in the tests of several notification groups
// of one alert name: a filesystem alert on a host and mount, which Grafana
// groups by mount.
type ga struct{ host, mount, status string }

// gf and gr are the alert on "host/mount", firing and resolved.
func gf(inst string) ga {
	host, mount, _ := strings.Cut(inst, "/")
	return ga{host, mount, "firing"}
}

func gr(inst string) ga {
	a := gf(inst)
	a.status = "resolved"
	return a
}

// groupLabelSets are the labels the alerts carry besides alertname and
// mountpoint, given the host, and what the apps count firing for X then.
// count gets the count for alerts the apps tell apart by host and the alerts
// firing in each group.
var groupLabelSets = []struct {
	name   string
	labels func(host string) string
	count  func(byHost int, firing map[string]int) int
}{
	{"instance and job", func(h string) string { return `, "instance": "` + h + `", "job": "node"` }, countByHost},
	{"instance", func(h string) string { return `, "instance": "` + h + `"` }, countByHost},
	// Every alert is filed under the job, so X counts once while anything
	// fires.
	{"one job", func(string) string { return `, "job": "node"` }, func(_ int, firing map[string]int) int {
		n := 0
		for _, c := range firing {
			n += c
		}
		return min(n, 1)
	}},
	// Every alert is filed under its own fingerprint: the groups share no
	// instance, and each counts once while it fires.
	{"fingerprint", func(string) string { return "" }, func(_ int, firing map[string]int) int {
		n := 0
		for _, c := range firing {
			if c > 0 {
				n++
			}
		}
		return n
	}},
}

func countByHost(byHost int, _ map[string]int) int { return byHost }

// groupWebhook is the webhook of the group of mount with alerts.
func groupWebhook(labels func(string) string, mount string, alerts ...ga) string {
	parts := make([]string, len(alerts))
	for i, a := range alerts {
		parts[i] = `{"status": "` + a.status + `", "labels": {"alertname": "X", "mountpoint": "/` + a.mount + `"` + labels(a.host) +
			`}, "annotations": {"summary": "X on ` + a.host + `:/` + a.mount + `"}, "fingerprint": "X-` + a.host + "-" + a.mount + `"}`
	}
	return `{"groupKey": "{}:{mountpoint=\"/` + mount + `\"}", "alerts": [` + strings.Join(parts, ",") + `]}`
}

type groupStep struct {
	mount  string
	alerts []ga
	// byHost is what the apps count firing for X afterwards when they tell
	// the alerts apart by host.
	byHost int
}

// groupSequences are webhooks of several notification groups of the alert
// name X, which Grafana groups by mount, so the groups fire on the same
// hosts. Each lists every alert of its group that fires and those that
// resolved since the group's last webhook.
var groupSequences = []struct {
	name  string
	steps []groupStep
}{
	{"both fire, the first resolves first", []groupStep{
		{"root", []ga{gf("h1/root")}, 1},
		{"data", []ga{gf("h1/data")}, 1},
		{"root", []ga{gr("h1/root")}, 1},
		{"data", []ga{gr("h1/data")}, 0},
	}},
	{"both fire, the second resolves first", []groupStep{
		{"root", []ga{gf("h1/root")}, 1},
		{"data", []ga{gf("h1/data")}, 1},
		{"data", []ga{gr("h1/data")}, 1},
		{"root", []ga{gr("h1/root")}, 0},
	}},
	{"one fires, resolves and fires again while the other fires", []groupStep{
		{"root", []ga{gf("h1/root")}, 1},
		{"data", []ga{gf("h1/data")}, 1},
		{"root", []ga{gr("h1/root")}, 1},
		{"root", []ga{gf("h1/root")}, 1},
		{"data", []ga{gr("h1/data")}, 1},
		{"root", []ga{gr("h1/root")}, 0},
	}},
	{"one fires again after both resolved", []groupStep{
		{"root", []ga{gf("h1/root")}, 1},
		{"data", []ga{gf("h1/data")}, 1},
		{"root", []ga{gr("h1/root")}, 1},
		{"data", []ga{gr("h1/data")}, 0},
		{"root", []ga{gf("h1/root")}, 1},
		{"root", []ga{gr("h1/root")}, 0},
	}},
	{"group pushes", []groupStep{
		{"root", []ga{gf("h1/root"), gf("h2/root")}, 1},
		{"data", []ga{gf("h1/data"), gf("h3/data")}, 1},
		{"root", []ga{gr("h1/root"), gf("h2/root")}, 2},
		{"data", []ga{gr("h1/data"), gf("h3/data")}, 2},
		{"root", []ga{gr("h2/root")}, 1},
		{"data", []ga{gr("h3/data")}, 0},
	}},
	{"a group resolves at once while a single alert fires", []groupStep{
		{"root", []ga{gf("h1/root"), gf("h2/root")}, 1},
		{"data", []ga{gf("h1/data")}, 1},
		{"root", []ga{gr("h1/root"), gr("h2/root")}, 1},
		{"data", []ga{gr("h1/data")}, 0},
	}},
	{"a single alert resolves while a group fires", []groupStep{
		{"data", []ga{gf("h1/data")}, 1},
		{"root", []ga{gf("h1/root"), gf("h2/root")}, 1},
		{"data", []ga{gr("h1/data")}, 1},
		{"root", []ga{gr("h1/root"), gf("h2/root")}, 1},
		{"root", []ga{gr("h2/root")}, 0},
	}},
	{"a group resolves at once where the other still fires on every host", []groupStep{
		{"root", []ga{gf("h1/root"), gf("h2/root")}, 1},
		{"data", []ga{gf("h1/data"), gf("h2/data")}, 1},
		{"root", []ga{gr("h1/root"), gr("h2/root")}, 1},
		{"data", []ga{gr("h1/data"), gr("h2/data")}, 0},
	}},
	{"a repeat between the other group's webhooks", []groupStep{
		{"data", []ga{gf("h1/data")}, 1},
		{"root", []ga{gf("h1/root")}, 1},
		{"root", []ga{gf("h1/root")}, 1}, // the same as the last push: sends nothing
		{"data", []ga{gr("h1/data")}, 1},
		{"root", []ga{gf("h1/root")}, 1}, // after the other group's push: sent again
		{"root", []ga{gr("h1/root")}, 0},
	}},
	{"three groups", []groupStep{
		{"root", []ga{gf("h1/root")}, 1},
		{"data", []ga{gf("h1/data")}, 1},
		{"var", []ga{gf("h1/var")}, 1},
		{"data", []ga{gr("h1/data")}, 1},
		{"root", []ga{gr("h1/root")}, 1},
		{"var", []ga{gr("h1/var")}, 0},
	}},
	{"three groups of several hosts", []groupStep{
		{"root", []ga{gf("h1/root"), gf("h2/root")}, 1},
		{"data", []ga{gf("h1/data"), gf("h3/data")}, 1},
		{"var", []ga{gf("h1/var")}, 1},
		{"root", []ga{gr("h1/root"), gr("h2/root")}, 1},
		{"var", []ga{gr("h1/var")}, 1},
		{"data", []ga{gr("h1/data"), gr("h3/data")}, 0},
	}},
	{"other hosts fire and resolve in the same webhooks", []groupStep{
		{"root", []ga{gf("h1/root"), gf("h2/root")}, 1},
		{"data", []ga{gf("h1/data"), gf("h2/data")}, 1},
		{"root", []ga{gr("h1/root"), gf("h2/root"), gf("h3/root")}, 2},
		{"data", []ga{gr("h2/data"), gf("h1/data")}, 2},
		{"root", []ga{gr("h2/root"), gr("h3/root")}, 1},
		{"data", []ga{gr("h1/data")}, 0},
	}},
	{"a group moves on to another host while the other fires", []groupStep{
		{"root", []ga{gf("h1/root")}, 1},
		{"data", []ga{gf("h1/data"), gf("h2/data")}, 1},
		{"root", []ga{gr("h1/root"), gf("h3/root")}, 2},
		{"data", []ga{gr("h1/data"), gr("h2/data")}, 1},
		{"root", []ga{gr("h3/root")}, 0},
	}},
}

// While an alert fires under an instance in any notification group of its
// name, the apps count that instance as firing once they have, and once the
// last alert there resolves they do not, whatever order the groups post in.
func TestAppsCountGroupsOfOneNameOnOneInstance(t *testing.T) {
	for _, set := range groupLabelSets {
		for _, seq := range groupSequences {
			t.Run(set.name+"/"+seq.name, func(t *testing.T) {
				store := state.NewMemoryStore()
				testGroupSequence(t, set.labels, set.count, store, seq.steps)
				// Nothing fires, so no record says the apps count anything.
				if open := recordedOpen(t, store, "X"); len(open) > 0 {
					t.Errorf("recorded as firing in the apps after every alert resolved: %v", open)
				}
			})
		}
	}
}

// testGroupSequence posts each step's webhook to a handler on store and checks
// the pushes it sent and what the apps count afterwards. Before the steps
// numbered in aged, StaleTimeout passes: store is an agingStore then.
func testGroupSequence(t *testing.T, labels func(string) string, count func(int, map[string]int) int, store state.Store, steps []groupStep, aged ...int) {
	t.Helper()
	srv, calls, mu := testutil.MockPushWardServer(t)
	h := handlerWith(t, srv.URL, store)
	firing := map[string]int{}
	last, seen := "", 0
	for i, step := range steps {
		if slices.Contains(aged, i+1) {
			store.(*agingStore).age(t)
		}
		if w := postWith(t, h, "", groupWebhook(labels, step.mount, step.alerts...)); w.Code != http.StatusOK {
			t.Fatalf("step %d: %d %s", i+1, w.Code, w.Body.String())
		}
		ns := acktest.Notifications(t, testutil.GetCalls(calls, mu))

		// One push per webhook, unless it is the last push again, and every
		// notification without a push changes what the apps count for its
		// instance.
		pushes := 0
		if s := pushedState(step.alerts); s != last {
			pushes, last = 1, s
		}
		banners := 0
		for j := seen; j < len(ns); j++ {
			if isPush(ns[j]) {
				banners++
			} else if !answers(ns, j) {
				t.Errorf("step %d: %q filed under %v changes nothing in the apps", i+1, ns[j].Body, appsKeyOf(j, ns[j]))
			}
		}
		if banners != pushes {
			t.Errorf("step %d: %d pushes, want %d", i+1, banners, pushes)
		}
		seen = len(ns)

		firing[step.mount] = 0
		for _, a := range step.alerts {
			if a.status == "firing" {
				firing[step.mount]++
			}
		}
		_, got := appsFiring(ns)
		if want := count(step.byHost, firing); got["X"] != want {
			t.Errorf("step %d: apps count X firing %d times, want %d (%v)", i+1, got["X"], want, got)
		}
	}
}

// pushedState is what the relay compares a webhook's alerts by to the last
// push of their name.
func pushedState(alerts []ga) string {
	var f, r []string
	for _, a := range alerts {
		if a.status == "firing" {
			f = append(f, a.host+"/"+a.mount)
		} else {
			r = append(r, a.host+"/"+a.mount)
		}
	}
	slices.Sort(f)
	slices.Sort(r)
	return fmt.Sprint(f, r)
}

// answers reports whether ns[j] changes what the apps count for its instance:
// the newest notification before it there reads the other way.
func answers(ns []pushward.SendNotificationRequest, j int) bool {
	k := appsKeyOf(j, ns[j])
	for i := j - 1; i >= 0; i-- {
		if appsKeyOf(i, ns[i]) == k {
			return appsCountFiring(ns[i]) != appsCountFiring(ns[j])
		}
	}
	return false
}

// The notification that files an instance as firing again names the alert
// and the instance, without a push.
func TestFiringRowNamesTheInstance(t *testing.T) {
	labels := groupLabelSets[0].labels
	srv, calls, mu := testutil.MockPushWardServer(t)
	h := handlerAt(t, srv.URL)
	for _, payload := range []string{
		groupWebhook(labels, "root", gf("nas-01/root")),
		groupWebhook(labels, "data", gf("nas-01/data")),
		groupWebhook(labels, "root", gr("nas-01/root")),
	} {
		if w := postWith(t, h, "", payload); w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	}
	ns := acktest.Notifications(t, testutil.GetCalls(calls, mu))
	if len(ns) != 4 || !isPush(ns[2]) || ns[2].Body != "Resolved · X · X on nas-01:/root" {
		t.Fatalf("notifications = %+v, want two pushes, root's resolved push and a row", ns)
	}
	assertSameRequest(t, ns[3], pushward.SendNotificationRequest{
		Title: "X", Subtitle: "Grafana · nas-01", Body: "X · nas-01",
		ThreadID: "grafana", CollapseID: text.SlugHash("grafana", "X", 6), Level: pushward.LevelActive,
		Source: "grafana", SourceDisplayName: "Grafana",
		Metadata: map[string]string{"alertname": "X", "instance": "nas-01"},
		Push:     pushward.BoolPtr(false),
	})
}

// A policy change ends a group and lists its alerts in another, and the old
// group's record stays until it expires. The alert it lists firing resolves
// in the new group, and a later resolve on the same host is still paired.
func TestPolicyChangeLeavesNoAlertFiring(t *testing.T) {
	labels := groupLabelSets[1].labels
	webhook := func(groupKey string, alerts ...ga) string {
		return strings.Replace(groupWebhook(labels, "", alerts...), `"{}:{mountpoint=\"/\"}"`, `"`+groupKey+`"`, 1)
	}
	srv, calls, mu := testutil.MockPushWardServer(t)
	h := handlerAt(t, srv.URL)
	for i, step := range []struct {
		payload string
		want    int
	}{
		{webhook("old", gf("h1/root")), 1},
		// The policy now groups by job: the old group posts no more.
		{webhook("new", gf("h1/root"), gf("h2/root")), 1},
		{webhook("new", gr("h1/root"), gf("h2/root")), 1},
		{webhook("other", gf("h1/data")), 2},
		{webhook("other", gr("h1/data")), 1},
		{webhook("new", gr("h2/root")), 0},
	} {
		if w := postWith(t, h, "", step.payload); w.Code != http.StatusOK {
			t.Fatalf("step %d: %d %s", i+1, w.Code, w.Body.String())
		}
		if _, firing := appsFiring(acktest.Notifications(t, testutil.GetCalls(calls, mu))); firing["X"] != step.want {
			t.Errorf("step %d: firing %v, want X %d", i+1, firing, step.want)
		}
	}
}

// quietSequences are webhooks of groups of X in which the group that filed
// the apps' newest notification on a host goes quiet, while another group
// keeps firing there for longer than StaleTimeout through its repeats. Before
// the steps in aged, StaleTimeout passes: every row nothing wrote since the
// last of them is gone, the quiet group's record among them.
var quietSequences = []struct {
	name  string
	steps []groupStep
	aged  []int
}{
	{"the group that filed it resolved", []groupStep{
		{"root", []ga{gf("h1/root"), gf("h2/root")}, 1},
		{"data", []ga{gf("h2/data")}, 2},
		{"data", []ga{gr("h2/data")}, 2},
		{"root", []ga{gf("h1/root"), gf("h2/root")}, 2},
		{"root", []ga{gf("h1/root"), gf("h2/root")}, 2},
		{"root", []ga{gr("h2/root"), gf("h1/root")}, 1},
		{"root", []ga{gr("h1/root")}, 0},
	}, []int{4, 5, 6}},
	{"the group that filed it resolved, the other's push names another host", []groupStep{
		{"data", []ga{gf("a0/data"), gf("h1/data")}, 1},
		{"root", []ga{gf("h1/root")}, 2},
		{"root", []ga{gr("h1/root")}, 2},
		{"data", []ga{gf("a0/data"), gf("h1/data")}, 2},
		{"data", []ga{gf("a0/data"), gf("h1/data")}, 2},
		{"data", []ga{gr("h1/data"), gf("a0/data")}, 1},
		{"data", []ga{gr("a0/data")}, 0},
	}, []int{4, 5, 6}},
	// A policy change moves the alerts of two groups into one, whose push
	// names one of them.
	{"two groups move into one", []groupStep{
		{"g0", []ga{gf("h0/root")}, 1},
		{"g1", []ga{gf("h1/root")}, 2},
		{"new", []ga{gf("h0/root"), gf("h1/root")}, 2},
		{"new", []ga{gf("h0/root"), gf("h1/root")}, 2},
		{"new", []ga{gr("h1/root"), gf("h0/root")}, 1},
		{"new", []ga{gr("h0/root")}, 0},
	}, []int{4, 5}},
	{"five groups move into one that resolves at once", []groupStep{
		{"g0", []ga{gf("h0/root")}, 1},
		{"g1", []ga{gf("h1/root")}, 2},
		{"g2", []ga{gf("h2/root")}, 3},
		{"g3", []ga{gf("h3/root")}, 4},
		{"g4", []ga{gf("h4/root")}, 5},
		{"new", []ga{gf("h0/root"), gf("h1/root"), gf("h2/root"), gf("h3/root"), gf("h4/root")}, 5},
		{"new", []ga{gf("h0/root"), gf("h1/root"), gf("h2/root"), gf("h3/root"), gf("h4/root")}, 5},
		{"new", []ga{gr("h0/root"), gr("h1/root"), gr("h2/root"), gr("h3/root"), gr("h4/root")}, 0},
	}, []int{7, 8}},
}

// The notification a group filed on an instance stays known after that group
// went quiet and its record expired, while another group fires there: the
// group that fires keeps it in its own record, which its repeats keep alive,
// so the instance is paired once it resolves.
func TestQuietGroupsNotificationOutlivesItsRecord(t *testing.T) {
	for _, set := range groupLabelSets[:2] {
		for _, seq := range quietSequences {
			t.Run(set.name+"/"+seq.name, func(t *testing.T) {
				store := &agingStore{MemoryStore: state.NewMemoryStore(), written: map[string]bool{}}
				testGroupSequence(t, set.labels, set.count, store, seq.steps, seq.aged...)
				if open := recordedOpen(t, store, "X"); len(open) > 0 {
					t.Errorf("recorded as firing in the apps after every alert resolved: %v", open)
				}
			})
		}
	}
}

type atOnceStep struct {
	payloads []string // posted at the same moment when there are two
	want     int
}

func atOnce(mount string, alerts ...ga) string {
	return groupWebhook(groupLabelSets[1].labels, mount, alerts...)
}

// atOnceSequences are webhooks of two groups of X, some of which Grafana
// posts at the same moment, and what the apps count firing for X after each
// step.
var atOnceSequences = []struct {
	name  string
	steps []atOnceStep
}{
	{"groups fire on other hosts", []atOnceStep{
		{[]string{atOnce("root", gf("h1/root"), gf("h3/root")), atOnce("data", gf("h2/data"), gf("h4/data"))}, 2},
		{[]string{atOnce("root", gr("h1/root"), gf("h3/root"))}, 2},
		{[]string{atOnce("data", gr("h2/data"), gf("h4/data"))}, 2},
		{[]string{atOnce("root", gr("h3/root"))}, 1},
		{[]string{atOnce("data", gr("h4/data"))}, 0},
	}},
	{"both fire on one host", []atOnceStep{
		{[]string{atOnce("root", gf("h1/root")), atOnce("data", gf("h1/data"))}, 1},
		{[]string{atOnce("root", gr("h1/root"))}, 1},
		{[]string{atOnce("data", gr("h1/data"))}, 0},
	}},
	{"both resolve on one host", []atOnceStep{
		{[]string{atOnce("root", gf("h1/root"))}, 1},
		{[]string{atOnce("data", gf("h1/data"))}, 1},
		{[]string{atOnce("root", gr("h1/root")), atOnce("data", gr("h1/data"))}, 0},
	}},
	{"one resolves as the other fires on one host", []atOnceStep{
		{[]string{atOnce("root", gf("h1/root"))}, 1},
		{[]string{atOnce("root", gr("h1/root")), atOnce("data", gf("h1/data"))}, 1},
		{[]string{atOnce("data", gr("h1/data"))}, 0},
	}},
	{"groups resolve at once on hosts the other fires on", []atOnceStep{
		{[]string{atOnce("root", gf("h1/root"), gf("h2/root"))}, 1},
		{[]string{atOnce("data", gf("h1/data"), gf("h2/data"))}, 1},
		{[]string{atOnce("root", gr("h1/root"), gr("h2/root")), atOnce("data", gr("h1/data"), gr("h2/data"))}, 0},
	}},
}

// Grafana posts the groups of one rule evaluation at the same moment, to any
// relay pod. Each group keeps a record of its own, so neither webhook's
// update is lost, and a group that changes an instance as another resolves or
// fires there reads the other's record after its own push.
func TestGroupsOfOneNamePostingAtOnce(t *testing.T) {
	for _, seq := range atOnceSequences {
		t.Run(seq.name, func(t *testing.T) {
			for range 25 {
				testPostingAtOnce(t, state.NewMemoryStore(), seq.steps)
			}
		})
	}
}

// testPostingAtOnce posts each step's webhooks to a handler on store, those of
// one step at the same moment, each reading the store before any writes.
func testPostingAtOnce(t *testing.T, s state.Store, steps []atOnceStep) {
	t.Helper()
	store := &readBarrier{Store: s}
	srv, calls, mu := testutil.MockPushWardServer(t)
	h := handlerWith(t, srv.URL, store)
	for i, step := range steps {
		postAtOnce(t, h, store, "", step.payloads...)
		if _, firing := appsFiring(acktest.Notifications(t, testutil.GetCalls(calls, mu))); firing["X"] != step.want {
			t.Fatalf("step %d: firing %v, want X %d", i+1, firing, step.want)
		}
	}
}

// A record in an unexpected shape, the group's own or another's, reads as
// empty: the webhook goes through and the count stays right.
func TestGroupRecordInAnUnexpectedShape(t *testing.T) {
	labels := groupLabelSets[1].labels
	stateKey := text.SlugHash("grafana", "X", 6)
	for _, raw := range []string{`"x"`, `[1, 2]`, `null`, `{"at": "soon"}`, `{"keys": {"k": {"firing": 5}}}`, `{"keys": {"k": null}, "gone": {"f": -1}}`} {
		t.Run(raw, func(t *testing.T) {
			store := state.NewMemoryStore()
			for _, mount := range []string{"root", "data"} {
				sub := recordSub(`{}:{mountpoint="/` + mount + `"}`)
				if err := store.Set(context.Background(), "grafana", testKey, stateKey, sub, json.RawMessage(raw), time.Hour); err != nil {
					t.Fatal(err)
				}
			}
			testGroupSequence(t, labels, countByHost, store, groupSequences[4].steps)
		})
	}
}

// A group's record keeps at most maxRecordKeys instances and maxRecordAlerts
// alerts, which the relay logs. The instance the push names is among those
// kept.
func TestGroupRecordBounded(t *testing.T) {
	logs := captureLogs(t)
	store := state.NewMemoryStore()
	srv, calls, mu := testutil.MockPushWardServer(t)
	h := handlerWith(t, srv.URL, store)
	var alerts []fa
	for i := range 300 {
		alerts = append(alerts, fire("X", fmt.Sprintf("i%03d", i)))
	}
	if w := postWith(t, h, "", firingWebhookWith(labelSets[1].labels, alerts...)); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	rows, err := store.GetGroup(context.Background(), "grafana", testKey, text.SlugHash("grafana", "X", 6))
	if err != nil {
		t.Fatal(err)
	}
	r := decodeRecords(rows, "", slog.Default())[recordSub("{}:{}")]
	listed := 0
	for _, k := range r.Keys {
		listed += len(k.Firing)
	}
	if len(r.Keys) != maxRecordKeys || listed != maxRecordAlerts || r.Keys[hashID("i000")].Sent == 0 {
		t.Errorf("record holds %d instances and %d alerts, the named one %+v; want %d, %d and i000 recorded",
			len(r.Keys), listed, r.Keys[hashID("i000")], maxRecordKeys, maxRecordAlerts)
	}
	if !strings.Contains(logs.String(), "alert record capped") {
		t.Errorf("cap not logged: %s", logs)
	}
	ns := acktest.Notifications(t, testutil.GetCalls(calls, mu))
	if _, firing := appsFiring(ns); firing["X"] != 1 || ns[0].Metadata["instance"] != "i000" {
		t.Errorf("firing %v, push filed under %q; want X once, under i000", firing, ns[0].Metadata["instance"])
	}
}

// A group that lists more instances firing than its record holds keeps the
// one the apps count as firing in it, ahead of those that only fire, so that
// instance is paired when it resolves.
func TestGroupRecordKeepsWhatTheAppsCountFiring(t *testing.T) {
	srv, calls, mu := testutil.MockPushWardServer(t)
	h := handlerAt(t, srv.URL)
	var alerts []fa
	for i := range 300 {
		alerts = append(alerts, fire("X", fmt.Sprintf("i%03d", i)))
	}
	for i, want := range []string{"i000", "i001"} {
		if w := postWith(t, h, "", firingWebhookWith(labelSets[1].labels, alerts...)); w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
		ns := acktest.Notifications(t, testutil.GetCalls(calls, mu))
		if _, firing := appsFiring(ns); firing["X"] != 1 {
			t.Errorf("step %d: firing %v, want X once", i+1, firing)
		}
		if named := ns[i].Metadata["instance"]; named != want {
			t.Errorf("step %d: push filed under %q, want %q", i+1, named, want)
		}
		alerts[0] = resolve("X", "i000")
	}
}

// When the cap on notifications without a push stops the one that would show
// an instance as Firing again, the log says the instance is left resolved.
func TestPairingRowsCapLogsWhichWayACountIsLeft(t *testing.T) {
	logs := captureLogs(t)
	srv, calls, mu := testutil.MockPushWardServer(t)
	mem := state.NewMemoryStore()
	stateKey := text.SlugHash("grafana", "X", 6)
	// The second read, after the rows, finds another group firing on i05.
	store := &groupReads{Store: mem, before: map[int]func(){2: func() {
		other := groupRecord{At: stamp(), Keys: map[string]keyRecord{hashID("i05"): {Firing: []string{hashID("X-i05-other")}}}}
		raw, err := json.Marshal(other)
		if err != nil {
			t.Fatal(err)
		}
		if err := mem.Set(context.Background(), "grafana", testKey, stateKey, recordSub("other"), raw, time.Hour); err != nil {
			t.Fatal(err)
		}
	}}}
	h := &Handler{clients: client.NewPool(srv.URL, nil), config: testConfig(), store: store}
	own := &groupRecord{At: stamp(), Keys: map[string]keyRecord{}}
	g := &alertGroup{alertname: "X"}
	for i := range maxPairingRows {
		inst := fmt.Sprintf("i%02d", i)
		own.Keys[hashID(inst)] = keyRecord{Sent: stamp(), Open: true}
		g.resolved = append(g.resolved, alert{Status: "resolved", Labels: map[string]string{"alertname": "X", "instance": inst}, Fingerprint: "X-" + inst})
	}
	rs := &nameRecords{stateKey: stateKey, sub: recordSub("g"), all: records{recordSub("g"): own}}
	h.sendPairingRows(context.Background(), h.clients.Get(testKey), slog.Default(), testKey, rs, g, instanceKeysOf(g), nil, nil, false)

	if n := len(acktest.Notifications(t, testutil.GetCalls(calls, mu))); n != maxPairingRows {
		t.Errorf("%d notifications, want %d", n, maxPairingRows)
	}
	if !strings.Contains(logs.String(), "pairing rows capped, instances left resolved in the apps") {
		t.Errorf("cap not logged as leaving an instance resolved: %s", logs)
	}
	if strings.Contains(logs.String(), "left firing") {
		t.Errorf("cap logged as leaving an instance firing: %s", logs)
	}
}

// groupReads runs before[n] ahead of the n-th GetGroup.
type groupReads struct {
	state.Store
	n      int
	before map[int]func()
}

func (s *groupReads) GetGroup(ctx context.Context, provider, userKey, key string) (map[string]json.RawMessage, error) {
	s.n++
	if f := s.before[s.n]; f != nil {
		f()
	}
	return s.Store.GetGroup(ctx, provider, userKey, key)
}

// captureLogs sends the default logger's output to a buffer for the test.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

// The alerts a group reported resolved that an older record still lists
// firing are kept for at most maxRecordAlerts of them, the newest, which the
// relay logs.
func TestGroupRecordGoneBounded(t *testing.T) {
	logs := captureLogs(t)
	old := &groupRecord{At: stamp(), Keys: map[string]keyRecord{}}
	g := &alertGroup{alertname: "X"}
	for i := range 300 {
		a := alert{Status: "resolved", Labels: map[string]string{"alertname": "X", "instance": fmt.Sprintf("i%03d", i)}, Fingerprint: fmt.Sprintf("f%03d", i)}
		old.Keys[hashID(a.Labels["instance"])] = keyRecord{Firing: []string{hashID(a.Fingerprint)}}
		g.resolved = append(g.resolved, a)
	}
	rs := &nameRecords{stateKey: "x", sub: recordSub("new"), all: records{recordSub("old"): old}}
	rs.next(g, instanceKeysOf(g), nil, slog.Default())
	if n := len(rs.all[rs.sub].Gone); n != maxRecordAlerts {
		t.Errorf("%d alerts kept as resolved, want %d", n, maxRecordAlerts)
	}
	if !strings.Contains(logs.String(), "alert record capped") {
		t.Errorf("cap not logged: %s", logs)
	}
}
