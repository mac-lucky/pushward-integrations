package widgets

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/mac-lucky/pushward-integrations/grafana/internal/config"
	"github.com/mac-lucky/pushward-integrations/shared/pushward"
	sharedwidgets "github.com/mac-lucky/pushward-integrations/shared/widgets"
)

const upPayload = `{"status":"success","data":{"resultType":"vector","result":[
	{"metric":{"__name__":"up","instance":"web-2"},"value":[1700000000,"1"]},
	{"metric":{"__name__":"up","instance":"web-1"},"value":[1700000000,"0"]},
	{"metric":{"__name__":"up","instance":"db"},"value":[1700000000,"0.5"]},
	{"metric":{"__name__":"up","instance":"gone"},"value":[1700000000,"NaN"]},
	{"metric":{"__name__":"up","job":"node"},"value":[1700000000,"1"]}]}}`

func TestChecksSource(t *testing.T) {
	mc, closeSrv := newPromStub(upPayload)
	defer closeSrv()
	src, err := NewChecksSource(mc, config.ChecksConfig{
		Query: "up", LabelTemplate: "{{.instance}}",
		CriticalBelow: pushward.Float64Ptr(0.5), WarningBelow: pushward.Float64Ptr(1),
	})
	if err != nil {
		t.Fatal(err)
	}
	checks, err := src.Checks(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// Sorted by label; the series without an instance falls back to its key,
	// and the NaN one is left out.
	want := []pushward.WidgetCheck{
		{Label: "db", Severity: pushward.SeverityWarning},
		{Label: "node", Severity: pushward.SeveritySuccess},
		{Label: "web-1", Severity: pushward.SeverityCritical},
		{Label: "web-2", Severity: pushward.SeveritySuccess},
	}
	if !slices.Equal(checks, want) {
		t.Errorf("checks =\n%+v\nwant\n%+v", checks, want)
	}
}

func TestChecksSource_LabelCutAndNoData(t *testing.T) {
	mc, closeSrv := newPromStub(instantPayload)
	defer closeSrv()
	src, err := NewChecksSource(mc, config.ChecksConfig{Query: "users", LabelTemplate: strings.Repeat("x", 40) + "{{.instance}}", CriticalBelow: pushward.Float64Ptr(1)})
	if err != nil {
		t.Fatal(err)
	}
	checks, err := src.Checks(context.Background())
	if err != nil || len(checks) != 1 || len([]rune(checks[0].Label)) != pushward.MaxWidgetCheckLabelRune {
		t.Errorf("checks = %+v, %v, want one label cut to 32", checks, err)
	}

	empty, closeEmpty := newPromStub(instantEmptyPayload)
	defer closeEmpty()
	src, _ = NewChecksSource(empty, config.ChecksConfig{Query: "up", CriticalBelow: pushward.Float64Ptr(1)})
	if _, err := src.Checks(context.Background()); !errors.Is(err, sharedwidgets.ErrNoData) {
		t.Errorf("err = %v, want ErrNoData", err)
	}
	if _, err := NewChecksSource(empty, config.ChecksConfig{Query: "up", LabelTemplate: "{{.instance"}); err == nil {
		t.Error("a broken label_template was accepted")
	}
}

func TestBuildSpecsAttachesChecksSource(t *testing.T) {
	specs, err := BuildSpecs([]config.WidgetConfig{{
		Slug: "nodes", Template: "status", Checks: &config.ChecksConfig{Query: "up", CriticalBelow: pushward.Float64Ptr(1)},
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if specs[0].ChecksSource == nil || specs[0].Source != nil {
		t.Errorf("spec = %+v, want only a ChecksSource", specs[0])
	}
}
