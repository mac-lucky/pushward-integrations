package healthwidget

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/mac-lucky/pushward-integrations/relay/internal/client"
	"github.com/mac-lucky/pushward-integrations/relay/internal/overrides"
	"github.com/mac-lucky/pushward-integrations/relay/internal/state"
	"github.com/mac-lucky/pushward-integrations/shared/pushward"
	"github.com/mac-lucky/pushward-integrations/shared/testutil"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func withQuery(t *testing.T, raw string) context.Context {
	t.Helper()
	q, _ := url.ParseQuery(raw)
	ov, err := overrides.Parse(q)
	if err != nil {
		t.Fatal(err)
	}
	return context.WithValue(context.Background(), overrides.ContextKey(), ov)
}

// seed stores a check as an earlier webhook would have, heard at.
func seed(t *testing.T, store state.Store, slug, key, label, severity string, at time.Time) {
	t.Helper()
	data, _ := json.Marshal(record{Source: "Gatus", Label: label, Severity: severity, At: at})
	if err := store.Set(context.Background(), storeProvider, "hlk_test", slug, key, data, checkTTL); err != nil {
		t.Fatal(err)
	}
}

func TestUpdateWithoutWidgetParamDoesNothing(t *testing.T) {
	srv, calls, mu := testutil.MockPushWardServer(t)
	Update(withQuery(t, ""), state.NewMemoryStore(), client.NewPool(srv.URL, nil), "hlk_test", quiet,
		Check{Source: "Gatus", ID: "web", Label: "web", Severity: pushward.SeverityCritical})
	if n := len(testutil.GetCalls(calls, mu)); n != 0 {
		t.Fatalf("got %d calls, want none", n)
	}
}

func TestUpdateKeepsOneCheckPerServiceWorstFirst(t *testing.T) {
	srv, _, _ := testutil.MockPushWardServer(t)
	store, pool := state.NewMemoryStore(), client.NewPool(srv.URL, nil)
	ctx := withQuery(t, "widget=health")
	for _, c := range []Check{
		{Source: "Uptime Kuma", ID: "1", Label: "web", Severity: pushward.SeverityCritical},
		{Source: "Uptime Kuma", ID: "2", Label: "db", Severity: pushward.SeveritySuccess},
		{Source: "Uptime Kuma", ID: "3", Label: "  ", Severity: pushward.SeverityWarning},
		{Source: "Uptime Kuma", ID: "1", Label: "web", Severity: pushward.SeveritySuccess},
	} {
		Update(ctx, store, pool, "hlk_test", quiet, c)
	}
	w := testutil.StoredWidget(t, srv, "health")
	want := []pushward.WidgetCheck{
		{Label: "3", Severity: pushward.SeverityWarning},
		{Label: "db", Severity: pushward.SeveritySuccess},
		{Label: "web", Severity: pushward.SeveritySuccess},
	}
	c := w.Content
	if w.Name != "Uptime Kuma" || c.Template != pushward.WidgetTemplateStatus || !slices.Equal(c.Checks, want) {
		t.Errorf("widget = %q %s %+v, want Uptime Kuma, status, %+v", w.Name, c.Template, c.Checks, want)
	}
	if c.Severity != pushward.SeverityWarning || c.Label != "2 of 3 OK" || c.Subtitle != "3" || w.StaleAfter != 0 {
		t.Errorf("severity, label, subtitle, stale_after = %q, %q, %q, %v", c.Severity, c.Label, c.Subtitle, w.StaleAfter)
	}

	// A second provider on the same slug adds to the widget, which is then
	// named for neither.
	Update(ctx, store, pool, "hlk_test", quiet, Check{Source: "ArgoCD", ID: "shop", Label: "shop", Severity: pushward.SeverityCritical})
	w = testutil.StoredWidget(t, srv, "health")
	if w.Name != mixedName || len(w.Content.Checks) != 4 || w.Content.Checks[0].Label != "shop" || w.Content.Subtitle != "shop, 3" {
		t.Errorf("mixed widget = %q %+v subtitle %q", w.Name, w.Content.Checks, w.Content.Subtitle)
	}
}

