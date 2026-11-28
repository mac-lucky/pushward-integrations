package testutil_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mac-lucky/pushward-integrations/shared/pushward"
	"github.com/mac-lucky/pushward-integrations/shared/testutil"
)

func patchActivity(t *testing.T, url, slug, body string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPatch, url+"/activities/"+slug, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestValidateSteps(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantStatus int
	}{
		{
			name:       "happy path",
			body:       `{"state":"ongoing","content":{"template":"steps","progress":0.5,"current_step":2,"total_steps":5}}`,
			wantStatus: 200,
		},
		{
			name:       "with step_rows and step_labels",
			body:       `{"state":"ongoing","content":{"template":"steps","progress":0.5,"current_step":1,"total_steps":3,"step_rows":[1,2,3],"step_labels":["a","b","c"]}}`,
			wantStatus: 200,
		},
		{
			name:       "missing current_step",
			body:       `{"state":"ongoing","content":{"template":"steps","progress":0.5,"total_steps":3}}`,
			wantStatus: 400,
		},
		{
			name:       "total_steps zero",
			body:       `{"state":"ongoing","content":{"template":"steps","progress":0.5,"current_step":0,"total_steps":0}}`,
			wantStatus: 400,
		},
		{
			name:       "step_rows wrong length",
			body:       `{"state":"ongoing","content":{"template":"steps","progress":0.5,"current_step":1,"total_steps":3,"step_rows":[1,2]}}`,
			wantStatus: 400,
		},
		{
			name:       "step_rows value out of range",
			body:       `{"state":"ongoing","content":{"template":"steps","progress":0.5,"current_step":1,"total_steps":2,"step_rows":[1,11]}}`,
			wantStatus: 400,
		},
		{
			name:       "step_labels wrong length",
			body:       `{"state":"ongoing","content":{"template":"steps","progress":0.5,"current_step":1,"total_steps":3,"step_labels":["a","b"]}}`,
			wantStatus: 400,
		},
		{
			name:       "step_labels too long",
			body:       `{"state":"ongoing","content":{"template":"steps","progress":0.5,"current_step":1,"total_steps":1,"step_labels":["` + strings.Repeat("x", 33) + `"]}}`,
			wantStatus: 400,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _, _ := testutil.MockPushWardServer(t)
			createActivity(t, srv.URL, "steps-app", "Steps App")
			if got := patchActivity(t, srv.URL, "steps-app", tt.body); got != tt.wantStatus {
				t.Errorf("got status %d, want %d", got, tt.wantStatus)
			}
		})
	}
}

func TestValidateCountdown(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantStatus int
	}{
		{
			name:       "happy path",
			body:       `{"state":"ongoing","content":{"template":"countdown","progress":0.5,"end_date":1800000000}}`,
			wantStatus: 200,
		},
		{
			name:       "with start_date and warning_threshold",
			body:       `{"state":"ongoing","content":{"template":"countdown","progress":0.5,"start_date":1700000000,"end_date":1800000000,"warning_threshold":60}}`,
			wantStatus: 200,
		},
		{
			name:       "end_date zero",
			body:       `{"state":"ongoing","content":{"template":"countdown","progress":0.5,"end_date":0}}`,
			wantStatus: 400,
		},
		{
			name:       "start_date not before end_date",
			body:       `{"state":"ongoing","content":{"template":"countdown","progress":0.5,"start_date":1800000000,"end_date":1700000000}}`,
			wantStatus: 400,
		},
		{
			name:       "start_date zero",
			body:       `{"state":"ongoing","content":{"template":"countdown","progress":0.5,"start_date":0,"end_date":1800000000}}`,
			wantStatus: 400,
		},
		{
			name:       "negative warning_threshold",
			body:       `{"state":"ongoing","content":{"template":"countdown","progress":0.5,"end_date":1800000000,"warning_threshold":-1}}`,
			wantStatus: 400,
		},
		{
			name:       "timer alias counting up with a goal string",
			body:       `{"state":"ongoing","content":{"template":"timer","progress":0,"direction":"up","goal":"1h30m","show_ruler":false}}`,
			wantStatus: 200,
		},
		{
			name:       "counting up paused with goal seconds",
			body:       `{"state":"ongoing","content":{"template":"countdown","progress":0,"direction":"up","start_date":1700000000,"goal":7200,"paused":true}}`,
			wantStatus: 200,
		},
		{
			name:       "pausing a count-down",
			body:       `{"state":"ongoing","content":{"template":"timer","progress":0.5,"end_date":1800000000,"paused":true}}`,
			wantStatus: 200,
		},
		{
			name:       "counting up with an end_date",
			body:       `{"state":"ongoing","content":{"template":"timer","progress":0,"direction":"up","end_date":1800000000}}`,
			wantStatus: 400,
		},
		{
			name:       "counting up with a warning_threshold",
			body:       `{"state":"ongoing","content":{"template":"timer","progress":0,"direction":"up","warning_threshold":60}}`,
			wantStatus: 400,
		},
		{
			name:       "goal on a count-down",
			body:       `{"state":"ongoing","content":{"template":"countdown","progress":0.5,"end_date":1800000000,"goal":60}}`,
			wantStatus: 400,
		},
		{
			name:       "goal in days",
			body:       `{"state":"ongoing","content":{"template":"timer","progress":0,"direction":"up","goal":"2d"}}`,
			wantStatus: 400,
		},
		{
			name:       "goal of zero",
			body:       `{"state":"ongoing","content":{"template":"timer","progress":0,"direction":"up","goal":0}}`,
			wantStatus: 400,
		},
		{
			name:       "unknown direction",
			body:       `{"state":"ongoing","content":{"template":"timer","progress":0,"direction":"sideways","end_date":1800000000}}`,
			wantStatus: 400,
		},
		{
			name:       "clock fields on another template",
			body:       `{"state":"ongoing","content":{"template":"generic","progress":0.5,"paused":true}}`,
			wantStatus: 400,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _, _ := testutil.MockPushWardServer(t)
			createActivity(t, srv.URL, "cd-app", "Countdown App")
			if got := patchActivity(t, srv.URL, "cd-app", tt.body); got != tt.wantStatus {
				t.Errorf("got status %d, want %d", got, tt.wantStatus)
			}
		})
	}
}

// The server never stores paused, so a later switch to another template does
// not inherit it.
func TestTimerPausedIsNotStored(t *testing.T) {
	srv, _, _ := testutil.MockPushWardServer(t)
	createActivity(t, srv.URL, "nap", "Nap")
	if got := patchActivity(t, srv.URL, "nap", `{"state":"ongoing","content":{"template":"timer","progress":0,"direction":"up","paused":true}}`); got != 200 {
		t.Fatalf("pause: status %d", got)
	}
	if got := patchActivity(t, srv.URL, "nap", `{"content":{"template":"generic","direction":null}}`); got != 200 {
		t.Errorf("switch to generic after a pause: status %d, want 200", got)
	}
}

func TestValidateTimeline(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantStatus int
	}{
		{
			name:       "happy path single series",
			body:       `{"state":"ongoing","content":{"template":"timeline","progress":0.5,"value":{"CPU":72.5}}}`,
			wantStatus: 200,
		},
		{
			name:       "multiple series with thresholds",
			body:       `{"state":"ongoing","content":{"template":"timeline","progress":0.5,"value":{"CPU":50,"MEM":30},"scale":"linear","unit":"%","decimals":1,"thresholds":[{"value":80,"color":"#FF3B30","label":"high"}]}}`,
			wantStatus: 200,
		},
		{
			name:       "missing value",
			body:       `{"state":"ongoing","content":{"template":"timeline","progress":0.5}}`,
			wantStatus: 400,
		},
		{
			name:       "value not a map",
			body:       `{"state":"ongoing","content":{"template":"timeline","progress":0.5,"value":42}}`,
			wantStatus: 400,
		},
		{
			name:       "invalid scale",
			body:       `{"state":"ongoing","content":{"template":"timeline","progress":0.5,"value":{"a":1},"scale":"weird"}}`,
			wantStatus: 400,
		},
		{
			name:       "decimals out of range",
			body:       `{"state":"ongoing","content":{"template":"timeline","progress":0.5,"value":{"a":1},"decimals":20}}`,
			wantStatus: 400,
		},
		{
			name:       "too many series",
			body:       `{"state":"ongoing","content":{"template":"timeline","progress":0.5,"value":{"a":1,"b":2,"c":3,"d":4,"e":5}}}`,
			wantStatus: 400,
		},
		{
			name:       "too many thresholds",
			body:       `{"state":"ongoing","content":{"template":"timeline","progress":0.5,"value":{"a":1},"thresholds":[{"value":1},{"value":2},{"value":3},{"value":4},{"value":5},{"value":6}]}}`,
			wantStatus: 400,
		},
		{
			name:       "threshold bad color",
			body:       `{"state":"ongoing","content":{"template":"timeline","progress":0.5,"value":{"a":1},"thresholds":[{"value":1,"color":"neon"}]}}`,
			wantStatus: 400,
		},
		{
			name:       "series key too long",
			body:       `{"state":"ongoing","content":{"template":"timeline","progress":0.5,"value":{"` + strings.Repeat("x", 33) + `":1}}}`,
			wantStatus: 400,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _, _ := testutil.MockPushWardServer(t)
			createActivity(t, srv.URL, "tl-app", "Timeline App")
			if got := patchActivity(t, srv.URL, "tl-app", tt.body); got != tt.wantStatus {
				t.Errorf("got status %d, want %d", got, tt.wantStatus)
			}
		})
	}
}

