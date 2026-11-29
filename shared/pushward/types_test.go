package pushward

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"
)

// TestClampStepShape pins the bounds that froze pushward-grafana-plugin's card in
// production: "e2e test grafana-enterprise@nightly" is 35 runes against a bound of
// 32, and the server rejects the WHOLE payload rather than the offending entry.
func TestClampStepShape(t *testing.T) {
	rows, labels := ClampStepShape(
		[]int{0, 1, 11, 10},
		[]string{"Build", "e2e test grafana-enterprise@nightly", "", "Unit Tests"},
	)

	if want := []int{MinStepRows, 1, MaxStepRows, 10}; !reflect.DeepEqual(rows, want) {
		t.Errorf("rows = %v, want %v", rows, want)
	}
	wantLabels := []string{"Build", "e2e test grafana-enterprise@nigh", "", "Unit Tests"}
	if !reflect.DeepEqual(labels, wantLabels) {
		t.Errorf("labels = %q, want %q", labels, wantLabels)
	}
	for i, l := range labels {
		if n := utf8.RuneCountInString(l); n > MaxStepLabelLen {
			t.Errorf("labels[%d] is %d runes, over the bound of %d", i, n, MaxStepLabelLen)
		}
	}
}

// TestClampStepShapeBoundary covers the off-by-one: the bound is inclusive, so a
// label of exactly MaxStepLabelLen must come back whole. Truncating it would
// corrupt text the server would have accepted.
func TestClampStepShapeBoundary(t *testing.T) {
	exact := strings.Repeat("e", MaxStepLabelLen)
	_, got := ClampStepShape([]int{1}, []string{exact})
	if got[0] != exact {
		t.Errorf("a %d-rune label was truncated to %q", MaxStepLabelLen, got[0])
	}
}

// TestClampStepShapeKeepsGroupsDistinct pins that the clamp is cosmetic. Two
// labels differing only past the bound read alike afterwards, but folding them
// into one entry would under-count total_steps and mis-attribute progress.
func TestClampStepShapeKeepsGroupsDistinct(t *testing.T) {
	_, pair := ClampStepShape([]int{1, 1}, []string{
		"e2e test grafana-enterprise@nightly-a", "e2e test grafana-enterprise@nightly-b",
	})
	if len(pair) != 2 {
		t.Fatalf("clamping changed the step count: %q", pair)
	}
	if pair[0] != pair[1] {
		t.Errorf("expected both to clamp to the same prefix, got %q", pair)
	}
}

// TestClampStepShapeEmpty pins that an empty shape stays empty rather than
// growing entries the caller never had; omitempty then drops the field.
func TestClampStepShapeEmpty(t *testing.T) {
	rows, labels := ClampStepShape(nil, nil)
	if len(rows) != 0 || len(labels) != 0 {
		t.Errorf("ClampStepShape(nil, nil) = %v, %q, want empty", rows, labels)
	}
}

// TestPatchRequest_TTLFieldsOmittedWhenNil is the omitempty guard for the
// patch-body TTLs: dismissal_ttl is a pointer so an explicit 0 travels, while
// the other two must stay absent rather than resetting a server-side value.
func TestPatchRequest_TTLFieldsOmittedWhenNil(t *testing.T) {
	body, err := json.Marshal(PatchRequest{State: "ended", DismissalTTL: IntPtr(0)})
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatal(err)
	}
	if raw["dismissal_ttl"] != float64(0) {
		t.Errorf("expected dismissal_ttl 0 on the wire, got %v", raw["dismissal_ttl"])
	}
	for _, absent := range []string{"ended_ttl", "stale_ttl"} {
		if _, ok := raw[absent]; ok {
			t.Errorf("%s must be absent when nil", absent)
		}
	}
}

