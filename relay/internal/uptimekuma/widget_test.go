package uptimekuma

import (
	"net/http"
	"os"
	"slices"
	"testing"

	"github.com/mac-lucky/pushward-integrations/relay/internal/state"
	"github.com/mac-lucky/pushward-integrations/shared/pushward"
	"github.com/mac-lucky/pushward-integrations/shared/testutil"
)

func readFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("../../testdata/uptimekuma/" + name) // #nosec G304 -- fixture path under relay/testdata
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// ?widget=health marks each monitor on a status widget beside the alert card.
func TestWidgetParamFeedsHealthWidget(t *testing.T) {
	srv, calls, mu := testutil.MockPushWardServer(t)
	h := newHandlerWithStore(t, testConfig(), state.NewMemoryStore(), srv.URL)

	for _, f := range []string{"down.json", "pending.json"} {
		if w := postWith(t, h, "widget=health", readFixture(t, f)); w.Code != http.StatusOK {
			t.Fatalf("%s: expected 200, got %d", f, w.Code)
		}
	}
	widgets := testutil.CallsTo(testutil.GetCalls(calls, mu), http.MethodPost, "/widgets")
	if len(widgets) != 2 {
		t.Fatalf("widget posts = %d, want one per event", len(widgets))
	}
	var req pushward.CreateWidgetRequest
	testutil.UnmarshalBody(t, widgets[1].Body, &req)
	want := []pushward.WidgetCheck{{Label: "My Website", Severity: pushward.SeverityCritical}, {Label: "API Server", Severity: pushward.SeverityWarning}}
	if req.Slug != "health" || req.Name != "Uptime Kuma" || !slices.Equal(req.Content.Checks, want) {
		t.Errorf("widget = %q %q %+v, want health, Uptime Kuma, %+v", req.Slug, req.Name, req.Content.Checks, want)
	}
	if n := testutil.CountPath(testutil.GetCalls(calls, mu), "/activities"); n == 0 {
		t.Error("the alert card went missing")
	}
}

// A key without the widgets scope: the webhook still succeeds and the alert
// still goes out.
func TestWidgetForbiddenDoesNotFailTheWebhook(t *testing.T) {
	srv, calls, mu := testutil.MockPushWardServerWith(t, testutil.MockOptions{WidgetStatus: http.StatusForbidden})
	h := newHandlerWithStore(t, testConfig(), state.NewMemoryStore(), srv.URL)
	if w := postWith(t, h, "widget=health", downBody); w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (%s)", w.Code, w.Body.String())
	}
	got := testutil.GetCalls(calls, mu)
	if testutil.CountPath(got, "/widgets") != 1 || testutil.CountPath(got, "/notifications") != 1 {
		t.Errorf("calls = %+v, want the widget try and the DOWN notification", got)
	}
}

// Without the param nothing changes: no widget call at all.
func TestNoWidgetParamNoWidget(t *testing.T) {
	h, calls, mu := newHandler(t, testConfig())
	send(t, h, downBody)
	if n := testutil.CountPath(testutil.GetCalls(calls, mu), "/widgets"); n != 0 {
		t.Errorf("widget posts = %d, want 0", n)
	}
}