func TestValidateBoard(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantStatus int
	}{
		{
			name:       "happy path single tile",
			body:       `{"state":"ongoing","content":{"template":"board","progress":0,"tiles":[{"label":"Living Room","value":"21.5","unit":"°C","icon":"thermometer","color":"#FF3B30","trend":"up"}]}}`,
			wantStatus: 200,
		},
		{
			name:       "four tiles with tap action",
			body:       `{"state":"ongoing","content":{"template":"board","progress":0,"tiles":[{"label":"A","value":"1"},{"label":"B","value":"2"},{"label":"C","value":"3"},{"label":"D","value":"On","url_action":{"url":"https://example.com"}}]}}`,
			wantStatus: 200,
		},
		{
			name:       "no tiles",
			body:       `{"state":"ongoing","content":{"template":"board","progress":0,"tiles":[]}}`,
			wantStatus: 400,
		},
		{
			name:       "too many tiles",
			body:       `{"state":"ongoing","content":{"template":"board","progress":0,"tiles":[{"label":"A","value":"1"},{"label":"B","value":"2"},{"label":"C","value":"3"},{"label":"D","value":"4"},{"label":"E","value":"5"}]}}`,
			wantStatus: 400,
		},
		{
			name:       "tile missing label",
			body:       `{"state":"ongoing","content":{"template":"board","progress":0,"tiles":[{"value":"1"}]}}`,
			wantStatus: 400,
		},
		{
			name:       "tile missing value",
			body:       `{"state":"ongoing","content":{"template":"board","progress":0,"tiles":[{"label":"A"}]}}`,
			wantStatus: 400,
		},
		{
			name:       "tile value too long",
			body:       `{"state":"ongoing","content":{"template":"board","progress":0,"tiles":[{"label":"A","value":"` + strings.Repeat("9", 17) + `"}]}}`,
			wantStatus: 400,
		},
		{
			name:       "tile bad trend",
			body:       `{"state":"ongoing","content":{"template":"board","progress":0,"tiles":[{"label":"A","value":"1","trend":"sideways"}]}}`,
			wantStatus: 400,
		},
		{
			name:       "tile bad color",
			body:       `{"state":"ongoing","content":{"template":"board","progress":0,"tiles":[{"label":"A","value":"1","color":"neon"}]}}`,
			wantStatus: 400,
		},
		{
			name:       "tile url_action custom scheme ok",
			body:       `{"state":"ongoing","content":{"template":"board","progress":0,"tiles":[{"label":"A","value":"On","url_action":{"url":"homeassistant://navigate"}}]}}`,
			wantStatus: 200,
		},
		{
			name:       "tile url_action empty url",
			body:       `{"state":"ongoing","content":{"template":"board","progress":0,"tiles":[{"label":"A","value":"1","url_action":{"url":""}}]}}`,
			wantStatus: 400,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _, _ := testutil.MockPushWardServer(t)
			createActivity(t, srv.URL, "board-app", "Board App")
			if got := patchActivity(t, srv.URL, "board-app", tt.body); got != tt.wantStatus {
				t.Errorf("got status %d, want %d", got, tt.wantStatus)
			}
		})
	}
}

func TestValidateLog(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantStatus int
	}{
		{
			name:       "happy path single line",
			body:       `{"state":"ongoing","content":{"template":"log","progress":0,"lines":[{"text":"build started","level":"info","at":1800000000}]}}`,
			wantStatus: 200,
		},
		{
			name:       "no lines",
			body:       `{"state":"ongoing","content":{"template":"log","progress":0,"lines":[]}}`,
			wantStatus: 400,
		},
		{
			name:       "line missing text",
			body:       `{"state":"ongoing","content":{"template":"log","progress":0,"lines":[{"level":"warn"}]}}`,
			wantStatus: 400,
		},
		{
			name:       "line text too long",
			body:       `{"state":"ongoing","content":{"template":"log","progress":0,"lines":[{"text":"` + strings.Repeat("x", 513) + `"}]}}`,
			wantStatus: 400,
		},
		{
			name:       "line bad level",
			body:       `{"state":"ongoing","content":{"template":"log","progress":0,"lines":[{"text":"oops","level":"fatal"}]}}`,
			wantStatus: 400,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _, _ := testutil.MockPushWardServer(t)
			createActivity(t, srv.URL, "log-app", "Log App")
			if got := patchActivity(t, srv.URL, "log-app", tt.body); got != tt.wantStatus {
				t.Errorf("got status %d, want %d", got, tt.wantStatus)
			}
		})
	}
}

func TestValidateMedia(t *testing.T) {
	now := strconv.FormatInt(time.Now().Unix(), 10)
	ahead := func(d time.Duration) string { return strconv.FormatInt(time.Now().Add(d).Unix(), 10) }
	// media wraps the extra fields into a full media-template content object.
	media := func(fields string) string {
		body := `{"state":"ongoing","content":{"template":"media","progress":0.2`
		if fields != "" {
			body += "," + fields
		}
		return body + `}}`
	}
	tests := []struct {
		name       string
		body       string
		wantStatus int
	}{
		{
			name: "full contract",
			body: media(`"media_title":"Snooze","subtitle":"SZA","compact_label":"SOS","compact_trailing_icon":"mdi:spotify","playback_state":"playing","position_seconds":47.5,"duration_seconds":214,"position_at":` + now + `,"volume":0.35,"favorite":true,` +
				`"image_url":"https://example.com/art.jpg","image_shape":"square","image_thumbhash":"` + stdHash + `",` +
				`"controls":{"previous":{"url":"https://ha.example/api/webhook/pw-prev"},"play_pause":{"url":"https://ha.example/api/webhook/pw-toggle","method":"POST"},` +
				`"play":{"url":"https://ha.example/api/webhook/pw-play"},"pause":{"url":"https://ha.example/api/webhook/pw-pause"},"next":{"url":"https://ha.example/api/webhook/pw-next"},` +
				`"stop":{"url":"https://ha.example/api/webhook/pw-stop"},"favorite":{"url":"https://ha.example/api/webhook/pw-fav"},` +
				`"volume_down":{"url":"https://ha.example/api/webhook/pw-vdown"},"volume_up":{"url":"https://ha.example/api/webhook/pw-vup"},` +
				`"extra":[{"url":"https://ha.example/api/webhook/pw-shuffle","icon":"shuffle","title":"Shuffle"},{"url":"https://ha.example/api/webhook/pw-repeat","icon":"repeat"},{"url":"spotify://queue","icon":"list.bullet"}]}`),
			wantStatus: 200,
		},
		{
			name:       "template alone",
			body:       media(""),
			wantStatus: 200,
		},
		{
			name:       "indeterminate duration",
			body:       media(`"media_title":"Radio 357","playback_state":"playing","position_seconds":120`),
			wantStatus: 200,
		},
		{
			name:       "custom-scheme control",
			body:       media(`"controls":{"play_pause":{"url":"spotify://toggle"}}`),
			wantStatus: 200,
		},
		{
			name:       "control with headers and body",
			body:       media(`"controls":{"next":{"url":"https://api.example/next","method":"PUT","headers":{"Authorization":"Bearer x"},"body":"{}"}}`),
			wantStatus: 200,
		},
		{
			name:       "media_title at the bound",
			body:       media(`"media_title":"` + strings.Repeat("t", 128) + `"`),
			wantStatus: 200,
		},
		{
			name:       "position_at within the skew allowance",
			body:       media(`"position_seconds":1,"position_at":` + ahead(4*time.Minute)),
			wantStatus: 200,
		},
		{
			name:       "duration at the bound",
			body:       media(`"duration_seconds":604800`),
			wantStatus: 200,
		},
		{
			name:       "volume at both bounds",
			body:       media(`"volume":0`) + "\n" + media(`"volume":1`),
			wantStatus: 200,
		},
		{
			// Under merge-patch a position tick may omit the template; the mock
			// is stateless and leaves the gate to the real server.
			name:       "template-less position tick passes the gate",
			body:       `{"content":{"progress":0.3,"position_seconds":63,"position_at":` + now + `}}`,
			wantStatus: 200,
		},
		{
			name:       "template-less tick still bounds-checked",
			body:       `{"content":{"progress":0.3,"position_seconds":-1}}`,
			wantStatus: 400,
		},
		{
			name:       "media_title over the bound",
			body:       media(`"media_title":"` + strings.Repeat("t", 129) + `"`),
			wantStatus: 400,
		},
		{
			// "Tokyo Stock Exchange" in kanji: 4 runes, 12 bytes. The cap
			// counts runes, so this passes while 5 ASCII letters fail.
			name:       "compact_label at the bound",
			body:       media(`"compact_label":"\u6771\u4eac\u8a3c\u5238"`),
			wantStatus: 200,
		},
		{
			name:       "compact_label over the bound",
			body:       media(`"compact_label":"TNYAX"`),
			wantStatus: 400,
		},
		{
			// compact_label is a base field, so the cap holds on every template.
			name:       "compact_label over the bound on generic",
			body:       `{"state":"ongoing","content":{"template":"generic","progress":0.5,"compact_label":"TNYAX"}}`,
			wantStatus: 400,
		},
		{
			// A plane, an arrow and "GA": 4 runes, 8 bytes. The trailing
			// cap counts runes too.
			name:       "compact_trailing_label at the bound",
			body:       media(`"compact_trailing_label":"\u2708\u2191GA"`),
			wantStatus: 200,
		},
		{
			name:       "compact_trailing_label over the bound on generic",
			body:       `{"state":"ongoing","content":{"template":"generic","progress":0.5,"compact_trailing_label":"TO/GA"}}`,
			wantStatus: 400,
		},
		{
			// The server trims before it caps, so padding does not count.
			name:       "padded compact labels within the bound once trimmed",
			body:       media(`"compact_label":"  SOS  ","compact_trailing_label":"  TN  "`),
			wantStatus: 200,
		},
		{
			name:       "compact_trailing_icon at the bound",
			body:       media(`"compact_trailing_icon":"mdi:` + strings.Repeat("a", 124) + `"`),
			wantStatus: 200,
		},
		{
			// Trimmed first, so the padding is not held against the charset.
			name:       "padded compact_trailing_icon",
			body:       media(`"compact_trailing_icon":"  mdi:airplane-takeoff  "`),
			wantStatus: 200,
		},
		{
			name: "compact_trailing_icon outside the icon-name charset",
			body: media(`"compact_trailing_icon":"airplane departure"`) + "\n" +
				media(`"compact_trailing_icon":"\u2708"`) + "\n" +
				`{"state":"ongoing","content":{"template":"generic","progress":0.5,"compact_trailing_icon":"mdi:plane/takeoff"}}`,
			wantStatus: 400,
		},
		{
			name:       "compact_trailing_icon over the bound on generic",
			body:       `{"state":"ongoing","content":{"template":"generic","progress":0.5,"compact_trailing_icon":"mdi:` + strings.Repeat("a", 125) + `"}}`,
			wantStatus: 400,
		},
		{
			name:       "unknown playback_state",
			body:       media(`"playback_state":"seeking"`),
			wantStatus: 400,
		},
		{
			name:       "negative position_seconds",
			body:       media(`"position_seconds":-0.5`),
			wantStatus: 400,
		},
		{
			name:       "zero duration_seconds",
			body:       media(`"duration_seconds":0`),
			wantStatus: 400,
		},
		{
			name:       "duration_seconds over 7 days",
			body:       media(`"duration_seconds":604801`),
			wantStatus: 400,
		},
		{
			name:       "volume over 1",
			body:       media(`"volume":1.01`),
			wantStatus: 400,
		},
		{
			name:       "negative volume",
			body:       media(`"volume":-0.1`),
			wantStatus: 400,
		},
		{
			name:       "zero position_at",
			body:       media(`"position_seconds":1,"position_at":0`),
			wantStatus: 400,
		},
		{
			name:       "position_at too far in the future",
			body:       media(`"position_seconds":1,"position_at":` + ahead(10*time.Minute)),
			wantStatus: 400,
		},
		{
			name:       "control without url",
			body:       media(`"controls":{"play_pause":{"icon":"playpause"}}`),
			wantStatus: 400,
		},
		{
			name:       "http control asking for the foreground",
			body:       media(`"controls":{"next":{"url":"https://ha.example/api/webhook/pw-next","foreground":true}}`),
			wantStatus: 400,
		},
		{
			name:       "control with a blocked scheme",
			body:       media(`"controls":{"stop":{"url":"javascript:alert(1)"}}`),
			wantStatus: 400,
		},
		{
			name:       "control with a bad method",
			body:       media(`"controls":{"previous":{"url":"https://ha.example/prev","method":"FETCH"}}`),
			wantStatus: 400,
		},
		{
			name:       "four extra controls",
			body:       media(`"controls":{"extra":[{"url":"https://x.example/1","icon":"a"},{"url":"https://x.example/2","icon":"b"},{"url":"https://x.example/3","icon":"c"},{"url":"https://x.example/4","icon":"d"}]}`),
			wantStatus: 400,
		},
		{
			name:       "extra control without icon",
			body:       media(`"controls":{"extra":[{"url":"https://x.example/1","title":"Shuffle"}]}`),
			wantStatus: 400,
		},
		{
			name:       "extra control asking for the foreground",
			body:       media(`"controls":{"extra":[{"url":"https://x.example/1","icon":"shuffle","foreground":true}]}`),
			wantStatus: 400,
		},
		{
			name:       "media_title on generic rejected",
			body:       `{"state":"ongoing","content":{"template":"generic","progress":0.5,"media_title":"Snooze"}}`,
			wantStatus: 400,
		},
		{
			name:       "controls on steps rejected",
			body:       `{"state":"ongoing","content":{"template":"steps","progress":0.5,"current_step":1,"total_steps":2,"controls":{"stop":{"url":"https://x.example/stop"}}}}`,
			wantStatus: 400,
		},
		{
			name:       "position_seconds on countdown rejected",
			body:       `{"state":"ongoing","content":{"template":"countdown","progress":0.5,"end_date":1800000000,"position_seconds":10}}`,
			wantStatus: 400,
		},
		{
			name:       "favorite on board rejected",
			body:       `{"state":"ongoing","content":{"template":"board","progress":0,"tiles":[{"label":"A","value":"1"}],"favorite":true}}`,
			wantStatus: 400,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _, _ := testutil.MockPushWardServer(t)
			createActivity(t, srv.URL, "media-app", "Media App")
			// A case may carry several bodies separated by a newline; each
			// must answer the same status.
			for _, body := range strings.Split(tt.body, "\n") {
				if got := patchActivity(t, srv.URL, "media-app", body); got != tt.wantStatus {
					t.Errorf("got status %d, want %d for %s", got, tt.wantStatus, body)
				}
			}
		})
	}
}

