package testutil_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/mac-lucky/pushward-integrations/shared/pushward"
	"github.com/mac-lucky/pushward-integrations/shared/testutil"
)

func createActivity(t *testing.T, url, slug, name string) {
	t.Helper()
	body := fmt.Sprintf(`{"slug":%q,"name":%q}`, slug, name)
	resp, err := http.Post(url+"/activities", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 201 {
		t.Fatalf("setup: create activity got %d", resp.StatusCode)
	}
}

func TestCreateActivity(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantStatus int
	}{
		{
			name:       "valid create",
			body:       `{"slug":"my-app","name":"My App"}`,
			wantStatus: 201,
		},
		{
			name:       "missing slug",
			body:       `{"name":"My App"}`,
			wantStatus: 400,
		},
		{
			name:       "missing name",
			body:       `{"slug":"my-app-2"}`,
			wantStatus: 400,
		},
		{
			name:       "invalid slug with special chars",
			body:       `{"slug":"my app!@#","name":"Bad Slug"}`,
			wantStatus: 400,
		},
		{
			name:       "priority out of range",
			body:       `{"slug":"priority-11","name":"P11","priority":11}`,
			wantStatus: 400,
		},
		{
			name:       "ended_ttl zero",
			body:       `{"slug":"ttl-zero","name":"TTL Zero","ended_ttl":0}`,
			wantStatus: 400,
		},
		{
			name:       "ended_ttl too large",
			body:       `{"slug":"ttl-big","name":"TTL Big","ended_ttl":3000000}`,
			wantStatus: 400,
		},
		{
			name:       "stale_ttl zero",
			body:       `{"slug":"stale-zero","name":"Stale Zero","stale_ttl":0}`,
			wantStatus: 400,
		},
		{
			name:       "stale_ttl too large",
			body:       `{"slug":"stale-big","name":"Stale Big","stale_ttl":3000000}`,
			wantStatus: 400,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _, _ := testutil.MockPushWardServer(t)
			resp, err := http.Post(srv.URL+"/activities", "application/json", strings.NewReader(tt.body))
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != tt.wantStatus {
				t.Errorf("got status %d, want %d", resp.StatusCode, tt.wantStatus)
			}
		})
	}
}

// POST /activities is an upsert - the server returns 201 on duplicate slug
// with X-Resource-Action: updated, rather than 409.
func TestCreateActivity_DuplicateSlug_Upserts(t *testing.T) {
	srv, _, _ := testutil.MockPushWardServer(t)
	createActivity(t, srv.URL, "dup-slug", "First")

	body := `{"slug":"dup-slug","name":"Second"}`
	resp, err := http.Post(srv.URL+"/activities", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 201 {
		t.Errorf("got status %d, want 201", resp.StatusCode)
	}
	if action := resp.Header.Get("X-Resource-Action"); action != "updated" {
		t.Errorf("got X-Resource-Action %q, want %q", action, "updated")
	}
}

func TestUpdateActivity(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantStatus int
	}{
		{
			name:       "valid generic update",
			body:       `{"state":"ongoing","content":{"template":"generic","progress":0.5}}`,
			wantStatus: 200,
		},
		{
			name:       "valid alert with severity critical",
			body:       `{"state":"ongoing","content":{"template":"alert","progress":0.0,"severity":"critical"}}`,
			wantStatus: 200,
		},
		{
			name:       "alert with invalid severity error",
			body:       `{"state":"ongoing","content":{"template":"alert","progress":0.0,"severity":"error"}}`,
			wantStatus: 400,
		},
		{
			name:       "alert with missing severity",
			body:       `{"state":"ongoing","content":{"template":"alert","progress":0.0}}`,
			wantStatus: 400,
		},
		{
			name:       "invalid state",
			body:       `{"state":"INVALID","content":{"template":"generic","progress":0.0}}`,
			wantStatus: 400,
		},
		{
			name:       "invalid template",
			body:       `{"state":"ongoing","content":{"template":"unknown","progress":0.0}}`,
			wantStatus: 400,
		},
		{
			name:       "progress out of range",
			body:       `{"state":"ongoing","content":{"template":"generic","progress":1.5}}`,
			wantStatus: 400,
		},
		{
			name:       "invalid color",
			body:       `{"state":"ongoing","content":{"template":"generic","progress":0.5,"accent_color":"neon"}}`,
			wantStatus: 400,
		},
		{
			name:       "url missing scheme",
			body:       `{"state":"ongoing","content":{"template":"generic","progress":0.5,"url":"example.com/page"}}`,
			wantStatus: 400,
		},
		{
			name:       "steps missing total_steps",
			body:       `{"state":"ongoing","content":{"template":"steps","progress":0.5,"current_step":1}}`,
			wantStatus: 400,
		},
		{
			name:       "steps current_step exceeds total_steps",
			body:       `{"state":"ongoing","content":{"template":"steps","progress":0.5,"current_step":5,"total_steps":3}}`,
			wantStatus: 400,
		},
		{
			name:       "countdown missing end_date",
			body:       `{"state":"ongoing","content":{"template":"countdown","progress":0.5}}`,
			wantStatus: 400,
		},
		{
			name:       "gauge missing value",
			body:       `{"state":"ongoing","content":{"template":"gauge","progress":0.5,"min_value":0,"max_value":100}}`,
			wantStatus: 400,
		},
		{
			name:       "gauge value out of range",
			body:       `{"state":"ongoing","content":{"template":"gauge","progress":0.5,"value":150,"min_value":0,"max_value":100}}`,
			wantStatus: 400,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _, _ := testutil.MockPushWardServer(t)
			createActivity(t, srv.URL, "test-app", "Test App")

			req, err := http.NewRequest(http.MethodPatch, srv.URL+"/activities/test-app", strings.NewReader(tt.body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != tt.wantStatus {
				t.Errorf("got status %d, want %d", resp.StatusCode, tt.wantStatus)
			}
		})
	}
}

func TestUpdateActivity_NonExistentSlug(t *testing.T) {
	srv, _, _ := testutil.MockPushWardServer(t)

	body := `{"state":"ongoing","content":{"template":"generic","progress":0.5}}`
	req, err := http.NewRequest(http.MethodPatch, srv.URL+"/activities/no-such-app", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Errorf("got status %d, want 404", resp.StatusCode)
	}
}

func TestUnknownRoute_Passthrough(t *testing.T) {
	srv, _, _ := testutil.MockPushWardServer(t)

	resp, err := http.Get(srv.URL + "/some/unknown/path")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("got status %d, want 200", resp.StatusCode)
	}
}

