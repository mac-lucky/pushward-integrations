package config

import (
	"strings"
	"testing"

	"github.com/mac-lucky/pushward-integrations/shared/pushward"
)

func TestValidateWidgets_Segments(t *testing.T) {
	bounds := WidgetContentConfig{MinValue: pushward.Float64Ptr(0), MaxValue: pushward.Float64Ptr(4)}
	for _, tc := range []struct {
		template string
		segments int
		wantErr  string
	}{
		{"progress", 4, ""},
		{"gauge", 2, ""},
		{"gauge", 10, ""},
		{"progress", 1, "content.segments must be between 2 and 10, got 1"},
		{"gauge", 11, "content.segments must be between 2 and 10, got 11"},
		{"value", 4, `content.segments is only available for templates "progress" and "gauge", not "value"`},
	} {
		c := bounds
		c.Segments = pushward.IntPtr(tc.segments)
		ws := []WidgetConfig{{Slug: "disks", Template: tc.template, Query: "up", Content: c}}
		err := validateWidgets(ws)
		if tc.wantErr == "" {
			if err != nil {
				t.Errorf("%s %d: %v", tc.template, tc.segments, err)
			} else if got := ws[0].Content.ToWidgetContent().Segments; got == nil || *got != tc.segments {
				t.Errorf("%s %d: segments on the wire = %v", tc.template, tc.segments, got)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%s %d: err = %v, want %q", tc.template, tc.segments, err, tc.wantErr)
		}
	}
}

func TestValidateWidgets_Checks(t *testing.T) {
	one := pushward.Float64Ptr(1)
	ok := func() WidgetConfig {
		return WidgetConfig{
			Slug: "nodes", Template: "status", StaleAfter: pushward.IntPtr(300),
			Checks: &ChecksConfig{Query: `up{job="node"}`, LabelTemplate: "{{.instance}}", CriticalBelow: one},
		}
	}
	if err := validateWidgets([]WidgetConfig{ok()}); err != nil {
		t.Fatalf("valid checks widget: %v", err)
	}
	for name, tc := range map[string]struct {
		edit    func(*WidgetConfig)
		wantErr string
	}{
		"on value":         {func(w *WidgetConfig) { w.Template = "value" }, `checks is only available for template "status", not "value"`},
		"on default value": {func(w *WidgetConfig) { w.Template = "" }, `checks is only available for template "status", not "value"`},
		"with query":       {func(w *WidgetConfig) { w.Query = "up" }, "checks replaces"},
		"with query_all":   {func(w *WidgetConfig) { w.QueryAll, w.SlugTemplate = "up", "n-{{.i}}" }, "checks replaces"},
		"no query":         {func(w *WidgetConfig) { w.Checks.Query = "" }, "checks.query is required"},
		"no threshold":     {func(w *WidgetConfig) { w.Checks.CriticalBelow = nil }, "at least one of critical_below"},
		"label_template":   {func(w *WidgetConfig) { w.LabelTemplate = "{{.Value}}" }, "checks.label_template"},
	} {
		w := ok()
		tc.edit(&w)
		if err := validateWidgets([]WidgetConfig{w}); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.wantErr)
		}
	}
}

func TestChecksSeverity(t *testing.T) {
	c := ChecksConfig{CriticalBelow: pushward.Float64Ptr(1), WarningAbove: pushward.Float64Ptr(80), CriticalAbove: pushward.Float64Ptr(95)}
	for v, want := range map[float64]string{
		0:  pushward.SeverityCritical,
		1:  pushward.SeveritySuccess,
		80: pushward.SeveritySuccess,
		81: pushward.SeverityWarning,
		96: pushward.SeverityCritical,
	} {
		if got := c.Severity(v); got != want {
			t.Errorf("Severity(%g) = %q, want %q", v, got, want)
		}
	}
}

// parseWidgetsJSON refuses unknown keys, so the env-var form needs the new
// ones decoded too.
func TestParseWidgetsJSON_SegmentsAndChecks(t *testing.T) {
	ws, err := parseWidgetsJSON(`[
		{"slug":"disks","template":"progress","query":"up","content":{"min_value":0,"max_value":4,"segments":4}},
		{"slug":"nodes","template":"status","stale_after":300,"checks":{"query":"up","label_template":"{{.instance}}","critical_below":1,"warning_above":0.5,"critical_above":2,"warning_below":0.1}}]`)
	if err != nil {
		t.Fatalf("parseWidgetsJSON: %v", err)
	}
	if err := validateWidgets(ws); err != nil {
		t.Fatalf("validateWidgets: %v", err)
	}
	c := ws[1].Checks
	if *ws[0].Content.Segments != 4 || c.LabelTemplate != "{{.instance}}" || *c.CriticalBelow != 1 || *c.WarningAbove != 0.5 || *c.CriticalAbove != 2 || *c.WarningBelow != 0.1 {
		t.Errorf("decoded %+v %+v", ws[0].Content, c)
	}
}