// TestValidateURLAnyTemplate asserts the relaxed rule: url / tap-action routing
// is accepted on every template now, not just steps/alert (the server moved tap
// routing into the shared content base).
func TestValidateURLAnyTemplate(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantStatus int
	}{
		{
			name:       "url on generic ok",
			body:       `{"state":"ongoing","content":{"template":"generic","progress":0.5,"url":"https://example.com/page"}}`,
			wantStatus: 200,
		},
		{
			name:       "url on timeline ok",
			body:       `{"state":"ongoing","content":{"template":"timeline","progress":0.5,"value":{"CPU":1},"url":"https://example.com"}}`,
			wantStatus: 200,
		},
		{
			name:       "malformed url still rejected",
			body:       `{"state":"ongoing","content":{"template":"generic","progress":0.5,"url":"example.com/page"}}`,
			wantStatus: 400,
		},
		{
			name:       "tap_action on generic ok",
			body:       `{"state":"ongoing","content":{"template":"generic","progress":0.5,"tap_action":{"url":"https://example.com"}}}`,
			wantStatus: 200,
		},
		{
			name:       "tap_action missing url rejected",
			body:       `{"state":"ongoing","content":{"template":"generic","progress":0.5,"tap_action":{"title":"Open"}}}`,
			wantStatus: 400,
		},
		{
			name:       "url_action bad method rejected",
			body:       `{"state":"ongoing","content":{"template":"generic","progress":0.5,"url_action":{"url":"https://example.com","method":"FETCH"}}}`,
			wantStatus: 400,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _, _ := testutil.MockPushWardServer(t)
			createActivity(t, srv.URL, "url-app", "URL App")
			if got := patchActivity(t, srv.URL, "url-app", tt.body); got != tt.wantStatus {
				t.Errorf("got status %d, want %d", got, tt.wantStatus)
			}
		})
	}
}

// stdHash / paddedHash are real thumbhashes. stdHash carries a "/", which is
// what separates the standard alphabet from the URL-safe one; paddedHash needs
// "==", which is what separates padded from raw.
const (
	stdHash    = "WfcJhRqPdTeXeIhXiXiYd3BmB/eH"
	paddedHash = "GoeGJQg4gIyPdLc3eISACIiIB1eHiIB4WA=="
)

func TestValidateImageFields(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantStatus int
	}{
		{
			name:       "full trio on generic",
			body:       `{"state":"ongoing","content":{"template":"generic","progress":0.5,"image_url":"https://image.tmdb.org/t/p/w500/a.jpg","image_shape":"poster","image_thumbhash":"` + stdHash + `"}}`,
			wantStatus: 200,
		},
		{
			name:       "full trio on steps",
			body:       `{"state":"ongoing","content":{"template":"steps","progress":0.5,"current_step":1,"total_steps":2,"image_url":"https://image.tmdb.org/t/p/w500/a.jpg","image_shape":"square","image_thumbhash":"` + paddedHash + `"}}`,
			wantStatus: 200,
		},
		{
			name:       "full trio on media",
			body:       `{"state":"ongoing","content":{"template":"media","progress":0.5,"media_title":"Snooze","image_url":"https://example.com/art.jpg","image_shape":"square","image_thumbhash":"` + stdHash + `"}}`,
			wantStatus: 200,
		},
		{
			name:       "thumbhash alone on generic",
			body:       `{"state":"ongoing","content":{"template":"generic","progress":0.5,"image_thumbhash":"` + stdHash + `"}}`,
			wantStatus: 200,
		},
		{
			name:       "lan https url is accepted",
			body:       `{"state":"ongoing","content":{"template":"generic","progress":0.5,"image_url":"https://jellyfin.lan:8096/Items/1/Images/Primary"}}`,
			wantStatus: 200,
		},
		{
			name:       "circle shape",
			body:       `{"state":"ongoing","content":{"template":"generic","progress":0.5,"image_url":"https://example.com/a.jpg","image_shape":"circle"}}`,
			wantStatus: 200,
		},
		{
			// Under merge-patch a tick may omit the template; the mock is
			// stateless and leaves that case to the real server.
			name:       "template-less patch passes the gate",
			body:       `{"content":{"progress":0.5,"image_url":"https://example.com/a.jpg","image_thumbhash":"` + stdHash + `"}}`,
			wantStatus: 200,
		},
		{
			name:       "image on alert rejected",
			body:       `{"state":"ongoing","content":{"template":"alert","progress":0.5,"severity":"warning","image_url":"https://example.com/a.jpg"}}`,
			wantStatus: 400,
		},
		{
			name:       "shape alone on countdown rejected",
			body:       `{"state":"ongoing","content":{"template":"countdown","progress":0.5,"end_date":1800000000,"image_shape":"poster"}}`,
			wantStatus: 400,
		},
		{
			name:       "thumbhash alone on timeline rejected",
			body:       `{"state":"ongoing","content":{"template":"timeline","progress":0.5,"value":{"CPU":1},"image_thumbhash":"` + stdHash + `"}}`,
			wantStatus: 400,
		},
		{
			name:       "http image_url rejected",
			body:       `{"state":"ongoing","content":{"template":"generic","progress":0.5,"image_url":"http://example.com/a.jpg"}}`,
			wantStatus: 400,
		},
		{
			// Assembled from parts: a literal userinfo URL reads as a hardcoded
			// credential to the security linter, and this one is neither.
			name:       "image_url with userinfo rejected",
			body:       `{"state":"ongoing","content":{"template":"generic","progress":0.5,"image_url":"https://` + "u" + `:` + "p" + `@example.com/a.jpg"}}`,
			wantStatus: 400,
		},
		{
			name:       "hostless image_url rejected",
			body:       `{"state":"ongoing","content":{"template":"generic","progress":0.5,"image_url":"https:///a.jpg"}}`,
			wantStatus: 400,
		},
		{
			name:       "image_url over 2048 runes rejected",
			body:       `{"state":"ongoing","content":{"template":"generic","progress":0.5,"image_url":"https://example.com/` + strings.Repeat("a", 2049-20) + `"}}`,
			wantStatus: 400,
		},
		{
			name:       "unknown shape rejected",
			body:       `{"state":"ongoing","content":{"template":"generic","progress":0.5,"image_url":"https://example.com/a.jpg","image_shape":"banner"}}`,
			wantStatus: 400,
		},
		{
			name:       "raw (unpadded) base64 thumbhash rejected",
			body:       `{"state":"ongoing","content":{"template":"generic","progress":0.5,"image_thumbhash":"` + strings.TrimRight(paddedHash, "=") + `"}}`,
			wantStatus: 400,
		},
		{
			name:       "url-alphabet base64 thumbhash rejected",
			body:       `{"state":"ongoing","content":{"template":"generic","progress":0.5,"image_thumbhash":"` + strings.ReplaceAll(stdHash, "/", "_") + `"}}`,
			wantStatus: 400,
		},
		{
			name:       "non-base64 thumbhash rejected",
			body:       `{"state":"ongoing","content":{"template":"generic","progress":0.5,"image_thumbhash":"not base64!!"}}`,
			wantStatus: 400,
		},
		{
			name:       "thumbhash over 64 chars rejected",
			body:       `{"state":"ongoing","content":{"template":"generic","progress":0.5,"image_thumbhash":"` + strings.Repeat("A", 68) + `"}}`,
			wantStatus: 400,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _, _ := testutil.MockPushWardServer(t)
			createActivity(t, srv.URL, "image-app", "Image App")
			if got := patchActivity(t, srv.URL, "image-app", tt.body); got != tt.wantStatus {
				t.Errorf("got status %d, want %d", got, tt.wantStatus)
			}
		})
	}
}

