package overrides

import (
	"fmt"
	"maps"
	"slices"

	"github.com/danielgtaylor/huma/v2"
)

// Params documents the query parameters Parse reads on every webhook route,
// for the OpenAPI document. The schemas come from the values and bounds Parse
// checks, so the two stay in step. They are documentation only: Parse still
// reads the raw query, and the middleware answers a bad value with its 400.
// Each call returns new values, one set per operation.
func Params() []*huma.Param {
	levelEnum := make([]any, 0, len(levels))
	for _, l := range slices.Sorted(maps.Keys(levels)) {
		levelEnum = append(levelEnum, l)
	}
	surface := "(" + ChannelActivity + "|" + ChannelNotification + ")"
	return []*huma.Param{
		// Parse also trims spaces around each item and skips empty ones.
		query("channels", "Comma-separated delivery surfaces the request may use, "+ChannelActivity+" and "+ChannelNotification+
			" (default both). With "+ChannelNotification+" alone no Live Activity is created or updated; with "+ChannelActivity+
			" alone no push notification is sent.",
			&huma.Schema{Type: huma.TypeString, Pattern: "^" + surface + "(," + surface + ")*$"}),
		query("priority", "Priority of the Live Activity the request creates, instead of the provider's configured one.",
			intRange(0, 10)),
		query("level", "Interruption level of every notification the request sends: passive (0), active (1), time-sensitive (2) or critical (3).",
			&huma.Schema{Type: huma.TypeString, Enum: levelEnum}),
		query("ack", "true makes an alert's push repeat until someone acknowledges it or ack_expire runs out; the resolve stops it. "+
			"Grafana, Uptime Kuma, Gatus, Komodo, TrueNAS and universal-route alerts. Not with level=passive.",
			&huma.Schema{Type: huma.TypeBoolean}),
		query("ack_repeat", fmt.Sprintf("Seconds between the repeats of an acknowledged alert, default %d. Needs ack=true.", DefaultAckRepeat),
			intRange(minAckRepeat, maxAckRepeat)),
		query("ack_expire", fmt.Sprintf("Seconds an acknowledged alert keeps repeating while nobody acknowledges it, default %d. Needs ack=true.", DefaultAckExpire),
			intRange(minAckExpire, maxAckExpire)),
		query("retract", "true takes a resolved alert's push back off the devices instead of sending a Resolved push over it. "+
			"When the retract fails or reaches no device, the Resolved push goes out as usual.",
			&huma.Schema{Type: huma.TypeBoolean}),
	}
}

// TemplateParam documents ?template= for a route that draws the queue card.
func TemplateParam() *huma.Param {
	return query("template", TemplateQueue+" draws the card as a queue, one row per job or guest, instead of steps. "+
		"Needs PushWard 1.34.0 on iOS or 1.8.0 on Android.",
		&huma.Schema{Type: huma.TypeString, Enum: []any{TemplateQueue}})
}

// WidgetParam documents ?widget= for a route that feeds a health widget.
func WidgetParam() *huma.Param {
	return query("widget", "Slug of a status widget that also gets one mark per check at the severity of its last event. "+
		"channels does not hold it back.",
		&huma.Schema{Type: huma.TypeString, Pattern: widgetSlug.String()})
}

func query(name, doc string, s *huma.Schema) *huma.Param {
	return &huma.Param{Name: name, In: "query", Description: doc, Schema: s}
}

func intRange(lo, hi int) *huma.Schema {
	l, h := float64(lo), float64(hi)
	return &huma.Schema{Type: huma.TypeInteger, Minimum: &l, Maximum: &h}
}
