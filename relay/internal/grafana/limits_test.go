package grafana

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	neturl "net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mac-lucky/pushward-integrations/relay/internal/ack/acktest"
	"github.com/mac-lucky/pushward-integrations/relay/internal/client"
	"github.com/mac-lucky/pushward-integrations/relay/internal/state"
	"github.com/mac-lucky/pushward-integrations/shared/pushward"
	"github.com/mac-lucky/pushward-integrations/shared/testutil"
	"github.com/mac-lucky/pushward-integrations/shared/text"
)

// groupReadCount counts the GetGroup calls of a webhook and the most rows one
// of them returned.
type groupReadCount struct {
	state.Store
	mu          sync.Mutex
	reads, most int
}

func (s *groupReadCount) GetGroup(ctx context.Context, provider, userKey, key string) (map[string]json.RawMessage, error) {
	rows, err := s.Store.GetGroup(ctx, provider, userKey, key)
	s.mu.Lock()
	s.reads++
	s.most = max(s.most, len(rows))
	s.mu.Unlock()
	return rows, err
}

// take returns the counts since the last take and starts them over.
func (s *groupReadCount) take() (reads, most int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	reads, most = s.reads, s.most
	s.reads, s.most = 0, 0
	return reads, most
}

// recordRows counts the group records the store holds for alertname.
func recordRows(t *testing.T, store state.Store, alertname string) int {
	t.Helper()
	rows, err := store.GetGroup(context.Background(), "grafana", testKey, text.SlugHash("grafana", alertname, 6))
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for sub := range rows {
		if strings.HasPrefix(sub, recordSubPrefix) {
			n++
		}
	}
	return n
}

// ownGroup is the webhook of a group of one alert, keyed by its instance, as
// a policy grouped by instance sends.
func ownGroup(a fa) string {
	return strings.Replace(firingWebhook(a), `"{}:{}"`, `"`+a.instance+`"`, 1)
}

const recordsFull = "alert records full"

// An alert name keeps records for at most maxNameRecords groups, so a webhook
// reads and decodes at most that many. A group that posts while the name
// holds that many gets none: its push goes out as it would on an empty store,
// it pairs nothing, and the relay logs that once per webhook.
func TestAlertNameRecordsCapped(t *testing.T) {
	const capped = 64 // the README names it
	if maxNameRecords != capped {
		t.Fatalf("maxNameRecords = %d, the README says %d", maxNameRecords, capped)
	}
	logs := captureLogs(t)
	store := &groupReadCount{Store: state.NewMemoryStore()}
	srv, calls, mu := testutil.MockPushWardServer(t)
	h := handlerWith(t, srv.URL, store)
	n := maxNameRecords + 5
	for _, status := range []string{"firing", "resolved"} {
		for i := range n {
			a := fa{"X", fmt.Sprintf("i%03d", i), status}
			before := len(acktest.Notifications(t, testutil.GetCalls(calls, mu)))
			full := strings.Count(logs.String(), recordsFull)
			store.take()
			if w := postWith(t, h, "", ownGroup(a)); w.Code != http.StatusOK {
				t.Fatalf("%s %s: %d %s", a.instance, status, w.Code, w.Body.String())
			}
			reads, most := store.take()
			ns := acktest.Notifications(t, testutil.GetCalls(calls, mu))
			if len(ns) != before+1 {
				t.Fatalf("%s %s: %d notifications, want its push alone", a.instance, status, len(ns)-before)
			}
			// The push is what the same webhook sends with no other group
			// recorded.
			alone, aloneCalls, aloneMu := testutil.MockPushWardServer(t)
			if w := postWith(t, handlerAt(t, alone.URL), "", ownGroup(a)); w.Code != http.StatusOK {
				t.Fatalf("%d %s", w.Code, w.Body.String())
			}
			assertSameRequest(t, ns[before], acktest.Notifications(t, testutil.GetCalls(aloneCalls, aloneMu))[0])
			if reads > 3 || most > maxNameRecords+1 {
				t.Errorf("%s %s: %d reads, the largest %d rows; want at most 3 of the records and the last push",
					a.instance, status, reads, most)
			}
			if got := recordRows(t, store, "X"); got > maxNameRecords {
				t.Errorf("%s %s: %d group records", a.instance, status, got)
			}
			want := 0
			if status == "firing" && i >= maxNameRecords {
				want = 1
			}
			if got := strings.Count(logs.String(), recordsFull) - full; got != want {
				t.Errorf("%s %s: logged full %d times, want %d", a.instance, status, got, want)
			}
		}
	}
	// Each group's resolved push replaces its firing one.
	if _, firing := appsFiring(acktest.Notifications(t, testutil.GetCalls(calls, mu))); firing["X"] != 0 {
		t.Errorf("firing %v after everything resolved", firing)
	}
}