func postNotification(t *testing.T, url, body string) int {
	t.Helper()
	resp, err := http.Post(url+"/notifications", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestValidateNotificationAction(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantStatus int
	}{
		{
			name:       "plain action",
			body:       `{"title":"t","body":"b","actions":[{"id":"open","title":"Open"}]}`,
			wantStatus: 201,
		},
		{
			name:       "silent webhook action",
			body:       `{"title":"t","body":"b","actions":[{"id":"ack","title":"Ack","url":"https://hooks.example.com/ack","method":"POST","headers":{"A":"b"},"body":"{}"}]}`,
			wantStatus: 201,
		},
		{
			name:       "custom scheme action",
			body:       `{"title":"t","body":"b","actions":[{"id":"open","title":"Open","url":"homeassistant://navigate"}]}`,
			wantStatus: 201,
		},
		{
			name:       "missing id",
			body:       `{"title":"t","body":"b","actions":[{"title":"Open"}]}`,
			wantStatus: 400,
		},
		{
			name:       "missing title",
			body:       `{"title":"t","body":"b","actions":[{"id":"open"}]}`,
			wantStatus: 400,
		},
		{
			name:       "blocked javascript scheme",
			body:       `{"title":"t","body":"b","actions":[{"id":"x","title":"X","url":"javascript:alert(1)"}]}`,
			wantStatus: 400,
		},
		{
			name:       "blocked data scheme is case-insensitive",
			body:       `{"title":"t","body":"b","actions":[{"id":"x","title":"X","url":"DATA:text/html,hi"}]}`,
			wantStatus: 400,
		},
		{
			name:       "unknown method",
			body:       `{"title":"t","body":"b","actions":[{"id":"x","title":"X","url":"https://h.example","method":"FETCH"}]}`,
			wantStatus: 400,
		},
		{
			name: "more than 10 actions",
			body: `{"title":"t","body":"b","actions":[` +
				`{"id":"1","title":"a"},{"id":"2","title":"a"},{"id":"3","title":"a"},{"id":"4","title":"a"},` +
				`{"id":"5","title":"a"},{"id":"6","title":"a"},{"id":"7","title":"a"},{"id":"8","title":"a"},` +
				`{"id":"9","title":"a"},{"id":"10","title":"a"},{"id":"11","title":"a"}]}`,
			wantStatus: 400,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _, _ := testutil.MockPushWardServer(t)
			if got := postNotification(t, srv.URL, tt.body); got != tt.wantStatus {
				t.Errorf("got status %d, want %d", got, tt.wantStatus)
			}
		})
	}
}

func TestValidateNotificationActivitySlug(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantStatus int
	}{
		{name: "valid slug", body: `{"title":"t","body":"b","activity_slug":"deploy-prod"}`, wantStatus: 201},
		{name: "omitted slug", body: `{"title":"t","body":"b"}`, wantStatus: 201},
		{name: "spaces and punctuation", body: `{"title":"t","body":"b","activity_slug":"Not A Slug!"}`, wantStatus: 400},
		{name: "leading hyphen", body: `{"title":"t","body":"b","activity_slug":"-leading"}`, wantStatus: 400},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _, _ := testutil.MockPushWardServer(t)
			if got := postNotification(t, srv.URL, tt.body); got != tt.wantStatus {
				t.Errorf("got status %d, want %d", got, tt.wantStatus)
			}
		})
	}
}