func TestSendNotification_AnswerableForURLlessSilentAction(t *testing.T) {
	srv, _, _ := testutil.MockPushWardServer(t)
	c := pushward.NewClient(srv.URL, "hlk_test")

	for _, tc := range []struct {
		name   string
		action pushward.NotificationAction
		want   bool
	}{
		{"url-less reply", pushward.NotificationAction{ID: "r", Title: "Reply", TextInput: true}, true},
		{"url-less foreground", pushward.NotificationAction{ID: "o", Title: "Open", Foreground: true}, false},
		{"own webhook", pushward.NotificationAction{ID: "w", Title: "Ack", URL: "https://hooks.example.com/ack"}, false},
	} {
		sn, err := c.SendNotificationResult(context.Background(), pushward.SendNotificationRequest{
			Title: "t", Body: "b", Actions: []pushward.NotificationAction{tc.action},
		})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if sn.Answerable != tc.want {
			t.Errorf("%s: answerable = %v, want %v", tc.name, sn.Answerable, tc.want)
		}
	}
}

func TestAPICallRecording(t *testing.T) {
	srv, calls, mu := testutil.MockPushWardServer(t)

	createActivity(t, srv.URL, "rec-app", "Recorded App")

	body := `{"state":"ongoing","content":{"template":"generic","progress":0.5}}`
	req, err := http.NewRequest(http.MethodPatch, srv.URL+"/activities/rec-app", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	recorded := testutil.GetCalls(calls, mu)
	if len(recorded) != 2 {
		t.Fatalf("expected 2 recorded calls, got %d", len(recorded))
	}

	if recorded[0].Method != "POST" || recorded[0].Path != "/activities" {
		t.Errorf("call[0]: got %s %s, want POST /activities", recorded[0].Method, recorded[0].Path)
	}

	var createBody map[string]interface{}
	if err := json.Unmarshal(recorded[0].Body, &createBody); err != nil {
		t.Fatalf("failed to unmarshal call[0] body: %v", err)
	}
	if createBody["slug"] != "rec-app" {
		t.Errorf("call[0] slug: got %v, want rec-app", createBody["slug"])
	}

	if recorded[1].Method != "PATCH" || recorded[1].Path != "/activities/rec-app" {
		t.Errorf("call[1]: got %s %s, want PATCH /activities/rec-app", recorded[1].Method, recorded[1].Path)
	}
}

// TestUpdateActivity_MergesOntoTheStoredContent pins the server's merge-patch
// semantics as the mock reproduces them: a later PATCH without a template is
// validated against the template the first one established, and a re-created
// slug starts over.
func TestUpdateActivity_MergesOntoTheStoredContent(t *testing.T) {
	srv, _, _ := testutil.MockPushWardServer(t)
	createActivity(t, srv.URL, "merge-app", "Merge App")
	patch := func(body string) int {
		t.Helper()
		req, err := http.NewRequest(http.MethodPatch, srv.URL+"/activities/merge-app", strings.NewReader(body))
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
	if got := patch(`{"state":"ongoing","content":{"template":"gauge","progress":0.5,"value":50,"min_value":0,"max_value":100}}`); got != 200 {
		t.Fatalf("seed: got %d", got)
	}
	// A gauge rule, reached without naming the template.
	if got := patch(`{"state":"ongoing","content":{"value":150}}`); got != 400 {
		t.Errorf("out-of-range value on a template-less tick: got %d, want 400", got)
	}
	if got := patch(`{"state":"ongoing","content":{"value":75}}`); got != 200 {
		t.Errorf("in-range value: got %d, want 200", got)
	}
	// Re-creating the slug resets the content: the first patch after it must
	// carry a whole gauge again, and a bare value has no template to be a
	// gauge under.
	createActivity(t, srv.URL, "merge-app", "Merge App")
	if got := patch(`{"state":"ongoing","content":{"value":150}}`); got != 200 {
		t.Errorf("value on a fresh slug with no template: got %d, want 200", got)
	}
}

func TestCreateWidget_Validation(t *testing.T) {
	cases := []struct {
		name string
		body string
		want int
	}{
		{"status with checks", `{"slug":"health","name":"Health","content":{"template":"status","severity":"critical","checks":[{"label":"web","severity":"critical"},{"label":"db","severity":"success"}]}}`, 201},
		{"progress with segments", `{"slug":"disks","name":"Disks","content":{"template":"progress","value":1,"segments":4}}`, 201},
		{"checks off status", `{"slug":"h","name":"H","content":{"template":"value","checks":[{"label":"web","severity":"success"}]}}`, 422},
		{"21 checks", `{"slug":"h","name":"H","content":{"template":"status","checks":[` + strings.TrimSuffix(strings.Repeat(`{"label":"x","severity":"success"},`, 21), ",") + `]}}`, 422},
		{"blank check label", `{"slug":"h","name":"H","content":{"template":"status","checks":[{"label":"  ","severity":"success"}]}}`, 422},
		{"33-rune check label", `{"slug":"h","name":"H","content":{"template":"status","checks":[{"label":"` + strings.Repeat("x", 33) + `","severity":"success"}]}}`, 422},
		{"severity case", `{"slug":"h","name":"H","content":{"template":"status","checks":[{"label":"web","severity":"Critical"}]}}`, 422},
		{"segments on gauge 11", `{"slug":"g","name":"G","content":{"template":"gauge","segments":11}}`, 422},
		{"segments on status", `{"slug":"g","name":"G","content":{"template":"status","segments":4}}`, 422},
		{"bad slug", `{"slug":"-x","name":"X","content":{"template":"status"}}`, 422},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv, calls, mu := testutil.MockPushWardServer(t)
			resp, err := http.Post(srv.URL+"/widgets", "application/json", strings.NewReader(c.body))
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != c.want {
				t.Errorf("status = %d, want %d", resp.StatusCode, c.want)
			}
			if n := testutil.CountPath(testutil.GetCalls(calls, mu), "/widgets"); n != 1 {
				t.Errorf("recorded %d widget calls, want 1", n)
			}
		})
	}
}

