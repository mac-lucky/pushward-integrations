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
	srv, _, _ := testutil.MockPushWardServer(t)
	h := newHandlerWithStore(t, testConfig(), state.NewMemoryStore(), srv.URL)
	for _, step := range []struct{ f, sev string }{{"triggered.json", pushward.SeverityCritical}, {"resolved.json", pushward.SeveritySuccess}} {
		f, sev := step.f, step.sev
		b, err := os.ReadFile("../../testdata/gatus/" + f) // #nosec G304 -- fixture path under relay/testdata
		if err != nil {
			t.Fatal(err)
		}
		if w := postWith(t, h, "widget=health", string(b)); w.Code != http.StatusOK {
			t.Fatalf("%s: expected 200, got %d", f, w.Code)
		}
		w := testutil.StoredWidget(t, srv, "health")
		want := []pushward.WidgetCheck{{Label: "My API", Severity: sev}}
		if w.Name != "Gatus" || !slices.Equal(w.Content.Checks, want) {
			t.Errorf("after %s = %q %+v, want Gatus %+v", f, w.Name, w.Content.Checks, want)
		}
	}
}