// TestMediaWireNames pins the snake_case keys of the media template on both
// Content and ContentPatch, and that an empty patch leaks none of them: a nil
// pointer without omitempty would marshal as null and delete the stored value
// under merge-patch.
func TestMediaWireNames(t *testing.T) {
	controls := &MediaControls{
		Previous:   &TapAction{URL: "https://ha.example/prev"},
		PlayPause:  &TapAction{URL: "https://ha.example/toggle"},
		Play:       &TapAction{URL: "https://ha.example/play"},
		Pause:      &TapAction{URL: "https://ha.example/pause"},
		Next:       &TapAction{URL: "https://ha.example/next"},
		Stop:       &TapAction{URL: "https://ha.example/stop"},
		Favorite:   &TapAction{URL: "https://ha.example/fav"},
		VolumeDown: &TapAction{URL: "https://ha.example/vdown"},
		VolumeUp:   &TapAction{URL: "https://ha.example/vup"},
		Extra:      []TapAction{{URL: "spotify://queue", Icon: "list.bullet"}},
	}
	wantMedia := []string{
		"controls", "duration_seconds", "favorite", "media_title", "playback_state",
		"position_at", "position_seconds", "volume",
	}
	wantControls := []string{
		"extra", "favorite", "next", "pause", "play", "play_pause", "previous", "stop",
		"volume_down", "volume_up",
	}

	full := Content{
		Template:        TemplateMedia,
		MediaTitle:      "Snooze",
		PlaybackState:   PlaybackPlaying,
		PositionSeconds: Float64Ptr(47.5),
		DurationSeconds: Float64Ptr(214),
		PositionAt:      Int64Ptr(1755500000),
		Volume:          Float64Ptr(0.35),
		Favorite:        BoolPtr(true),
		Controls:        controls,
	}
	patch := ContentPatch{
		MediaTitle:      StringPtr("Snooze"),
		PlaybackState:   func() *PlaybackState { s := PlaybackPaused; return &s }(),
		PositionSeconds: Float64Ptr(47.5),
		DurationSeconds: Float64Ptr(214),
		PositionAt:      Int64Ptr(1755500000),
		Volume:          Float64Ptr(0.35),
		Favorite:        BoolPtr(true),
		Controls:        controls,
	}
	for name, v := range map[string]any{"Content": full, "ContentPatch": patch} {
		got := jsonKeys(t, v)
		for _, k := range wantMedia {
			if !got[k] {
				t.Errorf("%s: media key %q missing from %v", name, k, sortedKeys(got))
			}
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(mustJSON(t, v), &raw); err != nil {
			t.Fatal(err)
		}
		var ctrl map[string]json.RawMessage
		if err := json.Unmarshal(raw["controls"], &ctrl); err != nil {
			t.Fatalf("%s: controls: %v", name, err)
		}
		if got := sortedKeys(setOf(ctrl)); !reflect.DeepEqual(got, wantControls) {
			t.Errorf("%s: controls keys = %v, want %v", name, got, wantControls)
		}
	}

	empty := jsonKeys(t, ContentPatch{})
	for _, k := range wantMedia {
		if empty[k] {
			t.Errorf("empty ContentPatch leaks %q (missing omitempty)", k)
		}
	}
	// A partly filled controls object omits its unset slots too, so a patch
	// touching one button preserves the others server-side.
	one := jsonKeys(t, MediaControls{Stop: &TapAction{URL: "https://ha.example/stop"}})
	if got := sortedKeys(one); !reflect.DeepEqual(got, []string{"stop"}) {
		t.Errorf("MediaControls{Stop} keys = %v, want [stop]", got)
	}
}

// TestContentPatchEmptyMarshalsToEmptyObject is the whole-struct form of the
// omitempty rule: a zero ContentPatch must serialize as {} or a future field
// without omitempty would send null and delete the stored value under
// merge-patch.
func TestContentPatchEmptyMarshalsToEmptyObject(t *testing.T) {
	if got := string(mustJSON(t, ContentPatch{})); got != "{}" {
		t.Errorf("json.Marshal(ContentPatch{}) = %s, want {}", got)
	}
}

// TestApprovalWireNames pins the snake_case keys of the approval template on
// both Content and ContentPatch, and that an empty patch leaks none of them
// (the TestMediaWireNames rule: a nil pointer without omitempty marshals as
// null and deletes the stored value under merge-patch). Answer is Content-only
// on purpose - it is server-owned, decoded for polling, never patchable.
func TestApprovalWireNames(t *testing.T) {
	options := []ApprovalOption{
		{
			ID: "send", Title: "Send", Style: ApprovalStylePrimary, Icon: "paperplane.fill",
			URL: "https://ha.example/approve", Foreground: true, Method: "POST",
			Headers: map[string]string{"Authorization": "Bearer k"}, Body: `{"go":true}`,
			AuthenticationRequired: true,
		},
		{ID: "deny", Title: "Deny"},
	}
	details := []ApprovalDetail{{Label: "To", Value: "ops@example.com"}}
	wantApproval := []string{"details", "on_expire", "options", "source", "step", "step_count"}

	full := Content{
		Template:  TemplateApproval,
		State:     "Ship it?",
		Options:   options,
		Source:    "Agent",
		Details:   details,
		OnExpire:  "deny",
		Answer:    &ApprovalAnswer{Option: "send", At: 1755500000, By: "user"},
		Step:      IntPtr(1),
		StepCount: IntPtr(3),
	}
	patch := ContentPatch{
		Options:   options,
		Source:    StringPtr("Agent"),
		Details:   details,
		OnExpire:  StringPtr("deny"),
		Step:      IntPtr(2),
		StepCount: IntPtr(3),
	}
	for name, v := range map[string]any{"Content": full, "ContentPatch": patch} {
		got := jsonKeys(t, v)
		for _, k := range wantApproval {
			if !got[k] {
				t.Errorf("%s: approval key %q missing from %v", name, k, sortedKeys(got))
			}
		}
	}
	if !jsonKeys(t, full)["answer"] {
		t.Error("Content must expose the server-recorded answer")
	}

	// An option's own keys, one row per form.
	var wire struct {
		Options []map[string]json.RawMessage `json:"options"`
	}
	if err := json.Unmarshal(mustJSON(t, full), &wire); err != nil {
		t.Fatal(err)
	}
	wantOptionKeys := [][]string{
		// Mode A carries every routing field; foreground marshals here even
		// though the server 422s it on an http(s) url (it is live for custom
		// schemes).
		{"authentication_required", "body", "foreground", "headers", "icon", "id", "method", "style", "title", "url"},
		{"id", "title"}, // mode B: with no URL of its own, no routing field travels
	}
	for i, want := range wantOptionKeys {
		if got := sortedKeys(setOf(wire.Options[i])); !reflect.DeepEqual(got, want) {
			t.Errorf("options[%d] keys = %v, want %v", i, got, want)
		}
	}

	empty := jsonKeys(t, ContentPatch{})
	for _, k := range wantApproval {
		if empty[k] {
			t.Errorf("empty ContentPatch leaks %q (missing omitempty)", k)
		}
	}
	// jsonKeys on a zero struct can only see missing omitempty tags, so assert
	// field absence structurally: ContentPatch must have no answer field at all.
	for _, f := range reflect.VisibleFields(reflect.TypeOf(ContentPatch{})) {
		if f.Name == "Answer" || strings.HasPrefix(f.Tag.Get("json"), "answer") {
			t.Error("ContentPatch must not carry an answer field: the answer is server-owned")
		}
	}
}

// TestApprovalOptionAuthenticationRequiredRoundTrip: a bridge that reads an
// activity and re-sends its options must keep the unlock gate, and an
// ungated option must not send the key at all.
func TestApprovalOptionAuthenticationRequiredRoundTrip(t *testing.T) {
	for _, on := range []bool{true, false} {
		in := ApprovalOption{ID: "send", Title: "Send", AuthenticationRequired: on}
		raw := mustJSON(t, in)
		if got := jsonKeys(t, in)["authentication_required"]; got != on {
			t.Errorf("on=%v: key present = %v in %s", on, got, raw)
		}
		var back ApprovalOption
		if err := json.Unmarshal(raw, &back); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(back, in) {
			t.Errorf("on=%v: round trip = %+v, want %+v", on, back, in)
		}
	}
}

// TestTimerWireNames pins the countdown clock keys on Content and ContentPatch.
// A resume is paused:false, so the pointer has to carry false onto the wire
// instead of omitting it.
func TestTimerWireNames(t *testing.T) {
	up := CountdownUp
	full := Content{Template: TemplateTimer, Direction: CountdownUp, Goal: IntPtr(7200), ShowRuler: BoolPtr(false), Paused: BoolPtr(false)}
	patch := ContentPatch{Direction: &up, Goal: IntPtr(7200), ShowRuler: BoolPtr(false), Paused: BoolPtr(false)}
	want := `"direction":"up","goal":7200,"show_ruler":false,"paused":false`
	for name, v := range map[string]any{"Content": full, "ContentPatch": patch} {
		if got := string(mustJSON(t, v)); !strings.Contains(got, want) {
			t.Errorf("%s = %s, want it to contain %s", name, got, want)
		}
	}
	empty := jsonKeys(t, ContentPatch{})
	for _, k := range []string{"direction", "goal", "show_ruler", "paused"} {
		if empty[k] || jsonKeys(t, Content{})[k] {
			t.Errorf("an unset %q must stay off the wire", k)
		}
	}
	// goal comes back from the server as integer seconds.
	var back Content
	if err := json.Unmarshal([]byte(`{"template":"countdown","direction":"up","goal":5400,"paused_at":1755500000}`), &back); err != nil {
		t.Fatal(err)
	}
	if back.Direction != CountdownUp || back.Goal == nil || *back.Goal != 5400 {
		t.Errorf("decoded %+v", back)
	}
}

// TestCompactTrailingWireNames pins the trailing-ear keys on Content and
// ContentPatch, and that an unset one stays off the wire (a null would clear
// the stored value under merge-patch).
func TestCompactTrailingWireNames(t *testing.T) {
	full := Content{Template: TemplateSteps, CompactLabel: "A359", CompactTrailingLabel: "GA", CompactTrailingIcon: "airplane.departure"}
	patch := ContentPatch{CompactTrailingLabel: StringPtr("GA"), CompactTrailingIcon: StringPtr("airplane.departure")}
	want := `"compact_trailing_label":"GA","compact_trailing_icon":"airplane.departure"`
	for name, v := range map[string]any{"Content": full, "ContentPatch": patch} {
		if got := string(mustJSON(t, v)); !strings.Contains(got, want) {
			t.Errorf("%s = %s, want it to contain %s", name, got, want)
		}
	}
	for _, k := range []string{"compact_trailing_label", "compact_trailing_icon"} {
		if jsonKeys(t, ContentPatch{})[k] || jsonKeys(t, Content{})[k] {
			t.Errorf("an unset %q must stay off the wire", k)
		}
	}
	// An empty string is how a patch clears the slot back to the template's
	// own value, so it has to reach the server rather than be dropped.
	if got := string(mustJSON(t, ContentPatch{CompactTrailingLabel: StringPtr("")})); got != `{"compact_trailing_label":""}` {
		t.Errorf("clearing patch = %s", got)
	}
}

// TestChecklistWireNames: a nil Checked stays off the wire (on PATCH that is
// what keeps the stored tick), an explicit false still travels, and tick_url
// is decoded from a read but has no patch field.
func TestChecklistWireNames(t *testing.T) {
	items := []ChecklistItem{
		{ID: "milk", Label: "Milk", Checked: BoolPtr(true)},
		{ID: "eggs", Label: "Eggs", Checked: BoolPtr(false)},
		{ID: "bread", Label: "Bread"},
	}
	want := `"items":[{"id":"milk","label":"Milk","checked":true},{"id":"eggs","label":"Eggs","checked":false},{"id":"bread","label":"Bread"}]`
	for name, v := range map[string]any{
		"Content":      Content{Template: TemplateChecklist, Items: items},
		"ContentPatch": ContentPatch{Items: items},
	} {
		if got := string(mustJSON(t, v)); !strings.Contains(got, want) {
			t.Errorf("%s = %s, want it to contain %s", name, got, want)
		}
	}
	if jsonKeys(t, ContentPatch{})["items"] || jsonKeys(t, Content{})["items"] {
		t.Error("an unset items list must stay off the wire")
	}
	// auto_end: nil is the server default and stays off; false must travel.
	if jsonKeys(t, ContentPatch{})["auto_end"] || jsonKeys(t, Content{})["auto_end"] {
		t.Error("an unset auto_end must stay off the wire")
	}
	for name, v := range map[string]any{
		"Content":      Content{Template: TemplateChecklist, Items: items, AutoEnd: BoolPtr(false)},
		"ContentPatch": ContentPatch{AutoEnd: BoolPtr(false)},
	} {
		if got := string(mustJSON(t, v)); !strings.Contains(got, `"auto_end":false`) {
			t.Errorf("%s = %s, want auto_end false on the wire", name, got)
		}
	}

	var back Content
	raw := `{"template":"checklist","items":[{"id":"milk","label":"Milk","checked":true},{"id":"bread","label":"Bread"}],"tick_url":"https://api.example/t?token=abc"}`
	if err := json.Unmarshal([]byte(raw), &back); err != nil {
		t.Fatal(err)
	}
	wantItems := []ChecklistItem{{ID: "milk", Label: "Milk", Checked: BoolPtr(true)}, {ID: "bread", Label: "Bread"}}
	if !reflect.DeepEqual(back.Items, wantItems) {
		t.Errorf("items = %+v, want %+v", back.Items, wantItems)
	}
	if back.TickURL != "https://api.example/t?token=abc" {
		t.Errorf("tick_url = %q", back.TickURL)
	}
	for _, f := range reflect.VisibleFields(reflect.TypeOf(ContentPatch{})) {
		if strings.HasPrefix(f.Tag.Get("json"), "tick_url") {
			t.Error("ContentPatch must not carry tick_url: it is server-owned")
		}
	}
}

// TestCodeAndQueueWireNames pins the server's snake_case keys for the code
// and queue templates on both write shapes, keeps every one of them off the
// wire when unset, and lets an explicit sensitive false and a zero row
// progress travel.
func TestCodeAndQueueWireNames(t *testing.T) {
	rows := []QueueRow{
		{Label: "ubuntu.iso", Status: QueueRowActive, Progress: Float64Ptr(0), Value: "12 MB/s"},
		{Label: "notes.txt", Status: QueueRowDone},
		{Label: "backup.tar"},
	}
	wantRows := `"rows":[{"label":"ubuntu.iso","status":"active","progress":0,"value":"12 MB/s"},{"label":"notes.txt","status":"done"},{"label":"backup.tar"}]`
	ring, byStatus := QueueRowProgressRing, QueueOrderStatus
	for name, tc := range map[string]struct {
		v    any
		want []string
	}{
		"Content code": {
			Content{Template: TemplateCode, Code: "482 913", QR: StringPtr("P|486|482913"), Sensitive: BoolPtr(false)},
			[]string{`"template":"code"`, `"code":"482 913"`, `"qr":"P|486|482913"`, `"sensitive":false`},
		},
		// An explicit empty qr travels, so the QR can come off an unchanged code.
		"Content code clears qr": {
			Content{Template: TemplateCode, Code: "735190", QR: StringPtr(""), EndDate: Int64Ptr(1800000000)},
			[]string{`"code":"735190"`, `"qr":""`, `"end_date":1800000000`},
		},
		"ContentPatch code": {
			ContentPatch{Code: StringPtr("735190"), QR: StringPtr(""), EndDate: Int64Ptr(1800000000), Sensitive: BoolPtr(true)},
			[]string{`"code":"735190"`, `"qr":""`, `"end_date":1800000000`, `"sensitive":true`},
		},
		"Content queue": {
			Content{Template: TemplateQueue, Rows: rows, RowProgress: QueueRowProgressRing, Order: QueueOrderStatus, AutoEnd: BoolPtr(false)},
			[]string{`"template":"queue"`, wantRows, `"row_progress":"ring"`, `"order":"status"`, `"auto_end":false`},
		},
		"ContentPatch queue": {
			ContentPatch{Rows: rows, RowProgress: &ring, Order: &byStatus},
			[]string{wantRows, `"row_progress":"ring"`, `"order":"status"`},
		},
	} {
		got := string(mustJSON(t, tc.v))
		for _, w := range tc.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s = %s, want it to contain %s", name, got, w)
			}
		}
	}
	for _, k := range []string{"code", "qr", "sensitive", "rows", "row_progress", "order"} {
		if jsonKeys(t, Content{})[k] || jsonKeys(t, ContentPatch{})[k] {
			t.Errorf("an unset %s must stay off the wire", k)
		}
	}

	var back Content
	raw := `{"template":"queue","rows":[{"label":"a","status":"failed","progress":0.4,"value":"3/7"}],"row_progress":"bar","order":"sender"}`
	if err := json.Unmarshal([]byte(raw), &back); err != nil {
		t.Fatal(err)
	}
	want := []QueueRow{{Label: "a", Status: QueueRowFailed, Progress: Float64Ptr(0.4), Value: "3/7"}}
	if !reflect.DeepEqual(back.Rows, want) || back.RowProgress != QueueRowProgressBar || back.Order != QueueOrderSender {
		t.Errorf("decoded queue = %+v / %q / %q", back.Rows, back.RowProgress, back.Order)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func jsonKeys(t *testing.T, v any) map[string]bool {
	t.Helper()
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(mustJSON(t, v), &raw); err != nil {
		t.Fatal(err)
	}
	return setOf(raw)
}

func setOf(m map[string]json.RawMessage) map[string]bool {
	out := make(map[string]bool, len(m))
	for k := range m {
		out[k] = true
	}
	return out
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// TestOpenURLOnTap_OnlyWhenSet: false stays off the wire, so existing senders
// send the same body; true reaches both the send and the scheduled body.
func TestOpenURLOnTap_OnlyWhenSet(t *testing.T) {
	raw, err := json.Marshal(SendNotificationRequest{Title: "t", Body: "b", URL: "https://example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `open_url_on_tap`) {
		t.Errorf("unset: %s, want no open_url_on_tap", raw)
	}
	for name, body := range map[string]any{
		"notify":   SendNotificationRequest{Title: "t", Body: "b", URL: "https://example.com", OpenURLOnTap: true},
		"schedule": ScheduleNotificationRequest{SendNotificationRequest: SendNotificationRequest{Title: "t", Body: "b", URL: "https://example.com", OpenURLOnTap: true}},
	} {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"open_url_on_tap":true`) {
			t.Errorf("%s: %s, want open_url_on_tap true", name, raw)
		}
	}
}

// TestTarget_OmittedWhenNil: an unset target must stay off the wire on every
// body that carries one; a null would clear an activity's stored target.
func TestTarget_OmittedWhenNil(t *testing.T) {
	for name, body := range map[string]any{
		"create":   CreateActivityRequest{Slug: "s", Name: "n"},
		"update":   UpdateRequest{State: "ONGOING"},
		"patch":    PatchRequest{State: "ONGOING"},
		"notify":   SendNotificationRequest{Title: "t", Body: "b"},
		"schedule": ScheduleNotificationRequest{SendNotificationRequest: SendNotificationRequest{Title: "t", Body: "b"}},
	} {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), `"target"`) {
			t.Errorf("%s: %s, want no target", name, raw)
		}
	}
	raw, err := json.Marshal(ScheduleNotificationRequest{SendNotificationRequest: SendNotificationRequest{
		Title: "t", Body: "b", Target: &OrgTargetRequest{Members: []string{"u-1"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"target":{"members":["u-1"]}`) {
		t.Errorf("schedule with target: %s", raw)
	}
}

func TestClampQueueRows(t *testing.T) {
	in := []QueueRow{
		{Label: strings.Repeat("a", 41), Value: strings.Repeat("v", 17), Status: QueueRowFailed},
		{Label: "short", Value: "1 GB"},
	}
	got := ClampQueueRows(in)
	if utf8.RuneCountInString(got[0].Label) != MaxQueueRowLabelRunes || utf8.RuneCountInString(got[0].Value) != MaxQueueRowValueRunes {
		t.Errorf("row 0 = %+v, want label and value cut to %d and %d", got[0], MaxQueueRowLabelRunes, MaxQueueRowValueRunes)
	}
	if got[0].Status != QueueRowFailed || got[1] != in[1] {
		t.Errorf("got %+v, want status and the short row kept", got)
	}
	if len(in[0].Label) != 41 {
		t.Error("ClampQueueRows changed its input")
	}
}

func TestSummarizeChecks(t *testing.T) {
	cases := []struct {
		checks        []WidgetCheck
		severity, lbl string
	}{
		{nil, "", ""},
		{[]WidgetCheck{{"a", SeveritySuccess}, {"b", SeverityInfo}}, SeverityInfo, "2 of 2 OK"},
		{[]WidgetCheck{{"a", SeveritySuccess}, {"b", SeverityWarning}, {"c", SeverityCritical}}, SeverityCritical, "1 of 3 OK"},
		{[]WidgetCheck{{"a", SeverityWarning}, {"b", SeveritySuccess}}, SeverityWarning, "1 of 2 OK"},
	}
	for _, c := range cases {
		sev, lbl := SummarizeChecks(c.checks)
		if sev != c.severity || lbl != c.lbl {
			t.Errorf("SummarizeChecks(%v) = %q, %q, want %q, %q", c.checks, sev, lbl, c.severity, c.lbl)
		}
	}
}