func TestCreateWidget_Status(t *testing.T) {
	srv, _, _ := testutil.MockPushWardServerWith(t, testutil.MockOptions{WidgetStatus: http.StatusForbidden})
	err := pushward.NewClient(srv.URL, "hlk_test").CreateWidget(context.Background(), pushward.CreateWidgetRequest{
		Slug: "health", Name: "Health", Content: pushward.WidgetContent{Template: pushward.WidgetTemplateStatus},
	})
	var herr *pushward.HTTPError
	if !errors.As(err, &herr) || herr.StatusCode != http.StatusForbidden {
		t.Fatalf("err = %v, want a 403 HTTPError", err)
	}
}

// A PATCH needs the widget to exist, merges onto it and drops a key sent as
// null; GET reads back what is held.
func TestUpdateWidget_MergesOntoStored(t *testing.T) {
	srv, _, _ := testutil.MockPushWardServer(t)
	cl, ctx := pushward.NewClient(srv.URL, "hlk_test"), context.Background()
	patch := pushward.UpdateWidgetRequest{Content: &pushward.WidgetContent{Label: "2 of 2 OK"}, ClearContent: []string{"subtitle"}}
	var herr *pushward.HTTPError
	if err := cl.UpdateWidget(ctx, "health", patch); !errors.As(err, &herr) || herr.StatusCode != http.StatusNotFound {
		t.Fatalf("PATCH before create: err = %v, want a 404", err)
	}
	if err := cl.CreateWidget(ctx, pushward.CreateWidgetRequest{
		Slug: "health", Name: "Health",
		Content: pushward.WidgetContent{Template: pushward.WidgetTemplateStatus, Label: "1 of 2 OK", Subtitle: "web"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := cl.UpdateWidget(ctx, "health", patch); err != nil {
		t.Fatal(err)
	}
	got, err := cl.GetWidget(ctx, "health")
	if err != nil {
		t.Fatal(err)
	}
	if c := got.Content; got.Name != "Health" || c.Template != pushward.WidgetTemplateStatus || c.Label != "2 of 2 OK" || c.Subtitle != "" {
		t.Errorf("widget = %+v, want the label patched and the subtitle gone", got)
	}
	bad := pushward.UpdateWidgetRequest{Content: &pushward.WidgetContent{Checks: []pushward.WidgetCheck{{Label: " ", Severity: pushward.SeverityCritical}}}}
	if err := cl.UpdateWidget(ctx, "health", bad); !errors.As(err, &herr) || herr.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("PATCH with a blank check label: err = %v, want a 422", err)
	}
}