// A name that already holds more records than the cap, which only groups
// posting their first webhooks at the same moment leave, is read with the
// group's own record and at most maxNameRecords in all.
func TestAlertNameOverTheCapDecodesTheCap(t *testing.T) {
	ctx := context.Background()
	stateKey := text.SlugHash("grafana", "X", 6)
	mem := state.NewMemoryStore()
	for i := range 2 * maxNameRecords {
		r := groupRecord{At: stamp(), Keys: map[string]keyRecord{
			hashID(fmt.Sprintf("h%03d", i)): {Firing: []string{hashID(fmt.Sprintf("f%03d", i))}},
		}}
		raw, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if err := mem.Set(ctx, "grafana", testKey, stateKey, recordSub(fmt.Sprintf("g%03d", i)), raw, time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	srv, calls, mu := testutil.MockPushWardServer(t)
	h := &Handler{clients: client.NewPool(srv.URL, nil), config: testConfig(), store: mem}
	// The last by sub key, so the cap does not keep it for its place.
	own := ""
	for i := range 2 * maxNameRecords {
		own = max(own, recordSub(fmt.Sprintf("g%03d", i)))
	}

	_, recs, _ := h.loadLast(ctx, testKey, stateKey, own, slog.Default())
	if recs == nil {
		t.Fatal("the group's own record not read")
	}
	if len(recs.all) != maxNameRecords || recs.all[own] == nil || len(recs.all[own].Keys) != 1 {
		t.Fatalf("read %d records, want %d with the group's own", len(recs.all), maxNameRecords)
	}
	built := &groupRecord{At: stamp()}
	recs.all[own] = built
	h.reread(ctx, testKey, recs, slog.Default())
	if len(recs.all) != maxNameRecords || recs.all[own] != built {
		t.Errorf("read again %d records, want %d with the group's own as built", len(recs.all), maxNameRecords)
	}

	logs := captureLogs(t)
	if w := postWith(t, handlerWith(t, srv.URL, mem), "", ownGroup(fire("X", "new"))); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if ns := acktest.Notifications(t, testutil.GetCalls(calls, mu)); len(ns) != 1 || ns[0].Metadata["instance"] != "new" {
		t.Errorf("notifications = %+v, want the new group's push", ns)
	}
	if got := recordRows(t, mem, "X"); got != 2*maxNameRecords {
		t.Errorf("%d group records, want the new group left without one", got)
	}
	if got := strings.Count(logs.String(), recordsFull); got != 1 {
		t.Errorf("logged full %d times, want once: %s", got, logs)
	}
}

// recordWrites runs before[n] ahead of the n-th write of a group record and
// after[n] once it landed, and while read is set sends on it after each
// GetGroup.
type recordWrites struct {
	state.Store
	mu     sync.Mutex
	n      int
	before map[int]func()
	after  map[int]func()
	read   chan struct{}
}

func (s *recordWrites) Set(ctx context.Context, provider, userKey, key, subKey string, value json.RawMessage, ttl time.Duration) error {
	if !strings.HasPrefix(subKey, recordSubPrefix) {
		return s.Store.Set(ctx, provider, userKey, key, subKey, value, ttl)
	}
	s.mu.Lock()
	s.n++
	before, after := s.before[s.n], s.after[s.n]
	s.mu.Unlock()
	if before != nil {
		before()
	}
	err := s.Store.Set(ctx, provider, userKey, key, subKey, value, ttl)
	if after != nil {
		after()
	}
	return err
}

func (s *recordWrites) GetGroup(ctx context.Context, provider, userKey, key string) (map[string]json.RawMessage, error) {
	rows, err := s.Store.GetGroup(ctx, provider, userKey, key)
	s.mu.Lock()
	read := s.read
	s.mu.Unlock()
	if read != nil {
		read <- struct{}{}
	}
	return rows, err
}

func (s *recordWrites) setRead(c chan struct{}) {
	s.mu.Lock()
	s.read = c
	s.mu.Unlock()
}

// Grafana delivers a group's webhook twice (a retry after it stopped waiting,
// or an HA peer) while the first delivery sends its pairing rows. The second
// is a repeat and sends nothing, and whether it reads the group's record
// before the first one's last write of it, while that write lands or after,
// the instance the first one's push named stays recorded, so it is paired
// when it resolves.
func TestDuplicateDeliveryKeepsWhatThePairingRecorded(t *testing.T) {
	w1 := firingWebhook(fire("X", "a"), fire("X", "b"))
	w2 := firingWebhook(resolve("X", "a"), fire("X", "b"), fire("X", "c"))
	steps := []string{w1, w2, firingWebhook(resolve("X", "b"), fire("X", "c")), firingWebhook(resolve("X", "c"))}
	for _, moment := range []string{"before", "during", "after"} {
		t.Run(moment, func(t *testing.T) {
			// The first two webhooks write the record before their push and
			// after their rows, so w2's last write is the fourth.
			store := &recordWrites{Store: state.NewMemoryStore(), before: map[int]func(){}, after: map[int]func(){}}
			srv, calls, mu := testutil.MockPushWardServer(t)
			h := handlerWith(t, srv.URL, store)
			post := func(payload string) {
				if w := postWith(t, h, "", payload); w.Code != http.StatusOK {
					t.Errorf("%d %s", w.Code, w.Body.String())
				}
			}
			duplicate := func() { post(w2) }
			switch moment {
			case "before":
				store.before[4] = duplicate
			case "during":
				// The duplicate reads before w2's last write lands, and its
				// own write, if it makes one, waits for it.
				read, landed, done := make(chan struct{}, 1), make(chan struct{}), make(chan struct{})
				store.before[4] = func() {
					store.setRead(read)
					go func() {
						defer close(done)
						duplicate()
					}()
					<-read
					store.setRead(nil)
				}
				store.before[5] = func() { <-landed }
				store.after[4] = func() {
					close(landed)
					<-done
				}
			case "after":
				store.after[4] = duplicate
			}
			for _, p := range steps {
				post(p)
			}
			ns := acktest.Notifications(t, testutil.GetCalls(calls, mu))
			pushes := 0
			for _, n := range ns {
				if isPush(n) {
					pushes++
				}
			}
			if pushes != len(steps) {
				t.Errorf("%d pushes, want one per webhook and none for the duplicate", pushes)
			}
			if _, firing := appsFiring(ns); firing["X"] != 0 {
				t.Errorf("firing %v after everything resolved", firing)
			}
			if open := recordedOpen(t, store, "X"); len(open) > 0 {
				t.Errorf("recorded as firing in the apps after every alert resolved: %v", open)
			}
		})
	}
}

// A push that fails leaves its group's record as one no webhook is pairing,
// so a repeat that follows before Grafana's retry builds it again from what it
// lists. Here the group flaps back to what it pushed last, and the other
// group's resolve on the same host is then followed by the row that shows it
// firing again, as the first group still fires there.
func TestFailedPushLeavesItsRecordToARepeat(t *testing.T) {
	labels := groupLabelSets[0].labels
	store := state.NewMemoryStore()
	srv, calls, mu := testutil.MockPushWardServer(t)
	h := handlerWith(t, srv.URL, store)
	refused := handlerWith(t, refusingServer(t, srv.URL, isPush).URL, store)
	for i, step := range []struct {
		h      http.Handler
		mount  string
		alerts []ga
		ok     bool
		want   int
	}{
		{h, "data", []ga{gf("a/data")}, true, 1},
		{h, "root", []ga{gf("a/root"), gf("b/root")}, true, 1},
		{refused, "root", []ga{gr("a/root"), gf("b/root")}, false, 1},
		// The last push of X again: a repeat, which sends nothing.
		{h, "root", []ga{gf("a/root"), gf("b/root")}, true, 1},
		{h, "data", []ga{gr("a/data")}, true, 1},
		{h, "root", []ga{gr("a/root"), gr("b/root")}, true, 0},
	} {
		if w := postWith(t, step.h, "", groupWebhook(labels, step.mount, step.alerts...)); (w.Code == http.StatusOK) != step.ok {
			t.Fatalf("step %d: %d %s", i+1, w.Code, w.Body.String())
		}
		if _, firing := appsFiring(acktest.Notifications(t, testutil.GetCalls(calls, mu))); firing["X"] != step.want {
			t.Errorf("step %d: apps count X firing %d times, want %d (%v)", i+1, firing["X"], step.want, firing)
		}
	}
	if open := recordedOpen(t, store, "X"); len(open) > 0 {
		t.Errorf("recorded as firing in the apps after every alert resolved: %v", open)
	}
}

// rowsAnswering stands in front of the mock server at url and answers status
// to every notification without a push, counting them in rows. Everything
// else reaches the mock server.
func rowsAnswering(t *testing.T, url string, status int, rows *atomic.Int32) *httptest.Server {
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
			if json.Unmarshal(body, &n) == nil && !isPush(n) {
				rows.Add(1)
				http.Error(w, fmt.Sprintf(`{"status": %d}`, status), status)
				return
			}
			r.Body = io.NopCloser(strings.NewReader(string(body)))
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// pushesTaking stands in front of the server at url and passes each push on
// d late. Everything else reaches the server at once.
func pushesTaking(t *testing.T, url string, d time.Duration) *httptest.Server {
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
			if json.Unmarshal(body, &n) == nil && isPush(n) {
				time.Sleep(d)
			}
			r.Body = io.NopCloser(strings.NewReader(string(body)))
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A pairing row that keeps failing, which the client retries with backoff,
// stops pairingWithin after the webhook arrived, not after the pushes, so
// Grafana gets its answer before the server's WriteTimeout though a push
// took long to go through. The row cut off is logged.
func TestPairingRowRetriesStopInTime(t *testing.T) {
	prev := pairingWithin
	pairingWithin = 2500 * time.Millisecond
	t.Cleanup(func() { pairingWithin = prev })
	const pushTakes = 2 * time.Second
	store := state.NewMemoryStore()
	srv, calls, mu := testutil.MockPushWardServer(t)
	if w := postWith(t, handlerWith(t, srv.URL, store), "", firingWebhook(fire("X", "a"), fire("X", "b"))); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	var rows atomic.Int32
	h := handlerWith(t, rowsAnswering(t, pushesTaking(t, srv.URL, pushTakes).URL, http.StatusServiceUnavailable, &rows).URL, store)
	logs := captureLogs(t)
	start := time.Now()
	w := postWith(t, h, "", firingWebhook(resolve("X", "a"), fire("X", "b")))
	took := time.Since(start)
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	// Without the bound the client's backoff alone takes 7.5s or more, and
	// with one counted from the end of the push the answer comes pushTakes
	// later than with one counted from the webhook's arrival.
	if took > pairingWithin+pushTakes/2 {
		t.Errorf("answered after %s, want about %s", took, pairingWithin)
	}
	if rows.Load() == 0 {
		t.Error("a's row was never tried")
	}
	if ns := acktest.Notifications(t, testutil.GetCalls(calls, mu)); len(ns) != 2 || !isPush(ns[1]) {
		t.Errorf("notifications = %+v, want both pushes", ns)
	}
	if out := logs.String(); !strings.Contains(out, "failed to send pairing row") || !strings.Contains(out, context.DeadlineExceeded.Error()) {
		t.Errorf("row cut off not logged: %s", out)
	}
}

// slowRecordWrites holds each write of a group record made under a deadline,
// as the writes after the pairing rows are, until that deadline passes: a
// store too slow to take them.
type slowRecordWrites struct{ state.Store }

func (s slowRecordWrites) Set(ctx context.Context, provider, userKey, key, subKey string, value json.RawMessage, ttl time.Duration) error {
	if _, ok := ctx.Deadline(); ok && strings.HasPrefix(subKey, recordSubPrefix) {
		<-ctx.Done()
		return ctx.Err()
	}
	return s.Store.Set(ctx, provider, userKey, key, subKey, value, ttl)
}

// The record writes after the pairing rows share one bound, counted from the
// webhook's arrival, so a row that keeps failing followed by a store too slow
// to take the record of each alert name still leaves Grafana its answer
// before the server's WriteTimeout. The writes cut off are logged.
func TestRecordWritesAfterTheRowsStopInTime(t *testing.T) {
	prevRows, prevRecords := pairingWithin, recordsWithin
	pairingWithin, recordsWithin = 2500*time.Millisecond, 3*time.Second
	t.Cleanup(func() { pairingWithin, recordsWithin = prevRows, prevRecords })
	const pushTakes = 700 * time.Millisecond
	store := state.NewMemoryStore()
	srv, calls, mu := testutil.MockPushWardServer(t)
	fired := firingWebhook(fire("X", "a"), fire("X", "b"), fire("Y", "c"), fire("Y", "d"), fire("Z", "e"), fire("Z", "f"))
	if w := postWith(t, handlerWith(t, srv.URL, store), "", fired); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	var rows atomic.Int32
	h := handlerWith(t, rowsAnswering(t, pushesTaking(t, srv.URL, pushTakes).URL, http.StatusServiceUnavailable, &rows).URL, slowRecordWrites{store})
	logs := captureLogs(t)
	start := time.Now()
	// Each name's push names its firing instance, and a, c and e need a row.
	w := postWith(t, h, "", firingWebhook(resolve("X", "a"), fire("X", "b"), resolve("Y", "c"), fire("Y", "d"), resolve("Z", "e"), fire("Z", "f")))
	took := time.Since(start)
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	// Without the shared bound each of the three writes waits out a bound of
	// its own, 5s, and with one counted from the end of the pushes the
	// answer comes their 2.1s later.
	if took > recordsWithin+time.Second {
		t.Errorf("answered after %s, want about %s", took, recordsWithin)
	}
	if n := rows.Load(); n == 0 {
		t.Error("a's row was never tried")
	}
	if ns := acktest.Notifications(t, testutil.GetCalls(calls, mu)); len(ns) != 6 {
		t.Errorf("%d notifications, want the three pushes of each webhook", len(ns))
	}
	if n := strings.Count(logs.String(), "failed to store alert record"); n != 3 {
		t.Errorf("%d record writes cut off logged, want 3: %s", n, logs)
	}
}

// A webhook whose push alone took longer than recordsWithin still writes its
// record after it, as one no webhook is pairing and with the instance its
// push named, so the next change of the group pairs that instance.
func TestRecordWrittenAfterALatePush(t *testing.T) {
	prevRows, prevRecords := pairingWithin, recordsWithin
	pairingWithin, recordsWithin = 300*time.Millisecond, 500*time.Millisecond
	t.Cleanup(func() { pairingWithin, recordsWithin = prevRows, prevRecords })
	store := ctxStore{state.NewMemoryStore()}
	srv, _, _ := testutil.MockPushWardServer(t)
	h := handlerWith(t, pushesTaking(t, srv.URL, 700*time.Millisecond).URL, store)
	if w := postWith(t, h, "", firingWebhook(fire("X", "a"), fire("X", "b"))); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	rows, err := store.GetGroup(context.Background(), "grafana", testKey, text.SlugHash("grafana", "X", 6))
	if err != nil {
		t.Fatal(err)
	}
	rs := decodeRecords(rows, "", slog.Default())
	if len(rs) != 1 {
		t.Fatalf("%d records, want the group's", len(rs))
	}
	for _, r := range rs {
		if r.Pending || r.Keys[hashID("a")].Sent == 0 || !r.Keys[hashID("a")].Open {
			t.Errorf("record = %+v, want it written after the push with a filed as firing", r)
		}
	}
}

// Once a pairing row is refused, as the server refuses a send over the
// account's quota, the webhook tries none of the rows after it, those of its
// other alert names included, and logs once how many it left and that their
// instances stay counted as firing.
func TestPairingRowsStopAfterARefusal(t *testing.T) {
	store := state.NewMemoryStore()
	srv, calls, mu := testutil.MockPushWardServer(t)
	h := handlerWith(t, srv.URL, store)
	var resolved []fa
	for _, a := range []fa{
		fire("X", "i0"), fire("X", "i1"), fire("X", "i2"), fire("X", "i3"), fire("X", "i4"),
		fire("Y", "j0"), fire("Y", "j1"), fire("Y", "j2"),
	} {
		if w := postWith(t, h, "", ownGroup(a)); w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
		resolved = append(resolved, resolve(a.name, a.instance))
	}
	before := len(acktest.Notifications(t, testutil.GetCalls(calls, mu)))
	var rows atomic.Int32
	refused := handlerWith(t, rowsAnswering(t, srv.URL, http.StatusForbidden, &rows).URL, store)
	logs := captureLogs(t)
	// Each name's push names one instance, and the other four of X and two
	// of Y need a row.
	if w := postWith(t, refused, "", firingWebhook(resolved...)); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	ns := acktest.Notifications(t, testutil.GetCalls(calls, mu))[before:]
	if len(ns) != 2 || !isPush(ns[0]) || ns[0].Title != "X" || !isPush(ns[1]) || ns[1].Title != "Y" {
		t.Fatalf("notifications = %+v, want the pushes of X and Y", ns)
	}
	if n := rows.Load(); n != 1 {
		t.Errorf("%d rows tried, want the first one alone", n)
	}
	out := logs.String()
	if strings.Count(out, "pairing rows dropped after a failed one") != 1 ||
		!strings.Contains(out, "rows=5") || !strings.Contains(out, "instances_left_firing=5") || !strings.Contains(out, "instances_left_resolved=0") {
		t.Errorf("rows left not logged once as 5 left firing: %s", out)
	}
}
