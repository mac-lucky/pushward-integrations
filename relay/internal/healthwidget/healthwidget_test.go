package healthwidget

import (
	"context"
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

func lastWidget(t *testing.T, calls []testutil.APICall) pushward.CreateWidgetRequest {
	t.Helper()
	got := testutil.CallsTo(calls, http.MethodPost, "/widgets")
	if len(got) == 0 {
		t.Fatal("no POST /widgets")
	}
	var req pushward.CreateWidgetRequest
	testutil.UnmarshalBody(t, got[len(got)-1].Body, &req)
	return req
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
	srv, calls, mu := testutil.MockPushWardServer(t)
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
	req := lastWidget(t, testutil.GetCalls(calls, mu))
	want := []pushward.WidgetCheck{
		{Label: "3", Severity: pushward.SeverityWarning},
		{Label: "db", Severity: pushward.SeveritySuccess},
		{Label: "web", Severity: pushward.SeveritySuccess},
	}
	c := req.Content
	if req.Slug != "health" || req.Name != "Uptime Kuma" || c.Template != pushward.WidgetTemplateStatus || !slices.Equal(c.Checks, want) {
		t.Errorf("widget = %q %q %s %+v, want health, Uptime Kuma, status, %+v", req.Slug, req.Name, c.Template, c.Checks, want)
	}
	if c.Severity != pushward.SeverityWarning || c.Label != "2 of 3 OK" || c.Subtitle != "3" || req.StaleAfter != nil {
		t.Errorf("severity, label, subtitle, stale_after = %q, %q, %q, %v", c.Severity, c.Label, c.Subtitle, req.StaleAfter)
	}

	// A second provider on the same slug adds to the widget, which is then
	// named for neither.
	Update(ctx, store, pool, "hlk_test", quiet, Check{Source: "ArgoCD", ID: "shop", Label: "shop", Severity: pushward.SeverityCritical})
	req = lastWidget(t, testutil.GetCalls(calls, mu))
	if req.Name != mixedName || len(req.Content.Checks) != 4 || req.Content.Checks[0].Label != "shop" || req.Content.Subtitle != "shop, 3" {
		t.Errorf("mixed widget = %q %+v subtitle %q", req.Name, req.Content.Checks, req.Content.Subtitle)
	}
}

func TestUpdateCapsAtTwentyKeepingTheDown(t *testing.T) {
	srv, calls, mu := testutil.MockPushWardServer(t)
	store, pool := state.NewMemoryStore(), client.NewPool(srv.URL, nil)
	ctx := withQuery(t, "widget=health")
	for i := range 25 {
		sev := pushward.SeveritySuccess
		if i%10 == 9 {
			sev = pushward.SeverityCritical
		}
		Update(ctx, store, pool, "hlk_test", quiet, Check{Source: "Gatus", ID: fmt.Sprint(i), Label: fmt.Sprintf("svc-%02d", i), Severity: sev})
	}
	c := lastWidget(t, testutil.GetCalls(calls, mu)).Content
	if len(c.Checks) != pushward.MaxWidgetChecks || c.Checks[0].Label != "svc-09" || c.Checks[1].Label != "svc-19" {
		t.Fatalf("checks = %+v, want 20 with the two down ones first", c.Checks)
	}
	if c.Label != "23 of 25 OK" || c.Severity != pushward.SeverityCritical {
		t.Errorf("label, severity = %q, %q, want the summary over all 25", c.Label, c.Severity)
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
	if n := testutil.CountPath(testutil.GetCalls(calls, mu), "/widgets"); n != 1 {
		t.Errorf("widget calls = %d, want 1 (a 403 is not retried)", n)
	}
}