// The widget is created once and PATCHed from then on: the server pushes a
// PATCH to the devices, while a re-POST only stores. A recovery clears the
// subtitle, which a PATCH leaving the key out would keep.
func TestUpdatePatchesOnceCreated(t *testing.T) {
	srv, calls, mu := testutil.MockPushWardServer(t)
	store, pool := state.NewMemoryStore(), client.NewPool(srv.URL, nil)
	ctx := withQuery(t, "widget=health")
	for _, sev := range []string{pushward.SeveritySuccess, pushward.SeverityCritical, pushward.SeveritySuccess} {
		Update(ctx, store, pool, "hlk_test", quiet, Check{Source: "Uptime Kuma", ID: "1", Label: "web", Severity: sev})
	}
	got := testutil.GetCalls(calls, mu)
	posts, patches := testutil.CallsTo(got, http.MethodPost, "/widgets"), testutil.CallsTo(got, http.MethodPatch, "/widgets/health")
	if len(posts) != 1 || len(patches) != 3 {
		t.Fatalf("POSTs, PATCHes = %d, %d, want 1 (after the first PATCH's 404) and 3", len(posts), len(patches))
	}
	var down pushward.UpdateWidgetRequest
	testutil.UnmarshalBody(t, patches[1].Body, &down)
	if down.Content == nil || down.Content.Severity != pushward.SeverityCritical || down.Content.Subtitle != "web" {
		t.Errorf("DOWN patch = %s, want critical with web as the subtitle", patches[1].Body)
	}
	c := testutil.StoredWidget(t, srv, "health").Content
	if c.Severity != pushward.SeveritySuccess || c.Label != "1 of 1 OK" || c.Subtitle != "" {
		t.Errorf("after the recovery = %q, %q, subtitle %q, want success, 1 of 1 OK and no subtitle", c.Severity, c.Label, c.Subtitle)
	}
}

// racingStore lets another webhook run to the end between one update's read
// of the group and its write, so the stale write lands last.
type racingStore struct {
	state.Store
	race func()
}

func (s *racingStore) GetGroup(ctx context.Context, provider, userKey, key string) (map[string]json.RawMessage, error) {
	group, err := s.Store.GetGroup(ctx, provider, userKey, key)
	if race := s.race; race != nil {
		s.race = nil
		race()
	}
	return group, err
}

// Two monitors go down at once. The update that read the group first writes
// last, from a read that misses the other monitor's DOWN; it reads again
// after its write, sees the change and writes again.
func TestUpdateConcurrentWritesConverge(t *testing.T) {
	srv, _, _ := testutil.MockPushWardServer(t)
	mem := state.NewMemoryStore()
	pool := client.NewPool(srv.URL, nil)
	ctx := withQuery(t, "widget=health")
	for _, id := range []string{"m1", "m2"} {
		Update(ctx, mem, pool, "hlk_test", quiet, Check{Source: "Uptime Kuma", ID: id, Label: id, Severity: pushward.SeveritySuccess})
	}
	store := &racingStore{Store: mem}
	store.race = func() {
		Update(ctx, store, pool, "hlk_test", quiet, Check{Source: "Uptime Kuma", ID: "m2", Label: "m2", Severity: pushward.SeverityCritical})
	}
	Update(ctx, store, pool, "hlk_test", quiet, Check{Source: "Uptime Kuma", ID: "m1", Label: "m1", Severity: pushward.SeverityCritical})
	c := testutil.StoredWidget(t, srv, "health").Content
	want := []pushward.WidgetCheck{{Label: "m1", Severity: pushward.SeverityCritical}, {Label: "m2", Severity: pushward.SeverityCritical}}
	if !slices.Equal(c.Checks, want) || c.Label != "0 of 2 OK" || c.Subtitle != "m1, m2" {
		t.Errorf("widget = %+v, %q, %q, want both down", c.Checks, c.Label, c.Subtitle)
	}
}

func TestUpdateCapsAtTwentyKeepingTheDown(t *testing.T) {
	srv, _, _ := testutil.MockPushWardServer(t)
	store, pool := state.NewMemoryStore(), client.NewPool(srv.URL, nil)
	ctx := withQuery(t, "widget=health")
	for i := range 25 {
		sev := pushward.SeveritySuccess
		if i%10 == 9 {
			sev = pushward.SeverityCritical
		}
		Update(ctx, store, pool, "hlk_test", quiet, Check{Source: "Gatus", ID: fmt.Sprint(i), Label: fmt.Sprintf("svc-%02d", i), Severity: sev})
	}
	c := testutil.StoredWidget(t, srv, "health").Content
	if len(c.Checks) != pushward.MaxWidgetChecks || c.Checks[0].Label != "svc-09" || c.Checks[1].Label != "svc-19" {
		t.Fatalf("checks = %+v, want 20 with the two down ones first", c.Checks)
	}
	if c.Label != "23 of 25 OK" || c.Severity != pushward.SeverityCritical {
		t.Errorf("label, severity = %q, %q, want the summary over all 25", c.Label, c.Severity)
	}
}

// Past maxStored the store drops the healthy check heard from longest ago,
// and a down one stays however old it is.
func TestUpdateCapsTheStoredChecks(t *testing.T) {
	srv, _, _ := testutil.MockPushWardServer(t)
	store, pool := state.NewMemoryStore(), client.NewPool(srv.URL, nil)
	ctx := withQuery(t, "widget=health")
	newest := Check{Source: "Gatus", ID: "new", Label: "new", Severity: pushward.SeveritySuccess}
	Update(ctx, store, pool, "hlk_test", quiet, newest) // the widget exists from here on
	base := time.Now().Add(-time.Hour)
	seed(t, store, "health", "Gatus:down", "down", pushward.SeverityCritical, base.Add(-time.Hour))
	for i := range maxStored - 1 {
		seed(t, store, "health", fmt.Sprintf("Gatus:%03d", i), fmt.Sprintf("app-%03d", i), pushward.SeveritySuccess, base.Add(time.Duration(i)*time.Second))
	}
	Update(ctx, store, pool, "hlk_test", quiet, newest)
	group, err := store.GetGroup(context.Background(), storeProvider, "hlk_test", "health")
	if err != nil {
		t.Fatal(err)
	}
	_, oldest := group["Gatus:000"]
	_, second := group["Gatus:001"]
	_, down := group["Gatus:down"]
	if len(group) != maxStored || oldest || !second || !down {
		t.Errorf("stored = %d, oldest healthy kept %v, next kept %v, down kept %v; want %d, false, true, true", len(group), oldest, second, down, maxStored)
	}
	if c := testutil.StoredWidget(t, srv, "health").Content; c.Label != fmt.Sprintf("%d of %d OK", maxStored-1, maxStored) {
		t.Errorf("label = %q", c.Label)
	}
}

