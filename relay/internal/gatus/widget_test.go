package gatus

import (
	"net/http"
	"os"
	"slices"
	"testing"

	"github.com/mac-lucky/pushward-integrations/relay/internal/state"
	"github.com/mac-lucky/pushward-integrations/shared/pushward"
	"github.com/mac-lucky/pushward-integrations/shared/testutil"
)

func TestWidgetParamFeedsHealthWidget(t *testing.T) {
	srv, calls, mu := testutil.MockPushWardServer(t)
	h := newHandlerWithStore(t, testConfig(), state.NewMemoryStore(), srv.URL)
	for _, f := range []string{"triggered.json", "resolved.json"} {
		b, err := os.ReadFile("../../testdata/gatus/" + f) // #nosec G304 -- fixture path under relay/testdata
		if err != nil {
			t.Fatal(err)
		}
		if w := postWith(t, h, "widget=health", string(b)); w.Code != http.StatusOK {
			t.Fatalf("%s: expected 200, got %d", f, w.Code)
		}
	}
	widgets := testutil.CallsTo(testutil.GetCalls(calls, mu), http.MethodPost, "/widgets")
	if len(widgets) != 2 {
		t.Fatalf("widget posts = %d, want 2", len(widgets))
	}
	for i, sev := range []string{pushward.SeverityCritical, pushward.SeveritySuccess} {
		var req pushward.CreateWidgetRequest
		testutil.UnmarshalBody(t, widgets[i].Body, &req)
		want := []pushward.WidgetCheck{{Label: "My API", Severity: sev}}
		if req.Name != "Gatus" || !slices.Equal(req.Content.Checks, want) {
			t.Errorf("post %d = %q %+v, want Gatus %+v", i+1, req.Name, req.Content.Checks, want)
		}
	}
}
