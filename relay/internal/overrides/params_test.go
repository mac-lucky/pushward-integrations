package overrides

import (
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
)

// TestParamsMatchParse feeds sample values to both the documented schema and
// Parse: a value the schema allows must parse, and one it refuses must be an
// error. The samples leave out what Parse forgives on top (spaces, empty
// channels items, 1 and 0 for the booleans).
func TestParamsMatchParse(t *testing.T) {
	params := map[string]*huma.Param{}
	for _, p := range append(Params(), TemplateParam(), WidgetParam()) {
		params[p.Name] = p
	}
	cases := map[string][]string{
		"channels":   {"activity", "notification", "activity,notification", "notification,activity", "activity,activity", "", ",", "sms", "activity,sms", "activity notification"},
		"priority":   {"0", "5", "10", "-1", "11", "x", "1.5"},
		"level":      {"passive", "active", "time-sensitive", "critical", "0", "1", "2", "3", "4", "loud", ""},
		"ack":        {"true", "false", "yes"},
		"ack_repeat": {"30", "300", "3600", "29", "3601", "x"},
		"ack_expire": {"60", "3600", "10800", "59", "10801", "x"},
		"retract":    {"true", "false", "maybe"},
		"template":   {"queue", "steps", ""},
		"widget":     {"health", "a", "A_b-9", strings.Repeat("a", 128), strings.Repeat("a", 129), "-x", "_x", "a b", ""},
	}
	if len(cases) != len(params) {
		t.Fatalf("cases cover %d params, the document lists %d", len(cases), len(params))
	}
	for name, values := range cases {
		p := params[name]
		if p == nil {
			t.Fatalf("no documented param %q", name)
		}
		for _, v := range values {
			q := url.Values{name: {v}}
			if strings.HasPrefix(name, "ack_") {
				q.Set("ack", "1")
			}
			_, err := Parse(q)
			if allowed := schemaAllows(p.Schema, v); allowed != (err == nil) {
				t.Errorf("?%s=%q: schema allows it %v, Parse error %v", name, v, allowed, err)
			}
		}
	}
}

// schemaAllows reports whether raw, sent as a query value, satisfies s.
func schemaAllows(s *huma.Schema, raw string) bool {
	switch s.Type {
	case huma.TypeInteger:
		n, err := strconv.Atoi(raw)
		return err == nil && float64(n) >= *s.Minimum && float64(n) <= *s.Maximum
	case huma.TypeBoolean:
		return raw == "true" || raw == "false"
	}
	if s.Enum != nil && !slices.Contains(s.Enum, any(raw)) {
		return false
	}
	return s.Pattern == "" || regexp.MustCompile(s.Pattern).MatchString(raw)
}