// A widget the server no longer has (deleted in the app) starts over from the
// checks heard in the last minute, which clears a mark nothing will update:
// a monitor deleted while down.
func TestUpdateRestartsADeletedWidget(t *testing.T) {
	srv, calls, mu := testutil.MockPushWardServer(t)
	store, pool := state.NewMemoryStore(), client.NewPool(srv.URL, nil)
	seed(t, store, "health", "Gatus:gone", "gone", pushward.SeverityCritical, time.Now().Add(-48*time.Hour))
	seed(t, store, "health", "Gatus:burst", "burst", pushward.SeverityWarning, time.Now().Add(-10*time.Second))
	Update(withQuery(t, "widget=health"), store, pool, "hlk_test", quiet, Check{Source: "Gatus", ID: "web", Label: "web", Severity: pushward.SeveritySuccess})

	if n := len(testutil.CallsTo(testutil.GetCalls(calls, mu), http.MethodPost, "/widgets")); n != 1 {
		t.Fatalf("POSTs = %d, want 1", n)
	}
	want := []pushward.WidgetCheck{{Label: "burst", Severity: pushward.SeverityWarning}, {Label: "web", Severity: pushward.SeveritySuccess}}
	if c := testutil.StoredWidget(t, srv, "health").Content; !slices.Equal(c.Checks, want) || c.Subtitle != "burst" {
		t.Errorf("widget = %+v, %q, want %+v", c.Checks, c.Subtitle, want)
	}
	if ok, _ := store.Exists(context.Background(), storeProvider, "hlk_test", "health", "Gatus:gone"); ok {
		t.Error("the old check is still stored")
	}
}

// A key without the widgets scope gets a 403: logged and dropped, and the
// tenant's breaker, which opens on a single fault here, stays closed.
func TestUpdateForbiddenLeavesTheBreakerClosed(t *testing.T) {
	srv, calls, mu := testutil.MockPushWardServerWith(t, testutil.MockOptions{WidgetStatus: http.StatusForbidden})
	pool := client.NewPool(srv.URL, nil, client.WithBreakers(1, time.Minute))
	Update(withQuery(t, "widget=health"), state.NewMemoryStore(), pool, "hlk_test", quiet,
		Check{Source: "Gatus", ID: "web", Label: "web", Severity: pushward.SeverityCritical})
	if pool.OpenTenantBreakers() != 0 || pool.ServerBreakerOpen() {
		t.Fatal("a widget 403 opened a breaker")
	}
	if err := pool.Get("hlk_test").CreateActivity(context.Background(), "after", "After", 1, 60, 60); err != nil {
		t.Fatalf("activity after the widget 403: %v", err)
	}
	got := testutil.GetCalls(calls, mu)
	if patches, posts := testutil.CountPath(got, "/widgets/health"), testutil.CountPath(got, "/widgets"); patches != 1 || posts != 0 {
		t.Errorf("PATCHes, POSTs = %d, %d, want 1 and 0 (a 403 is not retried)", patches, posts)
	}
}

// A server error is retried until timeout, which ends the call as an abort:
// the breaker, opening on a single fault here, stays closed. That holds only
// while timeout is under the client's least backoff before its 5th attempt.
func TestUpdateServerErrorLeavesTheBreakerClosed(t *testing.T) {
	if least := 7500 * time.Millisecond; timeout >= least {
		t.Fatalf("timeout = %v, must stay under %v or a widget 5xx counts as a fault", timeout, least)
	}
	defer func(d time.Duration) { timeout = d }(timeout)
	timeout = 300 * time.Millisecond
	srv, _, _ := testutil.MockPushWardServerWith(t, testutil.MockOptions{WidgetStatus: http.StatusBadGateway})
	pool := client.NewPool(srv.URL, nil, client.WithBreakers(1, time.Minute))
	Update(withQuery(t, "widget=health"), state.NewMemoryStore(), pool, "hlk_test", quiet,
		Check{Source: "Gatus", ID: "web", Label: "web", Severity: pushward.SeverityCritical})
	if pool.OpenTenantBreakers() != 0 || pool.ServerBreakerOpen() {
		t.Fatal("a widget 5xx opened a breaker")
	}
}
