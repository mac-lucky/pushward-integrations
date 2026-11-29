package widgets

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"text/template"
	"time"

	"github.com/mac-lucky/pushward-integrations/grafana/internal/config"
	"github.com/mac-lucky/pushward-integrations/grafana/internal/metrics"
	"github.com/mac-lucky/pushward-integrations/shared/pushward"
	"github.com/mac-lucky/pushward-integrations/shared/text"
	sharedwidgets "github.com/mac-lucky/pushward-integrations/shared/widgets"
)

// ChecksSource makes one check of a status widget per series of a query,
// sorted by label so each mark keeps its place from poll to poll.
type ChecksSource struct {
	client *metrics.Client
	cfg    config.ChecksConfig
	label  *template.Template // nil: the series key names the check
}

// NewChecksSource parses the label template up front, so a typo fails at
// startup rather than on the first poll.
func NewChecksSource(client *metrics.Client, cfg config.ChecksConfig) (*ChecksSource, error) {
	s := &ChecksSource{client: client, cfg: cfg}
	if cfg.LabelTemplate != "" {
		tpl, err := template.New("checks").Option("missingkey=zero").Parse(cfg.LabelTemplate)
		if err != nil {
			return nil, fmt.Errorf("checks.label_template: %w", err)
		}
		s.label = tpl
	}
	return s, nil
}

// Checks implements shared/widgets.ChecksSource. A series with no number this
// tick (NaN, Inf) is left out rather than shown as healthy.
func (s *ChecksSource) Checks(ctx context.Context) ([]pushward.WidgetCheck, error) {
	points, err := s.client.QueryInstantAll(ctx, s.cfg.Query, time.Now())
	if err != nil {
		return nil, err
	}
	checks := make([]pushward.WidgetCheck, 0, len(points))
	for _, p := range points {
		v := p.Point.Value
		if math.IsNaN(v) || math.IsInf(v, 0) {
			continue
		}
		checks = append(checks, pushward.WidgetCheck{Label: s.labelFor(p.Labels), Severity: s.cfg.Severity(v)})
	}
	if len(checks) == 0 {
		return nil, sharedwidgets.ErrNoData
	}
	slices.SortStableFunc(checks, func(a, b pushward.WidgetCheck) int { return strings.Compare(a.Label, b.Label) })
	return checks, nil
}

func (s *ChecksSource) labelFor(labels map[string]string) string {
	if s.label != nil {
		var buf bytes.Buffer
		if s.label.Execute(&buf, labels) == nil {
			if l := strings.TrimSpace(buf.String()); l != "" {
				return text.TruncateHard(l, pushward.MaxWidgetCheckLabelRune)
			}
		}
	}
	return metrics.SeriesKey(labels, "")
}