// The mock must mirror the server's default: an omitted push key means push.
func TestMockNotificationPushDefault(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantPushed bool
	}{
		{name: "omitted push defaults to true", body: `{"title":"t","body":"b"}`, wantPushed: true},
		{name: "explicit true", body: `{"title":"t","body":"b","push":true}`, wantPushed: true},
		{name: "explicit false", body: `{"title":"t","body":"b","push":false}`, wantPushed: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _, _ := testutil.MockPushWardServer(t)
			resp, err := http.Post(srv.URL+"/notifications", "application/json", strings.NewReader(tt.body))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()

			var got struct {
				Pushed bool `json:"pushed"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
				t.Fatal(err)
			}
			if got.Pushed != tt.wantPushed {
				t.Errorf("got pushed=%v, want %v", got.Pushed, tt.wantPushed)
			}
		})
	}
}

// Encrypted sends carry no readable text, and acknowledge has the server's
// preconditions: an alerting push, and it is what tags and callback_url need.
func TestMockNotificationEncryptedAndAcknowledge(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantStatus int
	}{
		{name: "encrypted alone", body: `{"title":"","body":"","encrypted":"pw1.767c0806.AAAA"}`, wantStatus: 201},
		{name: "encrypted with a title", body: `{"title":"readable","body":"","encrypted":"pw1.767c0806.AAAA"}`, wantStatus: 400},
		{name: "encrypted with a url", body: `{"encrypted":"pw1.767c0806.AAAA","url":"https://x.example"}`, wantStatus: 400},
		{name: "not an envelope", body: `{"encrypted":"sealed"}`, wantStatus: 400},
		{name: "acknowledge defaults", body: `{"title":"t","body":"b","acknowledge":{},"tags":["nas-1"],"callback_url":"https://hooks.example.com/x"}`, wantStatus: 201},
		{name: "acknowledge passive", body: `{"title":"t","body":"b","level":"passive","acknowledge":{}}`, wantStatus: 400},
		{name: "acknowledge without push", body: `{"title":"t","body":"b","push":false,"acknowledge":{}}`, wantStatus: 400},
		{name: "tags without acknowledge", body: `{"title":"t","body":"b","tags":["nas-1"]}`, wantStatus: 400},
		{name: "callback without acknowledge", body: `{"title":"t","body":"b","callback_url":"https://hooks.example.com/x"}`, wantStatus: 400},
		{name: "http callback", body: `{"title":"t","body":"b","acknowledge":{},"callback_url":"http://hooks.example.com/x"}`, wantStatus: 400},
		{name: "callback with userinfo", body: `{"title":"t","body":"b","acknowledge":{},"callback_url":"https://user@hooks.example.com/x"}`, wantStatus: 400},
		{name: "missing title", body: `{"body":"b"}`, wantStatus: 422},
		{name: "missing body", body: `{"title":"t"}`, wantStatus: 422},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _, _ := testutil.MockPushWardServer(t)
			if got := postNotification(t, srv.URL, tt.body); got != tt.wantStatus {
				t.Errorf("got status %d, want %d", got, tt.wantStatus)
			}
		})
	}

	// The client reads the receipt of an acknowledged send.
	srv, _, _ := testutil.MockPushWardServer(t)
	sn, err := pushward.NewClient(srv.URL, "hlk_test").SendNotificationResult(context.Background(), pushward.SendNotificationRequest{
		Title: "t", Body: "b", Acknowledge: &pushward.NotificationAcknowledge{}, Tags: []string{"nas-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !sn.Answerable || sn.Receipt == nil || sn.Receipt.Status != pushward.ReceiptStatusActive || len(sn.Receipt.Tags) != 1 {
		t.Errorf("sent = %+v, receipt %+v", sn, sn.Receipt)
	}
}

func postActivity(t *testing.T, url, body string) int {
	t.Helper()
	resp, err := http.Post(url+"/activities", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// dismissal_ttl is bounded by a different validator on each path, and 0 is a
// legal value where ended_ttl and stale_ttl start at 1 - so the create side
// passing proves nothing about the update side.
func TestValidateDismissalTTL(t *testing.T) {
	for _, tt := range []struct {
		name string
		ttl  int
		ok   bool
	}{
		{"zero removes the card immediately", 0, true},
		{"the 4h ceiling", 14400, true},
		{"negative", -1, false},
		{"past the ceiling", 14401, false},
	} {
		t.Run(tt.name+" on create", func(t *testing.T) {
			srv, _, _ := testutil.MockPushWardServer(t)
			want := 400
			if tt.ok {
				want = 201
			}
			body := `{"slug":"dttl","name":"D TTL","dismissal_ttl":` + strconv.Itoa(tt.ttl) + `}`
			if got := postActivity(t, srv.URL, body); got != want {
				t.Errorf("got status %d, want %d", got, want)
			}
		})
		t.Run(tt.name+" on patch", func(t *testing.T) {
			srv, _, _ := testutil.MockPushWardServer(t)
			createActivity(t, srv.URL, "dttl", "D TTL")
			want := 400
			if tt.ok {
				want = 200
			}
			body := `{"state":"ended","dismissal_ttl":` + strconv.Itoa(tt.ttl) + `}`
			if got := patchActivity(t, srv.URL, "dttl", body); got != want {
				t.Errorf("got status %d, want %d", got, want)
			}
		})
	}
}

// The server reads severity_label on the alert template only, so the cap is
// enforced there and nowhere else.
func TestValidateSeverityLabel(t *testing.T) {
	long := strings.Repeat("x", 41)
	for _, tt := range []struct {
		name       string
		body       string
		wantStatus int
	}{
		{
			name:       "at the cap on alert",
			body:       `{"state":"ongoing","content":{"template":"alert","severity":"warning","severity_label":"` + strings.Repeat("x", 40) + `"}}`,
			wantStatus: 200,
		},
		{
			name:       "past the cap on alert",
			body:       `{"state":"ongoing","content":{"template":"alert","severity":"warning","severity_label":"` + long + `"}}`,
			wantStatus: 400,
		},
		{
			name:       "past the cap on a non-alert template is ignored",
			body:       `{"state":"ongoing","content":{"template":"generic","severity_label":"` + long + `"}}`,
			wantStatus: 200,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv, _, _ := testutil.MockPushWardServer(t)
			createActivity(t, srv.URL, "sev-label", "Severity Label")
			if got := patchActivity(t, srv.URL, "sev-label", tt.body); got != tt.wantStatus {
				t.Errorf("got status %d, want %d", got, tt.wantStatus)
			}
		})
	}
}

// TestValidateSteps_MergedTick drives the mock the way a forge poller does: a
// seed frame that names the template, then ticks that do not. The server
// merges each tick onto the stored content and validates the result, so the
// per-template bounds must hold on the merged content, not on the tick alone.
func TestValidateSteps_MergedTick(t *testing.T) {
	seed := `{"state":"ongoing","content":{"template":"steps","progress":0.2,"current_step":1,"total_steps":3,"step_rows":[1,1,1],"step_labels":["a","b","c"],"step_weights":[1,1,1]}}`
	tests := []struct {
		name       string
		tick       string
		wantStatus int
	}{
		{
			name:       "scalar tick",
			tick:       `{"state":"ongoing","content":{"progress":0.6,"current_step":2,"state":"b"}}`,
			wantStatus: 200,
		},
		{
			name:       "current_step past the stored total",
			tick:       `{"state":"ongoing","content":{"current_step":9}}`,
			wantStatus: 400,
		},
		{
			name:       "step_weights shorter than the stored total",
			tick:       `{"state":"ongoing","content":{"step_weights":[1,2]}}`,
			wantStatus: 400,
		},
		{
			name:       "negative step_weight",
			tick:       `{"state":"ongoing","content":{"step_weights":[-5,1,1]}}`,
			wantStatus: 400,
		},
		{
			// The wedge payloadWeights guards against: the total grows and the
			// stored weights, carried over by the merge, no longer fit it.
			name:       "grown total leaves the stored weights the wrong length",
			tick:       `{"state":"ongoing","content":{"total_steps":4,"current_step":1,"step_rows":[1,1,1,1],"step_labels":["a","b","c","d"]}}`,
			wantStatus: 400,
		},
		{
			name:       "grown total with weights re-sent",
			tick:       `{"state":"ongoing","content":{"total_steps":4,"current_step":1,"step_rows":[1,1,1,1],"step_labels":["a","b","c","d"],"step_weights":[1,1,1,1]}}`,
			wantStatus: 200,
		},
		{
			name:       "null removes the stored weights",
			tick:       `{"state":"ongoing","content":{"total_steps":4,"current_step":1,"step_rows":[1,1,1,1],"step_labels":["a","b","c","d"],"step_weights":null}}`,
			wantStatus: 200,
		},
		{
			name:       "window anchored on a tick",
			tick:       `{"state":"ongoing","content":{"current_step":2,"live_progress":true,"start_date":1700000000,"end_date":1700000300}}`,
			wantStatus: 200,
		},
		{
			name:       "live_progress without a window",
			tick:       `{"state":"ongoing","content":{"current_step":2,"live_progress":true}}`,
			wantStatus: 400,
		},
		{
			name:       "live_progress switched off needs no window",
			tick:       `{"state":"ongoing","content":{"current_step":2,"live_progress":false}}`,
			wantStatus: 200,
		},
		{
			name:       "window that ends before it starts",
			tick:       `{"state":"ongoing","content":{"live_progress":true,"start_date":1700000300,"end_date":1700000000}}`,
			wantStatus: 400,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _, _ := testutil.MockPushWardServer(t)
			createActivity(t, srv.URL, "steps-app", "Steps App")
			if got := patchActivity(t, srv.URL, "steps-app", seed); got != 200 {
				t.Fatalf("seed: got status %d", got)
			}
			if got := patchActivity(t, srv.URL, "steps-app", tt.tick); got != tt.wantStatus {
				t.Errorf("got status %d, want %d", got, tt.wantStatus)
			}
		})
	}
}

// TestValidateSteps_RejectedTickIsNotStored: a patch the mock refuses must not
// change what the next one merges onto, or a single bad tick would poison
// every later one.
func TestValidateSteps_RejectedTickIsNotStored(t *testing.T) {
	srv, _, _ := testutil.MockPushWardServer(t)
	createActivity(t, srv.URL, "steps-app", "Steps App")
	seed := `{"state":"ongoing","content":{"template":"steps","progress":0.2,"current_step":1,"total_steps":3}}`
	if got := patchActivity(t, srv.URL, "steps-app", seed); got != 200 {
		t.Fatalf("seed: got status %d", got)
	}
	bad := `{"state":"ongoing","content":{"total_steps":4,"step_weights":[1]}}`
	if got := patchActivity(t, srv.URL, "steps-app", bad); got != 400 {
		t.Fatalf("bad tick: got status %d, want 400", got)
	}
	// Against the stored total of 3 this is fine; against the rejected 4 with
	// a one-entry weights array it would not be.
	next := `{"state":"ongoing","content":{"current_step":3}}`
	if got := patchActivity(t, srv.URL, "steps-app", next); got != 200 {
		t.Errorf("tick after a rejected one: got status %d, want 200", got)
	}
}

// TestValidateApprovalSteps: step and step_count go together and stay within
// 1 <= step <= step_count <= 10, judged on the merged content, so moving to
// the next question can send step alone.
func TestValidateApprovalSteps(t *testing.T) {
	const options = `"options":[{"id":"yes","title":"Yes"},{"id":"no","title":"No"}]`
	seed := `{"state":"ongoing","content":{"template":"approval","progress":0,"step":1,"step_count":3,` + options + `}}`
	tests := []struct {
		name       string
		tick       string
		wantStatus int
	}{
		{"next step alone", `{"state":"ongoing","content":{"step":2}}`, 200},
		{"last step", `{"state":"ongoing","content":{"step":3}}`, 200},
		{"step past step_count", `{"state":"ongoing","content":{"step":4}}`, 400},
		{"step zero", `{"state":"ongoing","content":{"step":0}}`, 400},
		{"step_count over 10", `{"state":"ongoing","content":{"step_count":11}}`, 400},
		{"step dropped, step_count kept", `{"state":"ongoing","content":{"step":null}}`, 400},
		{"both dropped", `{"state":"ongoing","content":{"step":null,"step_count":null}}`, 200},
		{"steps kept on another template", `{"state":"ongoing","content":{"template":"generic","options":null}}`, 400},
		{"steps dropped on another template", `{"state":"ongoing","content":{"template":"generic","options":null,"step":null,"step_count":null}}`, 200},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _, _ := testutil.MockPushWardServer(t)
			createActivity(t, srv.URL, "approve", "Approve")
			if got := patchActivity(t, srv.URL, "approve", seed); got != 200 {
				t.Fatalf("seed: got status %d", got)
			}
			if got := patchActivity(t, srv.URL, "approve", tt.tick); got != tt.wantStatus {
				t.Errorf("got status %d, want %d", got, tt.wantStatus)
			}
		})
	}
}

// TestValidateApprovalAuthenticationRequired: the flag is a plain bool on
// each option; any other JSON type is refused, like the server's schema.
func TestValidateApprovalAuthenticationRequired(t *testing.T) {
	tests := []struct {
		name       string
		value      string
		wantStatus int
	}{
		{"true", `true`, 200},
		{"false", `false`, 200},
		{"string", `"yes"`, 400},
		{"number", `1`, 400},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _, _ := testutil.MockPushWardServer(t)
			createActivity(t, srv.URL, "approve", "Approve")
			body := `{"state":"ongoing","content":{"template":"approval","progress":0,"options":[{"id":"yes","title":"Yes","authentication_required":` + tt.value + `},{"id":"no","title":"No"}]}}`
			if got := patchActivity(t, srv.URL, "approve", body); got != tt.wantStatus {
				t.Errorf("got status %d, want %d", got, tt.wantStatus)
			}
		})
	}
}

func TestValidateApprovalRejectsAlarm(t *testing.T) {
	srv, _, _ := testutil.MockPushWardServer(t)
	createActivity(t, srv.URL, "approve", "Approve")
	body := `{"state":"ongoing","content":{"template":"approval","progress":0,"end_date":1800000000,"alarm":true,"options":[{"id":"yes","title":"Yes"},{"id":"no","title":"No"}]}}`
	if got := patchActivity(t, srv.URL, "approve", body); got != 400 {
		t.Errorf("got status %d, want 400", got)
	}
}

func TestValidateChecklist(t *testing.T) {
	items := func(n int) string {
		parts := make([]string, n)
		for i := range parts {
			parts[i] = `{"id":"i` + strconv.Itoa(i) + `","label":"Item ` + strconv.Itoa(i) + `"}`
		}
		return `[` + strings.Join(parts, ",") + `]`
	}
	checklist := func(fields string) string {
		return `{"state":"ongoing","content":{"template":"checklist","progress":0,` + fields + `}}`
	}
	label := func(s string) string { return checklist(`"items":[{"id":"a","label":"` + s + `"}]`) }
	id := func(s string) string { return checklist(`"items":[{"id":"` + s + `","label":"A"}]`) }
	tests := []struct {
		name       string
		body       string
		wantStatus int
	}{
		{"happy path", checklist(`"icon":"cart","items":[{"id":"milk","label":"Milk","checked":true},{"id":"eggs","label":"Eggs","checked":false},{"id":"bread","label":"Bread"}]`), 200},
		{"eight items", checklist(`"items":` + items(8)), 200},
		{"no items", checklist(`"items":[]`), 400},
		{"items missing", checklist(`"icon":"cart"`), 400},
		{"nine items", checklist(`"items":` + items(9)), 400},
		{"tick_url on a write is ignored", checklist(`"items":` + items(1) + `,"tick_url":"https://example.com/t?token=x"`), 200},
		{"id of 16", id(strings.Repeat("a", 16)), 200},
		{"id charset", id("A-z_9"), 200},
		{"id empty", id(""), 400},
		{"id of 17", id(strings.Repeat("a", 17)), 400},
		{"id with a dot", id("a.b"), 400},
		{"id with a space", id("a b"), 400},
		{"duplicate id", checklist(`"items":[{"id":"a","label":"A"},{"id":"a","label":"B"}]`), 400},
		{"label empty", label(""), 400},
		{"label of 40 runes", label(strings.Repeat("\u00e9", 40)), 200},
		{"label of 41 runes", label(strings.Repeat("\u00e9", 41)), 400},
		{"checked not a bool", checklist(`"items":[{"id":"a","label":"A","checked":"yes"}]`), 400},
		{"board tiles", checklist(`"items":` + items(1) + `,"tiles":[{"label":"A","value":"1"}]`), 400},
		{"log lines", checklist(`"items":` + items(1) + `,"lines":[{"text":"x"}]`), 400},
		{"approval options", checklist(`"items":` + items(1) + `,"options":[{"id":"yes","title":"Yes"},{"id":"no","title":"No"}]`), 400},
		{"media field", checklist(`"items":` + items(1) + `,"media_title":"Song"`), 400},
		{"clock field", checklist(`"items":` + items(1) + `,"direction":"up"`), 400},
		{"image field", checklist(`"items":` + items(1) + `,"image_url":"https://example.com/a.png"`), 400},
		{"url", checklist(`"items":` + items(1) + `,"url":"https://example.com"`), 400},
		{"secondary_url", checklist(`"items":` + items(1) + `,"secondary_url":"https://example.com"`), 400},
		{"url_action", checklist(`"items":` + items(1) + `,"url_action":{"url":"https://example.com"}`), 400},
		{"secondary_url_action", checklist(`"items":` + items(1) + `,"secondary_url_action":{"url":"https://example.com"}`), 400},
		{"alarm", checklist(`"items":` + items(1) + `,"alarm":false`), 400},
		{"tap_action", checklist(`"items":` + items(1) + `,"tap_action":{"url":"https://example.com"}`), 200},
		{"items on another template", `{"state":"ongoing","content":{"template":"board","progress":0,"tiles":[{"label":"A","value":"1"}],"items":` + items(1) + `}}`, 400},
		{"auto_end false", checklist(`"items":` + items(1) + `,"auto_end":false`), 200},
		{"auto_end not a bool", checklist(`"items":` + items(1) + `,"auto_end":"no"`), 400},
		{"auto_end on another template", `{"state":"ongoing","content":{"template":"generic","progress":0.5,"auto_end":false}}`, 400},
		{"progress and state are the server's", `{"state":"ongoing","content":{"template":"checklist","progress":5,"state":"` + strings.Repeat("s", 300) + `","items":` + items(1) + `}}`, 200},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _, _ := testutil.MockPushWardServer(t)
			createActivity(t, srv.URL, "list", "List")
			if got := patchActivity(t, srv.URL, "list", tt.body); got != tt.wantStatus {
				t.Errorf("got status %d, want %d", got, tt.wantStatus)
			}
		})
	}
}

// TestChecklistSwitchDropsInheritedRows: a slug patched into a checklist loses
// its stored tiles, lines, button slots, alarm and image, media, approval and
// clock fields instead of failing on them, as on the server. The same fields
// sent with the checklist are still rejected (above).
func TestChecklistSwitchDropsInheritedRows(t *testing.T) {
	for name, seed := range map[string]string{
		"board":    `{"state":"ongoing","content":{"template":"board","progress":0,"tiles":[{"label":"A","value":"1"}]}}`,
		"log":      `{"state":"ongoing","content":{"template":"log","progress":0,"lines":[{"text":"x"}]}}`,
		"buttons":  `{"state":"ongoing","content":{"template":"generic","progress":0,"url":"https://example.com","secondary_url":"https://example.com/2","url_action":{"url":"https://example.com"},"secondary_url_action":{"url":"https://example.com/2"}}}`,
		"alarm":    `{"state":"ongoing","content":{"template":"countdown","progress":0,"end_date":1800000000,"alarm":true}}`,
		"image":    `{"state":"ongoing","content":{"template":"generic","progress":0,"end_date":1800000000,"live_progress":true,"image_url":"https://example.com/a.png","image_shape":"circle","image_thumbhash":"1QcSHQRnh493V4dIh4eXh1h4kJUI"}}`,
		"media":    `{"state":"ongoing","content":{"template":"media","progress":0,"media_title":"Song","playback_state":"playing","position_seconds":12,"duration_seconds":200,"volume":0.5,"favorite":true,"controls":{"next":{"url":"https://example.com/next"}}}}`,
		"approval": `{"state":"ongoing","content":{"template":"approval","progress":0,"state":"Ship it?","source":"CI","options":[{"id":"yes","title":"Yes"},{"id":"no","title":"No"}],"details":[{"label":"Branch","value":"main"}]}}`,
		"clock":    `{"state":"ongoing","content":{"template":"countdown","progress":0,"start_date":1700000000,"direction":"up","goal":3600,"show_ruler":true}}`,
	} {
		t.Run(name, func(t *testing.T) {
			srv, _, _ := testutil.MockPushWardServer(t)
			createActivity(t, srv.URL, "list", "List")
			if got := patchActivity(t, srv.URL, "list", seed); got != 200 {
				t.Fatalf("seed: got status %d, want 200", got)
			}
			body := `{"content":{"template":"checklist","items":[{"id":"a","label":"A"}]}}`
			if got := patchActivity(t, srv.URL, "list", body); got != 200 {
				t.Errorf("switch: got status %d, want 200", got)
			}
			// A tick that names no template merges onto the stored checklist.
			if got := patchActivity(t, srv.URL, "list", `{"content":{"subtitle":"today"}}`); got != 200 {
				t.Errorf("follow-up: got status %d, want 200", got)
			}
		})
	}
}

// TestChecklistSwitchAwayDropsItems: a checklist patched into another template
// loses its stored items and auto_end, as on the server, while the same fields
// sent with that other template are rejected (TestValidateChecklist).
func TestChecklistSwitchAwayDropsItems(t *testing.T) {
	srv, _, _ := testutil.MockPushWardServer(t)
	createActivity(t, srv.URL, "list", "List")
	seed := `{"state":"ongoing","content":{"template":"checklist","progress":0,"items":[{"id":"a","label":"A"}],"auto_end":false}}`
	if got := patchActivity(t, srv.URL, "list", seed); got != 200 {
		t.Fatalf("seed: got status %d, want 200", got)
	}
	if got := patchActivity(t, srv.URL, "list", `{"content":{"template":"generic"}}`); got != 200 {
		t.Errorf("switch: got status %d, want 200", got)
	}
}

// TestChecklistStoresDerivedSummary: a checklist stores the checked count as
// progress and state, as on the server, so out-of-range values the caller sent
// are not inherited by a later switch to another template.
func TestChecklistStoresDerivedSummary(t *testing.T) {
	for name, field := range map[string]string{
		"progress": `"progress":5`,
		"state":    `"progress":0,"state":"` + strings.Repeat("x", 257) + `"`,
	} {
		t.Run(name, func(t *testing.T) {
			srv, _, _ := testutil.MockPushWardServer(t)
			createActivity(t, srv.URL, "list", "List")
			seed := `{"state":"ongoing","content":{"template":"checklist",` + field + `,"items":[{"id":"a","label":"A"}]}}`
			if got := patchActivity(t, srv.URL, "list", seed); got != 200 {
				t.Fatalf("seed: got status %d, want 200", got)
			}
			if got := patchActivity(t, srv.URL, "list", `{"content":{"template":"generic"}}`); got != 200 {
				t.Errorf("switch: got status %d, want 200", got)
			}
		})
	}
}

// TestChecklistClient drives a checklist through the client the way a bridge
// would: create, seed, then a patch that relabels and adds items without
// touching their ticks. A duplicate id is refused (the server's 422, the
// mock's 400), and the client fails fast on either.
func TestChecklistClient(t *testing.T) {
	srv, _, _ := testutil.MockPushWardServer(t)
	c := pushward.NewClient(srv.URL, "hlk_test")
	ctx := context.Background()
	if err := c.CreateActivity(ctx, "groceries", "Groceries", 5, 3600, 0); err != nil {
		t.Fatalf("create: %v", err)
	}
	seed := pushward.UpdateRequest{State: pushward.StateOngoing, Content: pushward.Content{
		Template: pushward.TemplateChecklist,
		Icon:     "cart",
		Items: []pushward.ChecklistItem{
			{ID: "milk", Label: "Milk"},
			{ID: "eggs", Label: "Eggs", Checked: pushward.BoolPtr(true)},
		},
	}}
	if err := c.UpdateActivity(ctx, "groceries", seed); err != nil {
		t.Fatalf("seed: %v", err)
	}
	relabel := pushward.PatchRequest{Content: &pushward.ContentPatch{Items: []pushward.ChecklistItem{
		{ID: "milk", Label: "Oat milk"}, {ID: "eggs", Label: "Eggs"}, {ID: "bread", Label: "Bread"},
	}}}
	if err := c.PatchActivity(ctx, "groceries", relabel); err != nil {
		t.Fatalf("patch: %v", err)
	}
	dup := pushward.PatchRequest{Content: &pushward.ContentPatch{Items: []pushward.ChecklistItem{
		{ID: "milk", Label: "Milk"}, {ID: "milk", Label: "More milk"},
	}}}
	var he *pushward.HTTPError
	if err := c.PatchActivity(ctx, "groceries", dup); !errors.As(err, &he) || he.StatusCode != http.StatusBadRequest {
		t.Errorf("duplicate id: err = %v, want a 400 *HTTPError", err)
	}
}

func TestValidateCode(t *testing.T) {
	code := func(fields string) string {
		return `{"state":"ongoing","content":{"template":"code","progress":0,` + fields + `}}`
	}
	withCode := func(s string) string { return code(`"code":"` + s + `"`) }
	withQR := func(s string) string { return code(`"code":"482913","qr":"` + s + `"`) }
	tests := []struct {
		name       string
		body       string
		wantStatus int
	}{
		{"happy path", code(`"code":"482 913","qr":"P|00000000000|482913","subtitle":"Locker WAW123M","icon":"shippingbox.fill","end_date":1800000000,"tap_action":{"url":"https://example.com"}`), 200},
		{"sensitive", code(`"code":"482913","sensitive":true`), 200},
		{"sensitive false", code(`"code":"482913","sensitive":false`), 200},
		{"code of 16 runes", withCode(strings.Repeat("\u00e9", 16)), 200},
		{"code of 17 runes", withCode(strings.Repeat("\u00e9", 17)), 400},
		{"code missing", code(`"subtitle":"Locker"`), 400},
		{"code empty", withCode(""), 400},
		{"code with a newline", withCode(`48\n29`), 400},
		{"code with a line separator", withCode("48\u202829"), 400},
		{"qr of 84 bytes", withQR(strings.Repeat("a", 84)), 200},
		{"qr of 85 bytes", withQR(strings.Repeat("a", 85)), 400},
		{"qr counts bytes, not runes", withQR(strings.Repeat("\u00e9", 43)), 400},
		{"state is the server's", code(`"code":"482913","state":"` + strings.Repeat("x", 257) + `"`), 200},
		{"start_date is the server's", code(`"code":"482913","end_date":1800000000,"start_date":1900000000`), 200},
		{"sensitive not a bool", code(`"code":"482913","sensitive":"yes"`), 400},
		{"url", code(`"code":"482913","url":"https://example.com"`), 400},
		{"secondary_url", code(`"code":"482913","secondary_url":"https://example.com"`), 400},
		{"url_action", code(`"code":"482913","url_action":{"url":"https://example.com"}`), 400},
		{"secondary_url_action", code(`"code":"482913","secondary_url_action":{"url":"https://example.com"}`), 400},
		{"live_progress", code(`"code":"482913","end_date":1800000000,"live_progress":true`), 400},
		{"alarm", code(`"code":"482913","end_date":1800000000,"alarm":true`), 400},
		{"image field", code(`"code":"482913","image_url":"https://example.com/a.png"`), 400},
		{"board tiles", code(`"code":"482913","tiles":[{"label":"A","value":"1"}]`), 400},
		{"queue rows", code(`"code":"482913","rows":[{"label":"A"}]`), 400},
		{"code on another template", `{"state":"ongoing","content":{"template":"generic","progress":0.5,"code":"482913"}}`, 400},
		{"qr on another template", `{"state":"ongoing","content":{"template":"generic","progress":0.5,"qr":"x"}}`, 400},
		{"sensitive on another template", `{"state":"ongoing","content":{"template":"generic","progress":0.5,"sensitive":true}}`, 400},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _, _ := testutil.MockPushWardServer(t)
			createActivity(t, srv.URL, "locker", "Locker")
			if got := patchActivity(t, srv.URL, "locker", tt.body); got != tt.wantStatus {
				t.Errorf("got status %d, want %d", got, tt.wantStatus)
			}
		})
	}
}

func TestValidateQueue(t *testing.T) {
	rows := func(n int) string {
		parts := make([]string, n)
		for i := range parts {
			parts[i] = `{"label":"Job ` + strconv.Itoa(i) + `"}`
		}
		return `[` + strings.Join(parts, ",") + `]`
	}
	queue := func(fields string) string {
		return `{"state":"ongoing","content":{"template":"queue","progress":0,` + fields + `}}`
	}
	row := func(r string) string { return queue(`"rows":[` + r + `]`) }
	tests := []struct {
		name       string
		body       string
		wantStatus int
	}{
		{"happy path", queue(`"icon":"square.stack.3d.up.fill","rows":[{"label":"ubuntu.iso","status":"active","progress":0.4,"value":"12 MB/s"},{"label":"notes.txt","status":"done"},{"label":"backup.tar","status":"pending"},{"label":"photos.zip","status":"failed","progress":0.7}],"row_progress":"ring","order":"status","auto_end":false,"url_action":{"url":"https://example.com"}`), 200},
		{"defaults", queue(`"rows":` + rows(1)), 200},
		{"bar and sender", queue(`"rows":` + rows(1) + `,"row_progress":"bar","order":"sender"`), 200},
		{"eight rows", queue(`"rows":` + rows(8)), 200},
		{"nine rows", queue(`"rows":` + rows(9)), 400},
		{"no rows", queue(`"rows":[]`), 400},
		{"rows missing", queue(`"icon":"tray"`), 400},
		{"label empty", row(`{"label":""}`), 400},
		{"label of 40 runes", row(`{"label":"` + strings.Repeat("\u00e9", 40) + `"}`), 200},
		{"label of 41 runes", row(`{"label":"` + strings.Repeat("\u00e9", 41) + `"}`), 400},
		{"unknown status", row(`{"label":"A","status":"running"}`), 400},
		{"progress 0 and 1", queue(`"rows":[{"label":"A","progress":0},{"label":"B","progress":1}]`), 200},
		{"progress over 1", row(`{"label":"A","progress":1.5}`), 400},
		{"progress below 0", row(`{"label":"A","progress":-0.1}`), 400},
		{"value of 16 runes", row(`{"label":"A","value":"` + strings.Repeat("\u00e9", 16) + `"}`), 200},
		{"value of 17 runes", row(`{"label":"A","value":"` + strings.Repeat("\u00e9", 17) + `"}`), 400},
		{"unknown row_progress", queue(`"rows":` + rows(1) + `,"row_progress":"pie"`), 400},
		{"unknown order", queue(`"rows":` + rows(1) + `,"order":"alpha"`), 400},
		{"progress is the server's", `{"state":"ongoing","content":{"template":"queue","progress":5,"rows":` + rows(1) + `}}`, 200},
		{"board tiles", queue(`"rows":` + rows(1) + `,"tiles":[{"label":"A","value":"1"}]`), 400},
		{"log lines", queue(`"rows":` + rows(1) + `,"lines":[{"text":"x"}]`), 400},
		{"alarm", queue(`"rows":` + rows(1) + `,"end_date":1800000000,"alarm":true`), 400},
		{"live_progress", queue(`"rows":` + rows(1) + `,"end_date":1800000000,"live_progress":true`), 400},
		{"checklist items", queue(`"rows":` + rows(1) + `,"items":[{"id":"a","label":"A"}]`), 400},
		{"image field", queue(`"rows":` + rows(1) + `,"image_url":"https://example.com/a.png"`), 400},
		{"rows on another template", `{"state":"ongoing","content":{"template":"generic","progress":0.5,"rows":` + rows(1) + `}}`, 400},
		{"row_progress on another template", `{"state":"ongoing","content":{"template":"generic","progress":0.5,"row_progress":"ring"}}`, 400},
		{"order on another template", `{"state":"ongoing","content":{"template":"generic","progress":0.5,"order":"status"}}`, 400},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _, _ := testutil.MockPushWardServer(t)
			createActivity(t, srv.URL, "downloads", "Downloads")
			if got := patchActivity(t, srv.URL, "downloads", tt.body); got != tt.wantStatus {
				t.Errorf("got status %d, want %d", got, tt.wantStatus)
			}
		})
	}
}

// TestValidateGaugeThresholds: gauge takes at most 4 thresholds, timeline
// keeps its 5, and a gauge threshold has the timeline's label and color rules.
func TestValidateGaugeThresholds(t *testing.T) {
	marks := func(n int) string {
		parts := make([]string, n)
		for i := range parts {
			parts[i] = `{"value":` + strconv.Itoa(i*10) + `}`
		}
		return `[` + strings.Join(parts, ",") + `]`
	}
	gauge := func(thresholds string) string {
		return `{"state":"ongoing","content":{"template":"gauge","progress":0.5,"value":19.5,"min_value":0,"max_value":40,"thresholds":` + thresholds + `}}`
	}
	tests := []struct {
		name       string
		body       string
		wantStatus int
	}{
		{"gauge target", gauge(`[{"value":21,"label":"Target"}]`), 200},
		{"gauge 4", gauge(marks(4)), 200},
		{"gauge 5", gauge(marks(5)), 400},
		{"gauge out of range is accepted", gauge(`[{"value":99}]`), 200},
		{"gauge label of 13 runes", gauge(`[{"value":21,"label":"` + strings.Repeat("x", 13) + `"}]`), 400},
		{"gauge bad color", gauge(`[{"value":21,"color":"neon"}]`), 400},
		{"timeline 5", `{"state":"ongoing","content":{"template":"timeline","progress":0.5,"value":{"a":1},"thresholds":` + marks(5) + `}}`, 200},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _, _ := testutil.MockPushWardServer(t)
			createActivity(t, srv.URL, "temp", "Temperature")
			if got := patchActivity(t, srv.URL, "temp", tt.body); got != tt.wantStatus {
				t.Errorf("got status %d, want %d", got, tt.wantStatus)
			}
		})
	}
}

// TestCodeAndQueueSwitchDropInherited: a slug patched into a code or queue
// card loses the stored fields that template refuses, and one patched out of
// them loses the code and queue fields, as on the server. A queue keeps its
// buttons. The same fields sent with the patch are still rejected (above).
func TestCodeAndQueueSwitchDropInherited(t *testing.T) {
	const (
		buttons  = `{"state":"ongoing","content":{"template":"generic","progress":0,"end_date":1800000000,"live_progress":true,"url":"https://example.com","url_action":{"url":"https://example.com"},"secondary_url_action":{"url":"https://example.com/2"},"image_url":"https://example.com/a.png"}}`
		board    = `{"state":"ongoing","content":{"template":"board","progress":0,"tiles":[{"label":"A","value":"1"}]}}`
		alarm    = `{"state":"ongoing","content":{"template":"countdown","progress":0,"end_date":1800000000,"alarm":true}}`
		list     = `{"state":"ongoing","content":{"template":"checklist","progress":0,"items":[{"id":"a","label":"A"}]}}`
		code     = `{"state":"ongoing","content":{"template":"code","progress":0,"code":"482913","qr":"x","sensitive":true}}`
		queue    = `{"state":"ongoing","content":{"template":"queue","progress":0,"rows":[{"label":"A"}],"row_progress":"ring","order":"status","auto_end":false}}`
		toCode   = `{"content":{"template":"code","code":"482913"}}`
		toQueue  = `{"content":{"template":"queue","rows":[{"label":"A"}]}}`
		toGauge  = `{"content":{"template":"gauge","value":1,"min_value":0,"max_value":2}}`
		codeTick = `{"content":{"code":"735190"}}`
	)
	for name, steps := range map[string][]string{
		"generic to code":    {buttons, toCode, codeTick},
		"board to code":      {board, toCode},
		"countdown to code":  {alarm, toCode},
		"checklist to code":  {list, toCode},
		"queue to code":      {queue, toCode},
		"generic to queue":   {buttons, toQueue, `{"content":{"rows":[{"label":"A","status":"done"}]}}`},
		"board to queue":     {board, toQueue},
		"countdown to queue": {alarm, toQueue},
		"code to queue":      {code, toQueue},
		"code to gauge":      {code, toGauge},
		"queue to gauge":     {queue, toGauge},
	} {
		t.Run(name, func(t *testing.T) {
			srv, _, _ := testutil.MockPushWardServer(t)
			createActivity(t, srv.URL, "card", "Card")
			for i, body := range steps {
				if got := patchActivity(t, srv.URL, "card", body); got != 200 {
					t.Fatalf("step %d: got status %d, want 200", i, got)
				}
			}
		})
	}
}

// TestGaugeSwitchDropsOverCapThresholds: a switch from a timeline with 5
// thresholds to a gauge (cap 4) clears the inherited set, as on the server;
// 5 thresholds sent with the switch are still refused.
func TestGaugeSwitchDropsOverCapThresholds(t *testing.T) {
	const timeline = `{"state":"ongoing","content":{"template":"timeline","progress":0.5,"value":{"a":1},"thresholds":[{"value":0},{"value":1},{"value":2},{"value":3},{"value":4}]}}`
	for name, tt := range map[string]struct {
		body string
		want int
	}{
		"inherited 5 dropped": {`{"content":{"template":"gauge","value":1,"min_value":0,"max_value":2}}`, 200},
		"sent 5 refused":      {`{"content":{"template":"gauge","value":1,"min_value":0,"max_value":2,"thresholds":[{"value":0},{"value":1},{"value":2},{"value":3},{"value":4}]}}`, 400},
	} {
		t.Run(name, func(t *testing.T) {
			srv, _, _ := testutil.MockPushWardServer(t)
			createActivity(t, srv.URL, "temp", "Temperature")
			if got := patchActivity(t, srv.URL, "temp", timeline); got != 200 {
				t.Fatalf("seed: got status %d, want 200", got)
			}
			if got := patchActivity(t, srv.URL, "temp", tt.body); got != tt.want {
				t.Errorf("switch: got status %d, want %d", got, tt.want)
			}
		})
	}
}

// TestNewCodeDropsInheritedExtras: a changed code, or a switch into code,
// drops the stored qr and end_date it does not send, as on the server; the
// same code keeps them. The end_date is read back through a switch to generic
// with live_progress, which needs one.
func TestNewCodeDropsInheritedExtras(t *testing.T) {
	const (
		code    = `{"state":"ongoing","content":{"template":"code","progress":0,"code":"482913","qr":"x","end_date":1800000000}}`
		generic = `{"state":"ongoing","content":{"template":"generic","progress":0,"end_date":1800000000}}`
		probe   = `{"content":{"template":"generic","live_progress":true}}`
	)
	for name, tt := range map[string]struct {
		seed, patch string
		want        int
	}{
		"new code drops end_date":    {code, `{"content":{"code":"735190"}}`, 400},
		"new code sends end_date":    {code, `{"content":{"code":"735190","end_date":1800000600}}`, 200},
		"same code keeps end_date":   {code, `{"content":{"code":"482913"}}`, 200},
		"tick without code keeps it": {code, `{"content":{"subtitle":"Locker"}}`, 200},
		"switch into code drops it":  {generic, `{"content":{"template":"code","code":"482913"}}`, 400},
	} {
		t.Run(name, func(t *testing.T) {
			srv, _, _ := testutil.MockPushWardServer(t)
			createActivity(t, srv.URL, "locker", "Locker")
			for i, body := range []string{tt.seed, tt.patch} {
				if got := patchActivity(t, srv.URL, "locker", body); got != 200 {
					t.Fatalf("step %d: got status %d, want 200", i, got)
				}
			}
			if got := patchActivity(t, srv.URL, "locker", probe); got != tt.want {
				t.Errorf("probe: got status %d, want %d", got, tt.want)
			}
		})
	}
}

// TestCodeAndQueueStoreDerivedSummary: a code or queue card stores the
// server's progress and state (and a code card no caller start_date), so a
// caller's out-of-range values are not inherited by a later switch to another
// template.
func TestCodeAndQueueStoreDerivedSummary(t *testing.T) {
	long := `"state":"` + strings.Repeat("x", 257) + `"`
	for name, seed := range map[string]string{
		"code progress":   `{"state":"ongoing","content":{"template":"code","progress":5,"code":"482913"}}`,
		"code state":      `{"state":"ongoing","content":{"template":"code","progress":0,` + long + `,"code":"482913"}}`,
		"code start_date": `{"state":"ongoing","content":{"template":"code","progress":0,"code":"482913","end_date":1800000000,"start_date":1900000000}}`,
		"queue progress":  `{"state":"ongoing","content":{"template":"queue","progress":5,"rows":[{"label":"A"}]}}`,
		"queue state":     `{"state":"ongoing","content":{"template":"queue","progress":0,` + long + `,"rows":[{"label":"A"}]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			srv, _, _ := testutil.MockPushWardServer(t)
			createActivity(t, srv.URL, "card", "Card")
			if got := patchActivity(t, srv.URL, "card", seed); got != 200 {
				t.Fatalf("seed: got status %d, want 200", got)
			}
			if got := patchActivity(t, srv.URL, "card", `{"content":{"template":"generic"}}`); got != 200 {
				t.Errorf("switch: got status %d, want 200", got)
			}
		})
	}
}

// TestCodeAndQueueClient sends both templates through the client types, so
// their wire names are the ones the mock (and the server) read.
func TestCodeAndQueueClient(t *testing.T) {
	srv, _, _ := testutil.MockPushWardServer(t)
	c := pushward.NewClient(srv.URL, "hlk_test")
	ctx := context.Background()
	for _, slug := range []string{"locker", "downloads"} {
		if err := c.CreateActivity(ctx, slug, slug, 5, 3600, 0); err != nil {
			t.Fatalf("create %s: %v", slug, err)
		}
	}
	end := time.Now().Add(10 * time.Minute).Unix()
	if err := c.UpdateActivity(ctx, "locker", pushward.UpdateRequest{State: pushward.StateOngoing, Content: pushward.Content{
		Template: pushward.TemplateCode, Code: "482 913", QR: pushward.StringPtr("P|486|482913"), Sensitive: pushward.BoolPtr(true), EndDate: &end,
	}}); err != nil {
		t.Fatalf("code: %v", err)
	}
	if err := c.PatchActivity(ctx, "locker", pushward.PatchRequest{Content: &pushward.ContentPatch{Code: pushward.StringPtr("735190")}}); err != nil {
		t.Fatalf("code patch: %v", err)
	}
	// The README's rotation: a new code with its own qr and end_date.
	rotate := pushward.PatchRequest{Content: &pushward.ContentPatch{Code: pushward.StringPtr("735 190"), QR: pushward.StringPtr("P|00000000000|735190"), EndDate: pushward.Int64Ptr(end + 60)}}
	if err := c.PatchActivity(ctx, "locker", rotate); err != nil {
		t.Fatalf("code rotation: %v", err)
	}
	ring := pushward.QueueRowProgressRing
	if err := c.UpdateActivity(ctx, "downloads", pushward.UpdateRequest{State: pushward.StateOngoing, Content: pushward.Content{
		Template: pushward.TemplateQueue,
		Rows: []pushward.QueueRow{
			{Label: "ubuntu.iso", Progress: pushward.Float64Ptr(0.4), Value: "12 MB/s"},
			{Label: "notes.txt", Status: pushward.QueueRowDone},
		},
		Order: pushward.QueueOrderStatus, AutoEnd: pushward.BoolPtr(false),
	}}); err != nil {
		t.Fatalf("queue: %v", err)
	}
	if err := c.PatchActivity(ctx, "downloads", pushward.PatchRequest{Content: &pushward.ContentPatch{RowProgress: &ring}}); err != nil {
		t.Fatalf("queue patch: %v", err)
	}
	bad := pushward.PatchRequest{Content: &pushward.ContentPatch{Rows: []pushward.QueueRow{{Label: "x", Status: "running"}}}}
	var he *pushward.HTTPError
	if err := c.PatchActivity(ctx, "downloads", bad); !errors.As(err, &he) || he.StatusCode != http.StatusBadRequest {
		t.Errorf("unknown status: err = %v, want a 400 *HTTPError", err)
	}
}
