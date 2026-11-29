package pushward

import "fmt"

const (
	SeverityCritical = "critical"
	SeverityWarning  = "warning"
	SeverityInfo     = "info"
	// SeveritySuccess is a widget severity (WidgetContent.Severity and
	// WidgetCheck); the alert template takes the other three.
	SeveritySuccess = "success"
)

// SeverityColor returns the accent color for a Grafana alert severity level.
func SeverityColor(severity string) string {
	switch severity {
	case "critical":
		return ColorRed
	case "warning":
		return ColorOrange
	case "info":
		return ColorBlue
	default:
		return ColorOrange
	}
}

// SeverityIcon returns the SF Symbol icon name for a Grafana alert severity level.
// The defaultIcon is used for the "warning" and unknown severity levels.
func SeverityIcon(severity, defaultIcon string) string {
	switch severity {
	case "critical":
		return "exclamationmark.octagon.fill"
	case "info":
		return "info.circle.fill"
	default:
		return defaultIcon
	}
}

// checkRank orders widget severities from worst to best.
var checkRank = map[string]int{SeverityCritical: 0, SeverityWarning: 1, SeverityInfo: 2, SeveritySuccess: 3}

// CheckRank is a widget severity's place from worst (critical, 0) to best
// (success, 3), for sorting checks; an unknown severity sorts after success.
func CheckRank(severity string) int {
	if r, ok := checkRank[severity]; ok {
		return r
	}
	return len(checkRank)
}

// SummarizeChecks returns the widget-level severity and label a status widget
// sends with its checks, which is all app versions from before checks draw:
// the worst check's severity and "<healthy> of <all> OK", where success and
// info count as healthy, like the counter the newer apps draw. Both are empty
// for no checks.
func SummarizeChecks(checks []WidgetCheck) (severity, label string) {
	if len(checks) == 0 {
		return "", ""
	}
	healthy := 0
	severity = checks[0].Severity
	for _, c := range checks {
		if CheckRank(c.Severity) < CheckRank(severity) {
			severity = c.Severity
		}
		if c.Severity == SeveritySuccess || c.Severity == SeverityInfo {
			healthy++
		}
	}
	return severity, fmt.Sprintf("%d of %d OK", healthy, len(checks))
}
