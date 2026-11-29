package argocd

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/mac-lucky/pushward-integrations/shared/pushward"
	"github.com/mac-lucky/pushward-integrations/shared/testutil"
)

// Each app gets a mark at its last event's severity, even with
// channels=notification, which holds back only the sync card.
func TestWidgetParamFeedsHealthWidget(t *testing.T) {
	srv, calls, mu := testutil.MockPushWardServer(t)
	h, _ := setupHandler(t, testConfig(), srv.URL)
	for _, f := range []string{"sync_failed.json", "sync_running.json"} {
		b, err := os.ReadFile("../../testdata/argocd/" + f) // #nosec G304 -- fixture path under relay/testdata
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/argocd?widget=deploys&channels=notification", strings.NewReader(string(b)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+testKey)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: expected 200, got %d", f, w.Code)
		}
	}
	got := testutil.GetCalls(calls, mu)
	if n := testutil.CountPath(got, "/activities"); n != 0 {
		t.Errorf("activity calls = %d under channels=notification, want 0", n)
	}
	widgets := testutil.CallsTo(got, http.MethodPost, "/widgets")
	if len(widgets) != 2 {
		t.Fatalf("widget posts = %d, want 2", len(widgets))
	}
	var req pushward.CreateWidgetRequest
	testutil.UnmarshalBody(t, widgets[1].Body, &req)
	c := req.Content
	if req.Name != "ArgoCD" || len(c.Checks) != 2 || c.Checks[0] != (pushward.WidgetCheck{Label: "my-app", Severity: pushward.SeverityCritical}) ||
		c.Checks[1] != (pushward.WidgetCheck{Label: "pushward-server", Severity: pushward.SeverityInfo}) {
		t.Errorf("widget = %q %+v", req.Name, c.Checks)
	}
	if c.Severity != pushward.SeverityCritical || c.Label != "1 of 2 OK" || c.Subtitle != "my-app" {
		t.Errorf("severity, label, subtitle = %q, %q, %q", c.Severity, c.Label, c.Subtitle)
	}
}
