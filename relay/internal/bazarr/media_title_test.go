package bazarr

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/mac-lucky/pushward-integrations/shared/pushward"
	"github.com/mac-lucky/pushward-integrations/shared/testutil"
	"github.com/mac-lucky/pushward-integrations/shared/text"
)

// The apps put a media's subtitle pushes in one group by thread id and head
// it with media_title, so the whole push is compared, absent fields included.
func TestSubtitlePushCarriesMediaTitle(t *testing.T) {
	for _, tc := range []struct {
		fixture string
		want    pushward.SendNotificationRequest
	}{
		{
			fixture: "episode.json",
			want: pushward.SendNotificationRequest{
				Title:             "Downloaded" + text.SepDot + "English",
				Subtitle:          "Breaking Bad (2008) - S05E14 - Ozymandias",
				Body:              "Breaking Bad (2008) - S05E14 - Ozymandias" + text.SepDot + "Downloaded" + text.SepDot + "English" + text.SepDot + "96.0%",
				ThreadID:          "bazarr-breaking-bad-2008-s05e14-ozymandias",
				CollapseID:        "bazarr-f9d1b2d0",
				Level:             pushward.LevelActive,
				Source:            "bazarr",
				SourceDisplayName: "Bazarr",
				Metadata:          map[string]string{"media_title": "Breaking Bad (2008) - S05E14 - Ozymandias"},
				Push:              pushward.BoolPtr(true),
			},
		},
		{
			fixture: "movie.json",
			want: pushward.SendNotificationRequest{
				Title:             "Upgraded" + text.SepDot + "French forced",
				Subtitle:          "Dune: Part Two (2024)",
				Body:              "Dune: Part Two (2024)" + text.SepDot + "Upgraded" + text.SepDot + "French forced" + text.SepDot + "100.0%",
				ThreadID:          "bazarr-dune-part-two-2024",
				CollapseID:        "bazarr-595dcd3b",
				Level:             pushward.LevelActive,
				Source:            "bazarr",
				SourceDisplayName: "Bazarr",
				Metadata:          map[string]string{"media_title": "Dune: Part Two (2024)"},
				Push:              pushward.BoolPtr(true),
			},
		},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			payload, err := os.ReadFile(filepath.Join("../../testdata/bazarr", tc.fixture)) // #nosec G304 -- fixture path under relay/testdata
			if err != nil {
				t.Fatal(err)
			}
			h, calls, mu := newHandler(t, testConfig())
			if w := send(t, h, string(payload)); w.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d", w.Code)
			}
			recorded := testutil.GetCalls(calls, mu)
			if len(recorded) != 1 || recorded[0].Path != "/notifications" {
				t.Fatalf("expected one POST /notifications, got %d calls", len(recorded))
			}
			var got pushward.SendNotificationRequest
			testutil.UnmarshalBody(t, recorded[0].Body, &got)
			g, _ := json.Marshal(got)
			w, _ := json.Marshal(tc.want)
			if string(g) != string(w) {
				t.Errorf("notification\n got %s\nwant %s", g, w)
			}
		})
	}
}
