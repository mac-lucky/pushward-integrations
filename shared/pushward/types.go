package pushward

import (
	"strings"
	"time"

	"github.com/mac-lucky/pushward-integrations/shared/text"
)

// Activity state constants.
const (
	StateOngoing = "ongoing"
	StateEnded   = "ended"
)

// Template name constants.
const (
	TemplateGeneric   = "generic"
	TemplateAlert     = "alert"
	TemplateSteps     = "steps"
	TemplateCountdown = "countdown"
	TemplateGauge     = "gauge"
	TemplateTimeline  = "timeline"
	TemplateBoard     = "board"
	TemplateLog       = "log"
	TemplateMedia     = "media"
	TemplateApproval  = "approval"
	TemplateChecklist = "checklist"
	TemplateCode      = "code"
	TemplateQueue     = "queue"
	// TemplateTimer is the name the docs give the countdown template. The
	// server accepts it on input only: stored rows and responses still say
	// TemplateCountdown.
	TemplateTimer = "timer"
)

// Steps-template wire bounds, mirroring the server's per-entry validation.
//
// The server checks these per ENTRY and rejects the WHOLE payload on the first
// violation. Since a poller reuses one slug across runs, that rejection takes the
// step counter, the live window and both end frames with it: the card freezes on
// whatever frame last succeeded, and keeps freezing until some run happens to
// produce a shape that validates.
const (
	MaxStepLabelLen = 32 // runes per step_labels entry
	MinStepRows     = 1  // jobs per step_rows entry
	MaxStepRows     = 10
)

// MaxSeverityLabelRunes caps content.severity_label, which the server reads on
// the alert template only. Raised from 32 in server v1.11.0.
const MaxSeverityLabelRunes = 40

// MaxCompactLabelRunes caps content.compact_label, the text shown in the
// Dynamic Island compact leading ear on every template.
const MaxCompactLabelRunes = 4

// MaxCompactTrailingLabelRunes and MaxCompactTrailingIconRunes cap
// content.compact_trailing_label and content.compact_trailing_icon, which
// replace the template's own atom in the compact trailing ear on every
// template. The label gets the leading label's 4, the icon the icon's 128.
const (
	MaxCompactTrailingLabelRunes = MaxCompactLabelRunes
	MaxCompactTrailingIconRunes  = 128
)

// DismissalTTLMax mirrors the server's dismissal_ttl ceiling: iOS will not hold
// an ended Live Activity on the Lock Screen longer than 4h.
const DismissalTTLMax = 14400

// SeverityLabel trims and clamps a badge string to the wire bound, the way
// ClampStepShape does for the steps trio: one place applies the limit so a new
// emitter cannot ship a label the server rejects. Every severity_label an
// integration sends goes through here.
func SeverityLabel(s string) string {
	return text.TruncateHard(strings.TrimSpace(s), MaxSeverityLabelRunes)
}

// ClampStepShape returns rows and labels clamped to the wire bounds above. It is
// the one place those bounds are applied, so a new emitter cannot ship a shape
// the server will reject.
//
// Call it at the assignment to the payload and nowhere earlier. Callers key their
// own bookkeeping on the FULL label - name-keyed weight lookups, step realignment
// between two label lists, the tracked shape - and truncating upstream would make
// every long-named group miss its own entry. Clamping rows early would corrupt the
// fan-out count the same way.
//
// Two labels that differ only past the bound clamp to the same text. They stay two
// entries: the clamp is cosmetic, and folding them would under-count total_steps
// and mis-attribute progress.
func ClampStepShape(rows []int, labels []string) ([]int, []string) {
	outRows := make([]int, len(rows))
	for i, r := range rows {
		outRows[i] = min(max(r, MinStepRows), MaxStepRows)
	}
	outLabels := make([]string, len(labels))
	for i, l := range labels {
		outLabels[i] = text.TruncateHard(l, MaxStepLabelLen)
	}
	return outRows, outLabels
}

// ImageShape names the frame the iOS client draws an activity's poster image
// in. Mirrors the server's image shape enum; an omitted value is stored
// verbatim and rendered as ImageShapeSquare.
type ImageShape string

const (
	ImageShapePoster ImageShape = "poster" // 2:3 portrait, e.g. movie/series art
	ImageShapeSquare ImageShape = "square" // 1:1, the default when omitted
	ImageShapeCircle ImageShape = "circle" // 1:1 clipped to a circle, e.g. avatars
)

// CountdownDirection picks which way the countdown template's clock runs.
// Mirrors the server's direction enum; an omitted value counts down.
type CountdownDirection string

const (
	CountdownDown CountdownDirection = "down"
	CountdownUp   CountdownDirection = "up"
)

// Trend direction constants annotate a board tile (and value/gauge widget)
// with a directional arrow. Mirrors the server's TrendDirection enum.
const (
	TrendUp   = "up"
	TrendDown = "down"
	TrendFlat = "flat"
)

// Log level constants tag an individual log-template line. Mirrors the
// server's LogLevel enum.
const (
	LogInfo  = "info"
	LogWarn  = "warn"
	LogError = "error"
)

// PlaybackState is the transport state of a media template. Mirrors the
// server's playback state enum; an omitted value defaults to
// PlaybackPaused server-side. Only PlaybackPlaying ticks the position on
// the device; the other three freeze the bar at PositionSeconds.
type PlaybackState string

const (
	PlaybackPlaying   PlaybackState = "playing"
	PlaybackPaused    PlaybackState = "paused"
	PlaybackStopped   PlaybackState = "stopped"
	PlaybackBuffering PlaybackState = "buffering"
)

// Notification interruption level constants.
const (
	LevelActive        = "active"
	LevelPassive       = "passive"
	LevelTimeSensitive = "time-sensitive"
	LevelCritical      = "critical"
)

// ActivitySound is a Live Activity alert-sound identifier. The typed alias
// stops the value being confused with other string arguments at call sites.
// Any string is accepted by the SDK - the server is the source of truth for
// the allowlist (it returns 400 on unrecognised values), so clients don't
// mirror it and avoid drift as new sounds are added server-side.
type ActivitySound string

// BoolPtr returns a pointer to the given bool value.
func BoolPtr(v bool) *bool { return &v }

// IntPtr returns a pointer to the given int value.
func IntPtr(v int) *int { return &v }

// Int64Ptr returns a pointer to the given int64 value.
func Int64Ptr(v int64) *int64 { return &v }

// Float64Ptr returns a pointer to the given float64 value.
func Float64Ptr(v float64) *float64 { return &v }

// DurationPtr returns a pointer to the given duration.
func DurationPtr(v time.Duration) *time.Duration { return &v }

// StringPtr returns a pointer to the given string value.
func StringPtr(v string) *string { return &v }

// HistoryPoint is a single timestamped value in a timeline series.
type HistoryPoint struct {
	Timestamp int64   `json:"timestamp"` // Unix timestamp (seconds)
	Value     float64 `json:"value"`     // Value
}

// Threshold defines a horizontal reference line on a timeline sparkline or a
// mark on a gauge (see Content.Thresholds). Label is at most 12 runes.
type Threshold struct {
	Value float64 `json:"value"`
	Color string  `json:"color,omitempty"`
	Label string  `json:"label,omitempty"`
}

// TapAction is a routed tap target on a Live Activity (or widget). It mirrors
// the server's model.TapAction and NotificationAction routing fields, so iOS
// dispatches a tap the same way across notifications and Live Activities. The
// behavior is inferred from the URL scheme + Foreground flag:
//   - custom scheme (e.g. youtube://, homeassistant://) -> opens that app
//   - http(s) + Foreground=true -> opens the URL in Safari / in-app browser
//   - http(s) + Foreground=false -> silent webhook (Method/Headers/Body honored)
//
// Title and Icon are only meaningful when the action is rendered as a button
// (url_action / secondary_url_action); the widget-wide tap_action ignores them.
type TapAction struct {
	URL        string            `json:"url"`
	Foreground bool              `json:"foreground,omitempty"`
	Method     string            `json:"method,omitempty"`
	Headers    map[string]string `json:"headers,omitempty"`
	Body       string            `json:"body,omitempty"`
	Title      string            `json:"title,omitempty"`
	Icon       string            `json:"icon,omitempty"`
}

// BoardTile is a single cell in a board template (1-4 per activity). Value is a
// string so callers can render non-numeric states ("Open", "On") alongside
// numbers. Trend is one of TrendUp/TrendDown/TrendFlat. URLAction reuses the
// shared TapAction routing type so a tile tap behaves like any other target.
type BoardTile struct {
	Label     string     `json:"label"`
	Value     string     `json:"value"`
	Unit      string     `json:"unit,omitempty"`
	Icon      string     `json:"icon,omitempty"`
	Color     string     `json:"color,omitempty"`
	Trend     string     `json:"trend,omitempty"`
	URLAction *TapAction `json:"url_action,omitempty"`
}

// LogLine is a single entry in a log template (1-20 per activity, newest-first).
// At is an optional unix timestamp (seconds); Level is an optional severity tag
// (LogInfo/LogWarn/LogError). The server accumulates a rolling backlog of lines
// server-side; that backlog is read-only and never sent by clients.
type LogLine struct {
	Text  string `json:"text"`
	At    *int64 `json:"at,omitempty"`
	Level string `json:"level,omitempty"`
}

// MediaControls are the transport buttons of a media template. Every slot is
// optional and reuses TapAction. iOS picks Play or Pause by PlaybackState and
// falls back to PlayPause (a toggle endpoint) when the split pair is absent;
// Favorite is the heart, VolumeDown/VolumeUp bracket the volume bar. Extra
// holds up to 3 more buttons and each of them needs an Icon.
//
// An http(s) slot is always a silent webhook: the server fills an empty Method
// with POST at validation (stored and returned) and answers 422 to
// Foreground=true. A custom scheme opens that app instead. The named slots
// draw a fixed glyph, so Title and Icon matter only on Extra.
type MediaControls struct {
	Previous   *TapAction  `json:"previous,omitempty"`
	PlayPause  *TapAction  `json:"play_pause,omitempty"`
	Play       *TapAction  `json:"play,omitempty"`
	Pause      *TapAction  `json:"pause,omitempty"`
	Next       *TapAction  `json:"next,omitempty"`
	Stop       *TapAction  `json:"stop,omitempty"`
	Favorite   *TapAction  `json:"favorite,omitempty"`
	VolumeDown *TapAction  `json:"volume_down,omitempty"`
	VolumeUp   *TapAction  `json:"volume_up,omitempty"`
	Extra      []TapAction `json:"extra,omitempty"`
}

// ApprovalStyle is the rendering weight of one approval option button.
// Omitted, the first option renders primary and the rest secondary.
type ApprovalStyle string

// Approval option styles.
const (
	ApprovalStylePrimary     ApprovalStyle = "primary"
	ApprovalStyleSecondary   ApprovalStyle = "secondary"
	ApprovalStyleDestructive ApprovalStyle = "destructive"
)

// Approval answer values. ApprovalAnswerNone is both the OnExpire sentinel
// for "expire without recording an option" and the Answer.Option the sweep
// writes when no default was set; the By values name what resolved the round
// (a user's tap or the deadline sweep).
const (
	ApprovalAnswerNone      = "none"
	ApprovalAnswerByUser    = "user"
	ApprovalAnswerByExpired = "expired"
)

// ApprovalOption is one answer button of the approval template (2-4 per
// activity). It carries the TapAction routing fields plus the button identity:
// a stable ID (unique within the options, slug charset, at most 64 chars), a
// required Title (at most 24 runes) and an optional Style and Icon (Icon
// becomes required once the activity has three or more options - those render
// as icon-first tiles). An http(s) URL is always a silent webhook: the server
// rejects a foreground shape and fills an empty Method with POST, like a
// media control. Foreground is live only with a custom-scheme URL, which
// opens the target app.
//
// Omit URL entirely for the server-recorded form: the server fills the option
// with a signed answer URL of its own, and the first tap is written to
// Content.Answer and pushed to every device. On a single question or the last
// step it also ends the activity a few seconds later (DismissalTTL controls
// how long the answered card lingers on the Lock Screen); on an earlier step
// the card stays ongoing for the next one (see Content.Step). Mixing both
// forms in one activity is allowed; a tap on an option with your own URL is
// never recorded in Answer.
type ApprovalOption struct {
	ID         string            `json:"id"`
	Title      string            `json:"title"`
	Style      ApprovalStyle     `json:"style,omitempty"`
	Icon       string            `json:"icon,omitempty"`
	URL        string            `json:"url,omitempty"`
	Foreground bool              `json:"foreground,omitempty"`
	Method     string            `json:"method,omitempty"`
	Headers    map[string]string `json:"headers,omitempty"`
	Body       string            `json:"body,omitempty"`
	// AuthenticationRequired makes the phone ask for an unlock before the option fires; the server cannot enforce it.
	AuthenticationRequired bool `json:"authentication_required,omitempty"`
}

// ApprovalDetail is one label/value context row shown between the question
// and the buttons (recipient, amount, environment). At most 2 rows; Label at
// most 24 runes, Value at most 64.
type ApprovalDetail struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// ApprovalAnswer is the server-recorded resolution of an approval activity.
// Read-only: it appears in responses once a server-recorded option was tapped
// (By "user") or the deadline sweep applied OnExpire (By "expired"; Option is
// then "none" when no default was set; At is unix seconds). Never send it -
// the server strips it from writes. A re-sent Options set EQUAL to the live
// one (compared field by field, authentication_required included) on the same Step KEEPS the
// recorded answer; a changed set - e.g. fresh option ids - or a changed Step
// opens a new round and clears it.
// Unlike the other server-owned fields this one IS decoded here on purpose:
// polling an activity until Answer is set is how a producer with no webhook
// endpoint of its own reads the outcome. Client.GetActivity is that read path.
type ApprovalAnswer struct {
	Option string `json:"option"`
	At     int64  `json:"at"`
	By     string `json:"by"`
}

// ChecklistItem is one row of the checklist template (1-8 per activity). ID is
// 1-16 characters of [A-Za-z0-9_-], unique within the list; Label is 1-40
// runes. Checked is a pointer so a patch can leave it out: on PATCH an item
// whose ID is already stored keeps the server's checked value when Checked is
// nil, while an explicit true or false sets it. On create nil means unchecked,
// and so it does on an update that sets an ended activity back to ongoing:
// the server treats that as a new run and keeps no ticks from the last one.
type ChecklistItem struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Checked *bool  `json:"checked,omitempty"`
}

// QueueRowStatus is one queue row's state. Mirrors the server's enum; an
// omitted status is QueueRowActive. A failed row turns the done/all counter
// red and never counts as done.
type QueueRowStatus string

const (
	QueueRowActive  QueueRowStatus = "active"
	QueueRowPending QueueRowStatus = "pending"
	QueueRowDone    QueueRowStatus = "done"
	QueueRowFailed  QueueRowStatus = "failed"
)

// QueueRowProgress picks how the Lock Screen draws a queue row's progress: a
// bar under each row (the default when omitted, three rows) or a ring beside
// it (four rows). Only the Lock Screen reads it: the Dynamic Island, watch and
// Mac always draw the ring, and Android shows the row's percent as text.
type QueueRowProgress string

const (
	QueueRowProgressBar  QueueRowProgress = "bar"
	QueueRowProgressRing QueueRowProgress = "ring"
)

// QueueOrder picks the row order the devices draw: the sender's (the default
// when omitted) or by status (failed, active, pending, done; the sender's order
// inside each group). The server stores the rows as sent either way.
type QueueOrder string

const (
	QueueOrderSender QueueOrder = "sender"
	QueueOrderStatus QueueOrder = "status"
)

// QueueRow is one row of the queue template (1-8 per activity). Label is 1-40
// runes, Value (a speed, a size, a duration) at most 16. Progress is 0..1 and
// drawn on active and failed rows.
type QueueRow struct {
	Label    string         `json:"label"`
	Status   QueueRowStatus `json:"status,omitempty"`
	Progress *float64       `json:"progress,omitempty"`
	Value    string         `json:"value,omitempty"`
}

// Queue rows and widget checks: the server's bounds.
const (
	MaxQueueRows            = 8
	MaxQueueRowLabelRunes   = 40
	MaxQueueRowValueRunes   = 16
	MaxWidgetChecks         = 20
	MaxWidgetCheckLabelRune = 32
)

// ClampQueueRows cuts each row's label and value to the wire bounds, the way
// ClampStepShape does for the steps trio. It never drops a row: which rows fit
// under MaxQueueRows is the caller's call.
func ClampQueueRows(rows []QueueRow) []QueueRow {
	out := make([]QueueRow, len(rows))
	for i, r := range rows {
		r.Label = text.TruncateHard(r.Label, MaxQueueRowLabelRunes)
		r.Value = text.TruncateHard(r.Value, MaxQueueRowValueRunes)
		out[i] = r
	}
	return out
}

// Content is the superset of all content fields used across integrations.
// Unused fields use omitempty and won't appear in JSON.
type Content struct {
	// Core fields (all templates)
	Template string  `json:"template"`
	Progress float64 `json:"progress"`
	State    string  `json:"state,omitempty"`
	Icon     string  `json:"icon,omitempty"`
	Subtitle string  `json:"subtitle,omitempty"`
	// CompactLabel replaces the icon (or the steps ring / timeline stack) in
	// the Dynamic Island compact leading ear, on every template. At most
	// MaxCompactLabelRunes. Empty keeps the per-template default.
	CompactLabel string `json:"compact_label,omitempty"`
	// CompactTrailingLabel and CompactTrailingIcon replace the template's own
	// atom (the steps count or ETA, a countdown clock) in the compact trailing
	// ear, on every template; the label wins when both are set. At most
	// MaxCompactTrailingLabelRunes and MaxCompactTrailingIconRunes; the icon is
	// an SF Symbol or mdi: name. Empty keeps the per-template default.
	CompactTrailingLabel string `json:"compact_trailing_label,omitempty"`
	CompactTrailingIcon  string `json:"compact_trailing_icon,omitempty"`
	AccentColor          string `json:"accent_color,omitempty"`
	BackgroundColor      string `json:"background_color,omitempty"`
	TextColor            string `json:"text_color,omitempty"`
	RemainingTime        *int   `json:"remaining_time,omitempty"`
	URL                  string `json:"url,omitempty"`
	SecondaryURL         string `json:"secondary_url,omitempty"`

	// Tap-action routing (any template). tap_action overrides the widget-wide
	// tap target; url_action / secondary_url_action render as routed buttons
	// alongside (and taking precedence over) the legacy URL / SecondaryURL
	// string fields.
	TapAction          *TapAction `json:"tap_action,omitempty"`
	URLAction          *TapAction `json:"url_action,omitempty"`
	SecondaryURLAction *TapAction `json:"secondary_url_action,omitempty"`

	// Alert template
	Severity      string `json:"severity,omitempty"`
	FiredAt       *int64 `json:"fired_at,omitempty"`
	SeverityLabel string `json:"severity_label,omitempty"`

	// Steps template
	CurrentStep *int      `json:"current_step,omitempty"`
	TotalSteps  *int      `json:"total_steps,omitempty"`
	StepRows    []int     `json:"step_rows,omitempty"`
	StepLabels  []string  `json:"step_labels,omitempty"`
	StepWeights []float64 `json:"step_weights,omitempty"`
	StepColors  []string  `json:"step_colors,omitempty"`

	// LiveProgress opts the generic and steps templates into client-side
	// interpolation of the bar and ETA between pushes. Requires end_date.
	// Generic fills the whole bar by end_date; steps fills only the current
	// step, across start_date..end_date.
	LiveProgress *bool `json:"live_progress,omitempty"`

	// Activity image (generic, steps and media templates only - the server
	// answers 422 for any other template). ImageURL must be https with a host
	// and no userinfo, at most 2048 runes; the server never fetches it, the
	// device does, and the device additionally refuses private/LAN hosts, so a
	// LAN URL is accepted by the API but never renders. ImageThumbhash is a
	// padded standard-alphabet base64 thumbhash (at most 64 chars) rendered as
	// a blurred placeholder, and is the only tier that shows when the URL is
	// unreachable - for a LAN media server it IS the image. ImageShape defaults
	// to ImageShapeSquare when omitted. Switching to a template that has no
	// image slot clears all three server-side, so a merge-patch never has to
	// null them; a switch between generic, steps and media keeps them. Sending
	// one of the three on a template without a slot is a 422 either way.
	ImageURL       string     `json:"image_url,omitempty"`
	ImageShape     ImageShape `json:"image_shape,omitempty"`
	ImageThumbhash string     `json:"image_thumbhash,omitempty"`

	// Countdown template
	Duration          *string `json:"duration,omitempty"`
	EndDate           *int64  `json:"end_date,omitempty"`
	StartDate         *int64  `json:"start_date,omitempty"`
	WarningThreshold  *int    `json:"warning_threshold,omitempty"`
	CompletionMessage string  `json:"completion_message,omitempty"`
	// Alarm opts in to iOS 26 AlarmKit scheduling at end_date. Persists across
	// partial merge-patch updates until cleared by a transition to ENDED or by
	// patching content.alarm to explicit null. iOS 26+ only.
	Alarm *bool `json:"alarm,omitempty"`
	// SnoozeSeconds sets how far POST /activities/{slug}/snooze extends end_date
	// (and the iOS AlarmKit snooze window). 60-3600; server defaults to 300 when
	// omitted. Only meaningful with Alarm set.
	SnoozeSeconds *int `json:"snooze_seconds,omitempty"`
	// Direction CountdownUp counts up from StartDate (the server fills in now
	// when it is unset) and has no end: Duration, EndDate, WarningThreshold,
	// CompletionMessage, Alarm and SnoozeSeconds are a 422 there. Goal is up
	// only, in seconds: the card fills a ruler toward it and then shows the
	// overtime. ShowRuler nil means shown. Paused is a write-only switch for
	// either direction (true pauses, false resumes, re-sending the current
	// state is a no-op); the server keeps the result in paused_at and
	// paused_seconds, which this client never decodes. Clients before iOS
	// 1.19.0 show neither counting up nor a pause.
	Direction CountdownDirection `json:"direction,omitempty"`
	Goal      *int               `json:"goal,omitempty"`
	ShowRuler *bool              `json:"show_ruler,omitempty"`
	Paused    *bool              `json:"paused,omitempty"`

	// Gauge template: Value is float64
	// Timeline template: Value is map[string]float64
	Value    any      `json:"value,omitempty"`
	MinValue *float64 `json:"min_value,omitempty"`
	MaxValue *float64 `json:"max_value,omitempty"`
	Unit     string   `json:"unit,omitempty"`

	// Timeline template. Thresholds are the sparkline's reference lines (at
	// most 5); gauge takes them too, at most 4: exactly one inside
	// MinValue..MaxValue is drawn as a target next to the value (do not repeat
	// it in State), two or more as zone marks only, and one outside the range
	// is accepted and not drawn. Omitted Thresholds keep the stored set and
	// the null that clears it is unreachable here, so to take a gauge's target
	// away send one threshold outside the range.
	Scale      string                    `json:"scale,omitempty"`
	Decimals   *int                      `json:"decimals,omitempty"`
	Smoothing  *bool                     `json:"smoothing,omitempty"`
	Thresholds []Threshold               `json:"thresholds,omitempty"`
	Units      map[string]string         `json:"units,omitempty"`
	History    map[string][]HistoryPoint `json:"history,omitempty"`
	// PrimarySeries names the timeline series driving the headline number and
	// compact range. Falls back to the first series alphabetically.
	PrimarySeries string `json:"primary_series,omitempty"`

	// Board template: 1-4 tiles, replaced wholesale on each update.
	Tiles []BoardTile `json:"tiles,omitempty"`

	// Log template: 1-20 lines, newest-first, replaced wholesale on each
	// update. The server-accumulated log_backlog is read-only and omitted here
	// (this client never reads it).
	Lines []LogLine `json:"lines,omitempty"`

	// Media template (all optional). MediaTitle is the big line, at most 128
	// runes - the activity name is the source device ("Living Room") and
	// Subtitle carries the artist / show / channel. PlaybackState defaults to
	// PlaybackPaused. PositionSeconds (>= 0) is the playhead sampled at
	// PositionAt (unix seconds; the server stamps its own receipt time when
	// omitted and rejects a value more than 300s in the future), and the
	// device ticks the bar from there while playing. DurationSeconds (> 0, at
	// most 604800) omitted means indeterminate: no bar, elapsed still ticks.
	// Volume is 0..1 and draws a thin bar between the volume buttons; Favorite
	// fills the heart. Any of the eight on another template is a 422, and a
	// switch away from media clears them server-side. url_action /
	// secondary_url_action are accepted but not rendered on media; tap_action
	// keeps working.
	MediaTitle      string         `json:"media_title,omitempty"`
	PlaybackState   PlaybackState  `json:"playback_state,omitempty"`
	PositionSeconds *float64       `json:"position_seconds,omitempty"`
	DurationSeconds *float64       `json:"duration_seconds,omitempty"`
	PositionAt      *int64         `json:"position_at,omitempty"`
	Volume          *float64       `json:"volume,omitempty"`
	Favorite        *bool          `json:"favorite,omitempty"`
	Controls        *MediaControls `json:"controls,omitempty"`

	// Approval template: a question card (the question rides State) with 2-4
	// answer buttons. Options and Details replace wholesale on each update
	// (RFC 7396 array semantics). Re-sending an Options set equal to the
	// live one (id/title/style/icon/url/method compared; Details and EndDate
	// do not count) on the same Step keeps the recorded Answer - a changed
	// set or a changed Step starts a new round and clears it, so re-arm by
	// changing the option ids or moving to another step. Source (at most 24
	// runes) is the producer badge in the card header. OnExpire names the
	// option id the server records when EndDate passes unanswered ("none" to
	// just expire) and requires EndDate; that ends the card on any step.
	// url_action / secondary_url_action are rejected on this template (the
	// server reserves those slots to keep older app builds answerable), and
	// so are alarm / snooze_seconds. Every field but Options is optional;
	// Answer is read-only, see its type.
	//
	// Step and StepCount walk one card through several questions in place,
	// shown as a 2/3 counter (server v1.64.0): both or neither, 1 <= Step <=
	// StepCount <= 10. An answer on a step before the last keeps the activity
	// ongoing until the caller PATCHes the next step; if none comes within 10
	// minutes, or EndDate passes first, the server ends it with that answer.
	// The last step's answer ends it like a single question. EndDate and
	// OnExpire are one deadline for the whole walk.
	Options   []ApprovalOption `json:"options,omitempty"`
	Source    string           `json:"source,omitempty"`
	Details   []ApprovalDetail `json:"details,omitempty"`
	OnExpire  string           `json:"on_expire,omitempty"`
	Answer    *ApprovalAnswer  `json:"answer,omitempty"`
	Step      *int             `json:"step,omitempty"`
	StepCount *int             `json:"step_count,omitempty"`

	// Checklist template: 1-8 items the user ticks from the Lock Screen,
	// replaced as a whole on each update, like Tiles. The server derives
	// progress (checked/total) and state ("3 of 8") from them for older app
	// builds. Once every item is checked it ends the activity a few seconds
	// later, unless AutoEnd is false: then the card stays ongoing at "All done"
	// until you end it. Read the ticks back with Client.GetActivity. Every item is a tap
	// target, so sending URL, SecondaryURL, URLAction, SecondaryURLAction or
	// Alarm with this template is a 422, as are the approval, media, clock,
	// board, log and image fields; a switch to it clears the ones the activity
	// inherited. Items on any other template are a 422 too, and so is AutoEnd
	// on any but checklist and queue.
	//
	// AutoEnd nil is left out of the merge-patch, so it keeps the stored value
	// (true on an activity that never set it); send true to restore the default.
	//
	// TickURL is the server-signed URL the devices tick through. Read-only:
	// decoded from responses, stripped by the server from writes, and absent
	// from ContentPatch.
	Items   []ChecklistItem `json:"items,omitempty"`
	TickURL string          `json:"tick_url,omitempty"`
	AutoEnd *bool           `json:"auto_end,omitempty"`

	// Code template: a one-line Code (required, 1-16 runes, no line break)
	// drawn as sent, an optional QR payload (at most 84 bytes of UTF-8) the
	// Lock Screen draws as a QR code, and an optional EndDate the card counts
	// down to; the server ends the activity when it passes. Sensitive true
	// keeps the code off the Lock Screen, the Dynamic Island, the watch, the
	// Android lock screen (the whole card is hidden while locked) and the
	// Android chip, and out of State; the app and the Mac show it. A card made
	// anew starts unhidden, so send Sensitive on every send of a private code.
	// The card has no buttons: URL, SecondaryURL,
	// URLAction, SecondaryURLAction, Alarm, LiveProgress and the image fields
	// are a 422 here. Progress, State, StartDate and LiveProgress are filled by
	// the server for older app builds, so leave them unset. Code, QR and
	// Sensitive on any other template are a 422.
	//
	// A new code drops the stored QR and EndDate unless it sends its own, on
	// UpdateActivity as on PatchActivity; the same code keeps both, and
	// Sensitive stays either way. QR as StringPtr("") takes the QR off an
	// unchanged code; its EndDate cannot be removed (that takes the null this
	// client cannot send).
	Code      string  `json:"code,omitempty"`
	QR        *string `json:"qr,omitempty"`
	Sensitive *bool   `json:"sensitive,omitempty"`

	// Queue template: 1-8 Rows, replaced as a whole on each update, each with
	// its own status, progress and value. RowProgress and Order are the
	// presentation (bar and sender when omitted). The server fills Progress
	// (the mean: done 1, pending 0, otherwise the row's progress or 0) and
	// State ("3 of 7", the done count). Once every row is done it ends the
	// activity a few seconds later unless AutoEnd (above) is false. An update
	// that changes only rows' Progress or Value is a low-priority push.
	// URLAction and SecondaryURLAction draw as one button row under the rows,
	// which drop a row to fit; Alarm, LiveProgress, the board,
	// log, checklist and image fields are a 422 here. Rows, RowProgress and
	// Order on any other template are a 422.
	Rows        []QueueRow       `json:"rows,omitempty"`
	RowProgress QueueRowProgress `json:"row_progress,omitempty"`
	Order       QueueOrder       `json:"order,omitempty"`
}

// OrgTargetRequest narrows who an organization key's activity or notification
// reaches: the members listed by user id, the members of the groups, and the
// devices with the tags, always within the organization's routing rules.
// Groups and tags are names (up to 20 each, up to 100 members). Only
// organization keys may send it (server v1.30.0): a personal account gets 422
// org.target_unavailable, groups, tags or members the organization does not
// have 422 org.target_unknown, and a key limited to some groups and tags 403
// integration_key.target_denied for a target outside them. An empty target is
// refused (422 org.target_invalid), not read as everyone.
//
// A nil Target is the default: on a new activity or a send, everyone the rules
// allow (for a limited key, its own groups and tags); on a re-POST or PATCH,
// the stored target.
type OrgTargetRequest struct {
	Groups  []string `json:"groups,omitempty"`
	Tags    []string `json:"tags,omitempty"`
	Members []string `json:"members,omitempty"`
}

// CreateActivityRequest is the body for POST /activities.
type CreateActivityRequest struct {
	Slug     string `json:"slug"`
	Name     string `json:"name"`
	Priority int    `json:"priority"`
	EndedTTL int    `json:"ended_ttl,omitempty"`
	StaleTTL int    `json:"stale_ttl,omitempty"`
	// DismissalTTL is seconds after ENDED before the Live Activity leaves the
	// iOS Lock Screen: 0 removes it immediately, max 14400 (4h). Unset (nil)
	// keeps the server default (removal follows ended_ttl, capped at 4h). A
	// pointer, unlike the TTLs above, because 0 is meaningful and must not be
	// collapsed by omitempty.
	DismissalTTL *int `json:"dismissal_ttl,omitempty"`
	// Target is who an organization's activity reaches (see OrgTargetRequest).
	// A re-POST without it keeps the stored target.
	Target *OrgTargetRequest `json:"target,omitempty"`
}

// UpdateRequest is the body for the full-content PATCH /activities/{slug}
// used to seed a session or close it out with a final ENDED frame. For
// partial updates mid-session, prefer Client.PatchActivity with a
// ContentPatch.
//
// The three TTLs are top-level merge-patch fields on the server (omit = keep,
// null = clear, number = set). With omitempty a nil pointer means "keep" -
// this client cannot express the null-clear form, same as ContentPatch.
type UpdateRequest struct {
	State        string        `json:"state,omitempty"`
	Content      Content       `json:"content"`
	Sound        ActivitySound `json:"sound,omitempty"`
	Priority     *int          `json:"priority,omitempty"`
	EndedTTL     *int          `json:"ended_ttl,omitempty"`
	StaleTTL     *int          `json:"stale_ttl,omitempty"`
	DismissalTTL *int          `json:"dismissal_ttl,omitempty"`
	// Target replaces an organization activity's target; nil keeps it. The
	// server's null (back to everyone) is unreachable here, as for the TTLs.
	Target *OrgTargetRequest `json:"target,omitempty"`
}

// ContentPatch is the typed body for partial content updates. Unset pointer
// fields are omitted and preserved server-side under RFC 7396 merge-patch
// semantics. Use with Client.PatchActivity.
//
// Every pointer field MUST carry `json:",omitempty"` - without it a nil
// pointer marshals as JSON null, which per RFC 7396 section 2 instructs the server
// to delete the field. Adding a new pointer field without omitempty is a
// silent correctness bug.
type ContentPatch struct {
	Template *string  `json:"template,omitempty"`
	Progress *float64 `json:"progress,omitempty"`
	State    *string  `json:"state,omitempty"`
	Icon     *string  `json:"icon,omitempty"`
	Subtitle *string  `json:"subtitle,omitempty"`
	// CompactLabel, CompactTrailingLabel, CompactTrailingIcon: same rules as
	// the matching Content fields.
	CompactLabel         *string `json:"compact_label,omitempty"`
	CompactTrailingLabel *string `json:"compact_trailing_label,omitempty"`
	CompactTrailingIcon  *string `json:"compact_trailing_icon,omitempty"`
	AccentColor          *string `json:"accent_color,omitempty"`
	BackgroundColor      *string `json:"background_color,omitempty"`
	TextColor            *string `json:"text_color,omitempty"`
	RemainingTime        *int    `json:"remaining_time,omitempty"`
	URL                  *string `json:"url,omitempty"`
	SecondaryURL         *string `json:"secondary_url,omitempty"`

	// Tap-action routing (any template). Each slot is a *TapAction: nil is
	// omitted (preserve server-side). A present value is deep-merged into the
	// stored action per RFC 7396 (the set fields overwrite, omitted fields are
	// preserved), so send the whole action to fully replace it.
	TapAction          *TapAction `json:"tap_action,omitempty"`
	URLAction          *TapAction `json:"url_action,omitempty"`
	SecondaryURLAction *TapAction `json:"secondary_url_action,omitempty"`

	// Alert template
	Severity      *string `json:"severity,omitempty"`
	FiredAt       *int64  `json:"fired_at,omitempty"`
	SeverityLabel *string `json:"severity_label,omitempty"`

	// Steps template
	CurrentStep *int      `json:"current_step,omitempty"`
	TotalSteps  *int      `json:"total_steps,omitempty"`
	StepRows    []int     `json:"step_rows,omitempty"`
	StepLabels  []string  `json:"step_labels,omitempty"`
	StepWeights []float64 `json:"step_weights,omitempty"`
	StepColors  []string  `json:"step_colors,omitempty"`

	LiveProgress *bool `json:"live_progress,omitempty"`

	// Activity image (generic, steps and media templates only). Same rules as
	// the matching Content fields; pointers here so an unset slot is omitted
	// and preserved server-side rather than deleted. Switching to a template
	// with no image slot clears all three server-side on its own; a switch
	// between generic, steps and media keeps them.
	ImageURL       *string     `json:"image_url,omitempty"`
	ImageShape     *ImageShape `json:"image_shape,omitempty"`
	ImageThumbhash *string     `json:"image_thumbhash,omitempty"`

	// Countdown template
	Duration          *string `json:"duration,omitempty"`
	EndDate           *int64  `json:"end_date,omitempty"`
	StartDate         *int64  `json:"start_date,omitempty"`
	WarningThreshold  *int    `json:"warning_threshold,omitempty"`
	CompletionMessage *string `json:"completion_message,omitempty"`
	Alarm             *bool   `json:"alarm,omitempty"`
	SnoozeSeconds     *int    `json:"snooze_seconds,omitempty"`
	// Same rules as the matching Content fields. A switch to CountdownUp
	// starts a new run server-side: an unsent StartDate becomes now and the
	// stored down-only fields are dropped. Goal's null-clear form is
	// unreachable here, as for the other pointers.
	Direction *CountdownDirection `json:"direction,omitempty"`
	Goal      *int                `json:"goal,omitempty"`
	ShowRuler *bool               `json:"show_ruler,omitempty"`
	Paused    *bool               `json:"paused,omitempty"`

	// Gauge template: Value is float64
	// Timeline template: Value is map[string]float64
	Value    any      `json:"value,omitempty"`
	MinValue *float64 `json:"min_value,omitempty"`
	MaxValue *float64 `json:"max_value,omitempty"`
	Unit     *string  `json:"unit,omitempty"`

	// Timeline template. Thresholds also go on gauge, as on Content.
	Scale      *string                   `json:"scale,omitempty"`
	Decimals   *int                      `json:"decimals,omitempty"`
	Smoothing  *bool                     `json:"smoothing,omitempty"`
	Thresholds []Threshold               `json:"thresholds,omitempty"`
	Units      map[string]string         `json:"units,omitempty"`
	History    map[string][]HistoryPoint `json:"history,omitempty"`
	// PrimarySeries names the timeline series driving the headline number and
	// compact range. Falls back to the first series alphabetically.
	PrimarySeries *string `json:"primary_series,omitempty"`

	// Board template: 1-4 tiles. Sending the slice replaces all tiles
	// (RFC 7396 array semantics); omitting it preserves the stored tiles.
	Tiles []BoardTile `json:"tiles,omitempty"`

	// Log template: 1-20 lines, newest-first. Sending the slice replaces the
	// live line snapshot; omitting it preserves the stored lines.
	Lines []LogLine `json:"lines,omitempty"`

	// Media template. Same rules as the matching Content fields. A patch that
	// re-sends PositionSeconds without PositionAt makes the server drop the
	// stored PositionAt and stamp its receipt time, so a position tick never
	// inherits a stale sample time; send both to keep your own clock. Controls
	// deep-merges per RFC 7396 (a slot you send overwrites that slot, omitted
	// slots are preserved; clearing one slot needs an explicit null, which nil
	// pointers cannot express here), while Controls.Extra replaces wholesale.
	// Ticks that carry only position_seconds / position_at go out as
	// low-priority coalescable pushes; every other media field is structural.
	MediaTitle      *string        `json:"media_title,omitempty"`
	PlaybackState   *PlaybackState `json:"playback_state,omitempty"`
	PositionSeconds *float64       `json:"position_seconds,omitempty"`
	DurationSeconds *float64       `json:"duration_seconds,omitempty"`
	PositionAt      *int64         `json:"position_at,omitempty"`
	Volume          *float64       `json:"volume,omitempty"`
	Favorite        *bool          `json:"favorite,omitempty"`
	Controls        *MediaControls `json:"controls,omitempty"`

	// Approval template. Options and Details replace wholesale (RFC 7396
	// array semantics); an Options set equal to the live one on the same Step
	// keeps the server-recorded answer, and a changed set (e.g. fresh option
	// ids) or a changed Step starts a new round and clears it. The answer
	// itself is server-owned and has no patch field - read it back from the
	// response Content. With omitempty an empty Details slice cannot express
	// clearing, matching Tiles and Lines. Step and StepCount follow
	// Content.Step; the merged content must carry both or neither.
	Options   []ApprovalOption `json:"options,omitempty"`
	Source    *string          `json:"source,omitempty"`
	Details   []ApprovalDetail `json:"details,omitempty"`
	OnExpire  *string          `json:"on_expire,omitempty"`
	Step      *int             `json:"step,omitempty"`
	StepCount *int             `json:"step_count,omitempty"`

	// Checklist template. Items replaces the whole list, but an item whose ID
	// is already stored and whose Checked is nil keeps its stored checked
	// value, so relabelling or reordering unticks nothing. tick_url is
	// server-owned and has no patch field. AutoEnd nil keeps the stored
	// value; the null that resets it to true is unreachable here.
	Items   []ChecklistItem `json:"items,omitempty"`
	AutoEnd *bool           `json:"auto_end,omitempty"`

	// Code template. Same rules as the matching Content fields: leave State,
	// Progress, StartDate and LiveProgress unset on a code card, the server
	// fills them. A new code drops the stored QR and EndDate unless it sends
	// them; QR as StringPtr("") takes the QR off an unchanged code.
	Code      *string `json:"code,omitempty"`
	QR        *string `json:"qr,omitempty"`
	Sensitive *bool   `json:"sensitive,omitempty"`

	// Queue template. Rows replaces the whole list; omitting it preserves the
	// stored rows. AutoEnd above applies to a queue too.
	Rows        []QueueRow        `json:"rows,omitempty"`
	RowProgress *QueueRowProgress `json:"row_progress,omitempty"`
	Order       *QueueOrder       `json:"order,omitempty"`
}

// PatchRequest is the typed body for PATCH /activities/{slug}. State is a
// plain string with omitempty so that tick updates can leave it unset and
// rely on the server preserving the stored state.
type PatchRequest struct {
	State    string        `json:"state,omitempty"`
	Content  *ContentPatch `json:"content,omitempty"`
	Sound    ActivitySound `json:"sound,omitempty"`
	Priority *int          `json:"priority,omitempty"`

	// The three TTLs are top-level merge-patch fields on the server (omitted
	// keeps, null clears, a number sets). With omitempty a nil pointer means
	// "keep"; the null-clear form is unreachable from this client, the same
	// limitation UpdateRequest and ContentPatch carry. No caller wants it.
	EndedTTL     *int `json:"ended_ttl,omitempty"`
	StaleTTL     *int `json:"stale_ttl,omitempty"`
	DismissalTTL *int `json:"dismissal_ttl,omitempty"`

	// Target replaces an organization activity's target; nil keeps it, and
	// the null that clears it is unreachable, as for the TTLs.
	Target *OrgTargetRequest `json:"target,omitempty"`
}

// WidgetTemplate names a renderer on the iOS widget extension.
type WidgetTemplate string

const (
	WidgetTemplateValue     WidgetTemplate = "value"
	WidgetTemplateProgress  WidgetTemplate = "progress"
	WidgetTemplateStatus    WidgetTemplate = "status"
	WidgetTemplateGauge     WidgetTemplate = "gauge"
	WidgetTemplateStatList  WidgetTemplate = "stat_list"
	WidgetTemplateTrend     WidgetTemplate = "trend"
	WidgetTemplateCountdown WidgetTemplate = "countdown"
	WidgetTemplateBattery   WidgetTemplate = "battery"
	WidgetTemplateSchedule  WidgetTemplate = "schedule"
	WidgetTemplateFlow      WidgetTemplate = "flow"
	WidgetTemplateHeatmap   WidgetTemplate = "heatmap"
)

// Timer style constants pick how a TimerValue renders. Mirrors the server's
// timer style enum; an empty style behaves as TimerStyleTimer.
const (
	TimerStyleTimer    = "timer"
	TimerStyleRelative = "relative"
)

// Schedule level constants band one period of a schedule widget. Mirrors the
// server's schedule level enum; empty leaves the banding to the client, which
// derives it from the posted range.
const (
	ScheduleLevelLow    = "low"
	ScheduleLevelMedium = "medium"
	ScheduleLevelHigh   = "high"
)

// TimerValue turns a text slot into a self-updating timer rendered on device.
// A past Date counts up, a future one counts down, and WidgetKit re-renders the
// text itself - no repeat pushes. Style is TimerStyleTimer (default, ticks like
// 01:23:45) or TimerStyleRelative (coarse units, "2 min").
type TimerValue struct {
	Date  time.Time `json:"date"`
	Style string    `json:"style,omitempty"`
}

// StatRow is a single row of a stat_list widget. Value is pre-formatted by
// the integration (server does not localize / round); Unit is optional and
// rendered after the value.
type StatRow struct {
	Label string `json:"label"`
	Value string `json:"value"`
	Unit  string `json:"unit,omitempty"`
	// Timer renders the row's trailing text as a live timer where the client
	// supports it. Value stays required as the fallback on older builds.
	Timer *TimerValue `json:"timer,omitempty"`
	// Progress (0.0-1.0) draws a bar under the row where the client supports
	// it; Value stays the text shown.
	Progress *float64 `json:"progress,omitempty"`
}

// BatteryDevice is one ring of a battery widget (1-8 per widget), rendered in
// the Apple Batteries idiom. Level is the required 0-100 charge percentage; it
// deliberately carries no omitempty, mirroring the server, so an unset level
// arrives as an explicit null and is rejected instead of vanishing from the
// payload and being read as a preserved older value.
type BatteryDevice struct {
	Name     string   `json:"name"`
	Level    *float64 `json:"level"`
	Charging bool     `json:"charging,omitempty"`
	Icon     string   `json:"icon,omitempty"`
	Color    string   `json:"color,omitempty"`
}

// DeviceSortKey is one ordering key the server applies to a battery widget's
// BatteryDevices before storing them. At most two keys, applied in order, so a
// second key only breaks a tie the first left. Field is one of
// DeviceSortFieldLevel/Name, Direction one of DeviceSortAsc/Desc; an empty
// direction is read as ascending.
type DeviceSortKey struct {
	Field     string `json:"field"`
	Direction string `json:"direction,omitempty"`
}

// Allowed DeviceSortKey field and direction values (mirror pushward-server's
// validDeviceSortFields / validDeviceSortDirections).
const (
	DeviceSortFieldLevel = "level"
	DeviceSortFieldName  = "name"

	DeviceSortAsc  = "asc"
	DeviceSortDesc = "desc"
)

// SchedulePeriod is one period of a schedule widget timeline - an hourly energy
// tariff, a delivery window, a shift. 1-48 periods per widget, strictly
// increasing by Start; each period runs until the next one starts and the
// client highlights the one containing now. Value is unit-agnostic, labelled by
// the content-level Unit. Level is one of ScheduleLevelLow/Medium/High.
type SchedulePeriod struct {
	Start time.Time `json:"start"`
	Value *float64  `json:"value"`
	Level string    `json:"level,omitempty"`
}

// FlowNode is one endpoint of a flow widget. The template is domain-agnostic:
// energy is the motivating case (solar in, grid exchange, battery storage,
// house draw), but water, data or money fit the same slots. Sign convention
// depends on the slot - exchange Rate is positive inbound and negative
// outbound, storage Rate is positive while filling and negative while
// draining. Level is the 0-100 fill and only means anything on storage.
type FlowNode struct {
	Name  string   `json:"name,omitempty"`
	Rate  *float64 `json:"rate"`
	Total *float64 `json:"total,omitempty"`
	Level *float64 `json:"level,omitempty"`
	Icon  string   `json:"icon,omitempty"`
	Color string   `json:"color,omitempty"`
}

// WidgetFlow groups a flow widget's nodes into slots: what comes in, what
// buffers it, what is traded with the outside, and what consumes it. At least
// one slot must be set; Inputs holds at most 3.
type WidgetFlow struct {
	Inputs   []FlowNode `json:"inputs,omitempty"`
	Output   *FlowNode  `json:"output,omitempty"`
	Storage  *FlowNode  `json:"storage,omitempty"`
	Exchange *FlowNode  `json:"exchange,omitempty"`
}

// WidgetCheck is one mark of a status widget's Checks. Label (required, not
// blank, at most 32 runes) is not drawn on the mark: VoiceOver and TalkBack
// read it and the app's detail screen lists it. Severity is required, one of
// SeverityInfo, SeverityWarning, SeverityCritical or SeveritySuccess, case
// as written.
type WidgetCheck struct {
	Label    string `json:"label"`
	Severity string `json:"severity"`
}

// WidgetContent mirrors the server's widget content model. All fields are
// optional and respect RFC 7396 merge-patch semantics when sent via
// Client.UpdateWidget: pointer fields omitted with nil + omitempty are
// preserved, present pointer fields overwrite, and explicit JSON null on a
// pointer (achieved only by removing omitempty) clears the field server-side.
type WidgetContent struct {
	Template        WidgetTemplate `json:"template,omitempty"`
	Icon            string         `json:"icon,omitempty"`
	Value           *float64       `json:"value,omitempty"`
	MinValue        *float64       `json:"min_value,omitempty"`
	MaxValue        *float64       `json:"max_value,omitempty"`
	Unit            string         `json:"unit,omitempty"`
	Label           string         `json:"label,omitempty"`
	Subtitle        string         `json:"subtitle,omitempty"`
	Severity        string         `json:"severity,omitempty"`
	AccentColor     string         `json:"accent_color,omitempty"`
	BackgroundColor string         `json:"background_color,omitempty"`
	TextColor       string         `json:"text_color,omitempty"`
	// Trend annotates value/gauge widgets with a directional arrow. One of
	// "up" / "down" / "flat". Ignored for other templates.
	Trend string `json:"trend,omitempty"`
	// Style is the look on any template (see WidgetStyle); StyleBySize sets it
	// for one size, keyed small, medium, large or lock_screen. Density and
	// DensityBySize are the stat_list row density the same way, one of the
	// WidgetDensity values. ValidateWidgetLooks checks all four.
	Style         WidgetStyle            `json:"style,omitempty"`
	StyleBySize   map[string]WidgetStyle `json:"style_by_size,omitempty"`
	Density       string                 `json:"density,omitempty"`
	DensityBySize map[string]string      `json:"density_by_size,omitempty"`
	// StatRows powers the stat_list template - a 1-6 row label/value list.
	// Required when template == stat_list, ignored otherwise.
	StatRows []StatRow `json:"stat_rows,omitempty"`
	// Points powers the trend template - 2-48 sparkline samples, oldest first,
	// alongside a required Value. Chart bounds come from MinValue/MaxValue when
	// set, otherwise the client auto-scales.
	Points []float64 `json:"points,omitempty"`
	// StartDate / EndDate drive the countdown template (EndDate required) and
	// self-advancing progress: a progress widget carrying both dates advances
	// its bar on device without further pushes.
	StartDate *time.Time `json:"start_date,omitempty"`
	EndDate   *time.Time `json:"end_date,omitempty"`
	// ExpiredText replaces the countdown once EndDate passes. Without it the
	// client counts up from EndDate instead.
	ExpiredText string `json:"expired_text,omitempty"`
	// BatteryDevices powers the battery template - 1-8 device rings. Required
	// when template == battery, ignored otherwise.
	BatteryDevices []BatteryDevice `json:"devices,omitempty"`
	// DeviceSort reorders BatteryDevices server-side before they are stored, so
	// the prefix each widget family renders (2 small, 4 medium, 8 large) holds
	// the devices that matter. Empty keeps the order as sent. Applies to the
	// battery template, ignored for the others.
	DeviceSort []DeviceSortKey `json:"device_sort,omitempty"`
	// Periods powers the schedule template - 1-48 periods in strictly
	// increasing start order. Required when template == schedule.
	Periods []SchedulePeriod `json:"periods,omitempty"`
	// Flow powers the flow template. Required when template == flow.
	Flow *WidgetFlow `json:"flow,omitempty"`
	// Cells powers the heatmap template - 7-154 daily values, oldest first. A
	// nil element is a day with no data and marshals as JSON null in place, so
	// every day keeps its position; at least one cell must be a number. The
	// last cell is the day of EndDate when set, otherwise the day of the
	// widget's last update. MinValue / MaxValue pin the color bands. Required
	// when template == heatmap, ignored otherwise.
	Cells []*float64 `json:"cells,omitempty"`
	// Segments cuts the progress bar, or the gauge ring in place of its four
	// quarters, into this many equal parts: 2-10, progress and gauge only (a
	// 422 on any other template). Nil keeps the default look. A PATCH that
	// moves a widget holding segments to another template must null it, which
	// this client cannot send; CreateWidget replaces the whole content.
	Segments *int `json:"segments,omitempty"`
	// Checks powers the status template's row of marks: 1-20, drawn in the
	// order sent, one mark per check for its severity. Status only, a 422 on
	// any other template, with the same PATCH caveat as Segments. Set
	// StaleAfter with it, so a source that stops reporting shows as stale.
	Checks []WidgetCheck `json:"checks,omitempty"`
	// SubtitleTimer renders the subtitle slot as a live timer on any template;
	// the static Subtitle is what older clients fall back to.
	SubtitleTimer *TimerValue `json:"subtitle_timer,omitempty"`
	// Tap-action routing on a widget. tap_action overrides the whole-widget tap
	// target; url_action / secondary_url_action render as routed buttons. Mirrors
	// the same slots on activity Content.
	TapAction          *TapAction `json:"tap_action,omitempty"`
	URLAction          *TapAction `json:"url_action,omitempty"`
	SecondaryURLAction *TapAction `json:"secondary_url_action,omitempty"`
}

// CreateWidgetRequest is the body for POST /widgets. The server upserts on
// (user, slug); a duplicate slug is not an error.
type CreateWidgetRequest struct {
	Slug         string        `json:"slug"`
	Name         string        `json:"name"`
	Content      WidgetContent `json:"content"`
	PushThrottle *int          `json:"push_throttle,omitempty"`
	// StaleAfter is how many seconds after the last update clients start
	// rendering the widget as stale (60-604800). Nil means never demoted, so
	// set it a little above the polling interval on anything that can go quiet.
	StaleAfter *int `json:"stale_after,omitempty"`
}

// UpdateWidgetRequest is the body for PATCH /widgets/{slug}. The server
// requires Content-Type "application/merge-patch+json" and applies RFC 7396
// merge semantics: present top-level fields overwrite; absent fields are
// preserved.
//
// Content is a pointer so that callers who only want to patch Name or
// PushThrottle leave it nil and the field is omitted from the wire payload
// entirely. Sending `"content":{}` would otherwise round-trip an empty
// struct through the server's struct-typed handler and risk clearing
// existing content fields.
type UpdateWidgetRequest struct {
	Name         string         `json:"name,omitempty"`
	Content      *WidgetContent `json:"content,omitempty"`
	PushThrottle *int           `json:"push_throttle,omitempty"`
	// StaleAfter re-tunes the staleness window (60-604800). Nil is omitted and
	// preserves the stored value; as with the other pointers here, omitempty
	// means this client cannot express the null-clear form.
	StaleAfter *int `json:"stale_after,omitempty"`
	// ClearContent names content keys ("subtitle", "checks") to send as JSON
	// null, which removes them from the stored content: the one way to clear
	// a field the omitempty tags leave out. A key Content sets keeps its value.
	ClearContent []string `json:"-"`
}

// MediaAttachment is a rich media attachment (image, video, or audio)
// attached to a notification. The iOS client downloads the URL and
// attaches it via UNNotificationAttachment subject to Apple's per-type
// size caps (image 10 MB, audio 5 MB, video 50 MB). HTTPS only.
type MediaAttachment struct {
	URL  string `json:"url"`
	Type string `json:"type"` // "image" | "video" | "audio"
}

// MediaImage returns a MediaAttachment for an image URL, or nil if the
// URL is empty. Convenience for integrations that forward poster art,
// monitoring screenshots, or other image media without typing the full
// literal at every call site.
func MediaImage(url string) *MediaAttachment {
	if url == "" {
		return nil
	}
	return &MediaAttachment{URL: url, Type: "image"}
}

// NotificationAction is one server-driven action button shown on a push
// notification. Tapping the button surfaces the action's `id` to the iOS
// app, which routes by ID and opens the action's `url` if set.
//
// Method, Headers and Body turn the button into a silent webhook, using the
// same routing rules the iOS dispatcher applies to TapAction:
//   - custom scheme (e.g. homeassistant://) -> opens that app; Method/Headers/
//     Body are ignored
//   - http(s) + Foreground=true -> opens the URL in Safari / the in-app browser
//   - http(s) + Foreground=false -> fires Method/Headers/Body silently
//
// Headers must total 1KB or less and Body 1024 chars or less; the server
// rejects Method/Headers/Body on custom-scheme URLs.
//
// TextInput turns the button into a reply-with-text action: tapping it shows an
// inline text field, and the typed text replaces {{input}} in Body (or is sent
// as {"text": ...} when Body has no placeholder). It requires a silent
// (Foreground=false) action; the server rejects a foreground one. With an
// http(s) URL the reply goes to that URL.
//
// Leave URL empty on a silent action (with or without TextInput) and the server
// records the tap itself: it mints a signed answer URL into the button before
// sending, marks the notification Answerable in the create response, and the
// tapped action id plus any typed text are read back with
// Client.GetNotificationAnswer. A url-less TextInput action fails with
// ErrCodeNotificationAnswerURLUnavailable on a server that cannot mint one.
type NotificationAction struct {
	ID                     string            `json:"id"`
	Title                  string            `json:"title"`
	URL                    string            `json:"url,omitempty"`
	Foreground             bool              `json:"foreground,omitempty"`
	Method                 string            `json:"method,omitempty"` // GET, POST, PUT, PATCH, DELETE, HEAD
	Headers                map[string]string `json:"headers,omitempty"`
	Body                   string            `json:"body,omitempty"`
	Destructive            bool              `json:"destructive,omitempty"`
	AuthenticationRequired bool              `json:"authentication_required,omitempty"`
	Icon                   string            `json:"icon,omitempty"` // SF Symbol name
	TextInput              bool              `json:"text_input,omitempty"`
	TextInputPlaceholder   string            `json:"text_input_placeholder,omitempty"`
	TextInputButtonTitle   string            `json:"text_input_button_title,omitempty"`
}

// SendNotificationRequest is the body for POST /notifications.
type SendNotificationRequest struct {
	Title             string               `json:"title"`
	Subtitle          string               `json:"subtitle,omitempty"`
	Body              string               `json:"body"`
	ThreadID          string               `json:"thread_id,omitempty"`
	CollapseID        string               `json:"collapse_id,omitempty"`
	Level             string               `json:"level,omitempty"`
	Volume            *float64             `json:"volume,omitempty"` // Sound volume for critical alerts (0.0-1.0)
	Source            string               `json:"source,omitempty"`
	SourceDisplayName string               `json:"source_display_name,omitempty"`
	URL               string               `json:"url,omitempty"`
	Media             *MediaAttachment     `json:"media,omitempty"`
	IconURL           string               `json:"icon_url,omitempty"`
	Metadata          map[string]string    `json:"metadata,omitempty"`
	Actions           []NotificationAction `json:"actions,omitempty"`
	// ActivitySlug links the notification to an existing activity, so tapping
	// it deep-links into that Live Activity. A slug the caller does not own is
	// rejected with 422 notification.activity_not_found before the
	// notification is persisted.
	ActivitySlug string `json:"activity_slug,omitempty"`
	// Push controls APNs delivery. Nil omits the key and the server applies
	// its default of true; BoolPtr(false) stores the notification in the inbox
	// without alerting any device. It is a pointer so that an unset field
	// cannot silently mean "inbox only".
	Push *bool `json:"push,omitempty"`
	// OpenURLOnTap makes a plain tap open URL instead of the notification
	// when the device trusts the link; other links open the notification
	// first. Needs URL, or Encrypted with the url sealed inside: the server
	// answers 422 ErrCodeNotificationOpenURLOnTapRequiresURL when neither is
	// set, and e2e.SealRequest refuses it without URL. Stays plaintext beside
	// Encrypted. Older app versions open the notification as before.
	OpenURLOnTap bool `json:"open_url_on_tap,omitempty"`
	// Target narrows which organization members get it (see
	// OrgTargetRequest). A scheduled send resolves the names when scheduled,
	// so a later rename does not change who gets it, and echoes the names on
	// ScheduledNotification.
	Target *OrgTargetRequest `json:"target,omitempty"`
	// Encrypted is a pw1 envelope that seals Title, Subtitle, Body and URL
	// end to end with the user's encryption key; leave those four empty when
	// it is set. The server stores and pushes placeholder text instead, and
	// only the user's devices holding the key read the real text. Everything
	// else stays readable to the server. This client sends what it is given;
	// shared/e2e.SealRequest moves the four fields into the envelope.
	// An organization key seals with the organization's own key instead,
	// which members add in PushWard 1.18 or later; members without it see a
	// locked notification (1.17 or later) or the placeholders (older builds).
	Encrypted string `json:"encrypted,omitempty"`
	// Acknowledge repeats the push until someone taps an action without a
	// URL, or until it expires; SentNotification.Receipt then tracks it.
	// Not with Push false or level passive.
	//
	// SendNotification retries after a network error or a 5xx under one
	// Idempotency-Key, so a send the server took before the connection
	// dropped is not sent again by those retries. Calling it twice still sends
	// twice, each copy repeating on its own: set CollapseID with it, so a newer
	// acknowledged send from the same key with the same collapse id cancels
	// the older receipt (ReceiptCancelSuperseded) and only one keeps
	// repeating. Tags at least let CancelNotificationReceiptsByTag reach both.
	Acknowledge *NotificationAcknowledge `json:"acknowledge,omitempty"`
	// Tags label an acknowledged notification so
	// CancelNotificationReceiptsByTag can stop a group of them: up to 10,
	// each 1-64 printable ASCII characters without spaces. Requires
	// Acknowledge.
	Tags []string `json:"tags,omitempty"`
	// CallbackURL gets one signed POST when the acknowledged notification is
	// acknowledged or expires (check it with VerifyCallback). https with a
	// public host, at most 2048 characters; requires Acknowledge and an
	// integration key.
	CallbackURL string `json:"callback_url,omitempty"`
}

// NotificationAcknowledge makes a notification repeat until acknowledged.
// Zero fields take the server defaults, so &NotificationAcknowledge{} is all
// defaults: RepeatSeconds 60 (30-3600, at most 50 repeats, none counted
// against the quota), ExpireSeconds 3600 (60-10800), and ActionTitle
// "Acknowledge" (1-64 characters), the label of the pw_ack button the server
// adds when no action without a URL (and not opening the app) is present.
// Any recorded answer acknowledges it.
type NotificationAcknowledge struct {
	RepeatSeconds int    `json:"repeat_seconds,omitempty"`
	ExpireSeconds int    `json:"expire_seconds,omitempty"`
	ActionTitle   string `json:"action_title,omitempty"`
}

// AckActionID is the id of the button the server adds to an acknowledged
// notification, as NotificationReceipt.ActionID reports it. A caller's own
// action cannot use it.
const AckActionID = "pw_ack"

// SentNotification is the part of the POST /notifications response a producer
// acts on. ID is what GetNotificationAnswer takes; Answerable is true when at
// least one action was sent without a URL and without Foreground, so the
// server records the answer.
// Delivery ("none", "partial" or "all") and Reason are the create-time APNs
// fan-out outcome, as on ScheduledNotification.
//
// Receipt is set when the request had Acknowledge: the notification repeats
// until acknowledged, and GetNotificationReceipt follows it from there.
type SentNotification struct {
	ID         int64                `json:"id"`
	Answerable bool                 `json:"answerable,omitempty"`
	Pushed     bool                 `json:"pushed"`
	Delivery   string               `json:"delivery,omitempty"`
	Reason     string               `json:"reason,omitempty"`
	CreatedAt  time.Time            `json:"created_at"`
	Receipt    *NotificationReceipt `json:"receipt,omitempty"`
}

// Notification receipt statuses. Only ReceiptStatusActive changes later.
const (
	ReceiptStatusActive       = "active"
	ReceiptStatusAcknowledged = "acknowledged"
	ReceiptStatusExpired      = "expired"
	ReceiptStatusCanceled     = "canceled"
)

// Why a receipt was canceled (NotificationReceipt.CancelReason).
const (
	ReceiptCancelAPI         = "api"          // CancelNotificationReceipt
	ReceiptCancelTag         = "tag"          // CancelNotificationReceiptsByTag
	ReceiptCancelSuperseded  = "superseded"   // a newer acknowledged send from the same key with the same collapse_id
	ReceiptCancelKeyRevoked  = "key_revoked"  // the sending key was revoked, expired or lost notifications access
	ReceiptCancelOrgDisabled = "org_disabled" // organizations were switched off
	ReceiptCancelRetracted   = "retracted"    // RetractNotifications under the same collapse_id, from any key of the account (only the caller's own, for an organization key scoped by groups or tags)
)

// Callback delivery statuses (NotificationReceiptCallback.Status).
const (
	CallbackStatusPending   = "pending"
	CallbackStatusDelivered = "delivered"
	CallbackStatusFailed    = "failed"
)

// NotificationReceipt tracks a notification sent with Acknowledge, as
// returned in SentNotification.Receipt, by the receipt endpoints and as the
// Data of a callback. AcknowledgedBy is the user id of whoever acknowledged
// it (the account, or an organization member when the app reported one);
// AcknowledgedByDevice names their device, on personal sends only. Finished
// receipts are kept 7 days.
type NotificationReceipt struct {
	NotificationID       int64                        `json:"notification_id"`
	Status               string                       `json:"status"`
	RepeatSeconds        int                          `json:"repeat_seconds"`
	ExpiresAt            time.Time                    `json:"expires_at"`
	RepeatsSent          int                          `json:"repeats_sent"`
	LastDeliveredAt      *time.Time                   `json:"last_delivered_at,omitempty"`
	AcknowledgedAt       *time.Time                   `json:"acknowledged_at,omitempty"`
	AcknowledgedBy       string                       `json:"acknowledged_by,omitempty"`
	AcknowledgedByDevice string                       `json:"acknowledged_by_device,omitempty"`
	ActionID             string                       `json:"action_id,omitempty"`
	CanceledAt           *time.Time                   `json:"canceled_at,omitempty"`
	CancelReason         string                       `json:"cancel_reason,omitempty"`
	Tags                 []string                     `json:"tags,omitempty"`
	Callback             *NotificationReceiptCallback `json:"callback,omitempty"`
	CreatedAt            time.Time                    `json:"created_at"`
}

// NotificationReceiptCallback is the delivery state of a receipt's
// callback_url event. LastStatusCode is the HTTP status of the latest attempt
// that got a response.
type NotificationReceiptCallback struct {
	Status         string     `json:"status"`
	Attempts       int        `json:"attempts"`
	DeliveredAt    *time.Time `json:"delivered_at,omitempty"`
	LastStatusCode int        `json:"last_status_code,omitempty"`
}

// Notification answer statuses.
const (
	AnswerStatusPending  = "pending"
	AnswerStatusAnswered = "answered"
)

// NotificationAnswer is the server-recorded answer to a notification, as
// returned by GET /notifications/answers/{id}. While Status is
// AnswerStatusPending the other fields are empty; once answered, ActionID
// names the tapped action, Text holds the reply of a TextInput action and
// AnsweredAt is set. The first tap wins; later taps do not change it.
type NotificationAnswer struct {
	NotificationID int64      `json:"notification_id"`
	Status         string     `json:"status"`
	ActionID       string     `json:"action_id,omitempty"`
	Text           *string    `json:"text,omitempty"`
	AnsweredAt     *time.Time `json:"answered_at,omitempty"`
}

// Recurrence repeats a scheduled notification on a cron rule. Cron is a
// standard 5-field expression (minute hour day-of-month month day-of-week) or
// @hourly/@daily/@weekly/@monthly/@yearly, evaluated as wall-clock time in
// Timezone (IANA name, required). Sends must be at least 15 minutes apart.
// Until (inclusive) or Count (1-1000 sends) ends the series; set at most one,
// or neither for a series that runs until canceled.
type Recurrence struct {
	Cron     string     `json:"cron"`
	Timezone string     `json:"timezone"`
	Until    *time.Time `json:"until,omitempty"`
	Count    int        `json:"count,omitempty"`
}

// ScheduleNotificationRequest is the body for POST /notifications/scheduled:
// a notification plus when to send it. SendAt must be in the future and at
// most 365 days ahead. It may be left zero when Recurrence is set: the first
// send is then the first cron match from now, or from SendAt when given, and
// that first send must still fall within 365 days. Each send counts against
// the notification quota when it happens, not when it is scheduled.
type ScheduleNotificationRequest struct {
	SendNotificationRequest
	SendAt     time.Time   `json:"send_at,omitzero"`
	Recurrence *Recurrence `json:"recurrence,omitempty"`
}

// Scheduled notification statuses. ScheduledStatusCanceled needs server
// v1.21.0; before it, canceling deleted the schedule.
const (
	ScheduledStatusScheduled = "scheduled"
	ScheduledStatusSending   = "sending"
	ScheduledStatusSent      = "sent"
	ScheduledStatusFailed    = "failed"
	ScheduledStatusCanceled  = "canceled"
)

// ScheduledNotification is a notification queued for SendAt, as returned by
// the /notifications/scheduled endpoints. The embedded request echoes the
// content, SendAt and Recurrence; NotificationID, SentAt and Delivery are set
// once it is sent, FailureReason ("quota_exceeded", "receipt_limit",
// "key_revoked", "target_deleted" or "internal_error") when it failed, and
// CanceledAt when it was canceled. receipt_limit appears only on older
// schedules: a send that comes due while 25 acknowledged notifications are
// already active now goes out once without Acknowledge instead.
//
// A repeating schedule keeps one ID for the whole series. After each send it
// goes back to ScheduledStatusScheduled with SendAt moved to the next
// occurrence; Occurrence counts the sends so far (skipped ones excluded),
// LastSentAt is the latest, and NotificationID, Delivery and FailureReason
// describe that latest send. SentAt is set only when the series is finished.
type ScheduledNotification struct {
	ID     int64  `json:"id"`
	Status string `json:"status"`
	ScheduleNotificationRequest
	Occurrence     int        `json:"occurrence,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	SentAt         *time.Time `json:"sent_at,omitempty"`
	CanceledAt     *time.Time `json:"canceled_at,omitempty"`
	LastSentAt     *time.Time `json:"last_sent_at,omitempty"`
	NotificationID *int64     `json:"notification_id,omitempty"`
	Delivery       string     `json:"delivery,omitempty"`
	Reason         string     `json:"reason,omitempty"`
	FailureReason  string     `json:"failure_reason,omitempty"`
}

// sourceDisplayNames maps source identifiers to their human-readable display names.
var sourceDisplayNames = map[string]string{
	"grafana":         "Grafana",
	"argocd":          "ArgoCD",
	"radarr":          "Radarr",
	"sonarr":          "Sonarr",
	"prowlarr":        "Prowlarr",
	"jellyfin":        "Jellyfin",
	"paperless":       "Paperless-ngx",
	"changedetection": "Changedetection.io",
	"unmanic":         "Unmanic",
	"bazarr":          "Bazarr",
	"proxmox":         "Proxmox",
	"overseerr":       "Overseerr",
	"uptimekuma":      "Uptime Kuma",
	"gatus":           "Gatus",
	"backrest":        "Backrest",
	"komodo":          "Komodo",
	"truenas":         "TrueNAS",
	"sabnzbd":         "SABnzbd",
	"github":          "GitHub",
	"forgejo":         "Forgejo",
	"bambulab":        "BambuLab",
	"octoprint":       "OctoPrint",
	"mqtt":            "MQTT",
}

// DisplayNameFor returns the display name for a source, falling back to the identifier itself.
func DisplayNameFor(source string) string {
	if name, ok := sourceDisplayNames[source]; ok {
		return name
	}
	return source
}

// FillSourceDisplayName sets SourceDisplayName from Source when not already set.
func (r *SendNotificationRequest) FillSourceDisplayName() {
	if r.SourceDisplayName == "" && r.Source != "" {
		r.SourceDisplayName = DisplayNameFor(r.Source)
	}
}

// Activity is a Live Activity as returned by GET /activities/{slug}. It is a
// read shape: every field the server owns is decoded, none are ever sent.
// Writes go through CreateActivityRequest, UpdateRequest and PatchRequest,
// which carry only the fields a producer is allowed to set.
//
// Content is the same superset used on the write path, so a read of an
// approval activity lands its server-recorded Content.Answer here, and a read
// of a checklist its ticks in Content.Items.
type Activity struct {
	Kind      string  `json:"kind"`
	ID        string  `json:"id"`
	Slug      string  `json:"slug"`
	Name      string  `json:"name"`
	State     string  `json:"state"`
	Priority  int     `json:"priority"`
	Content   Content `json:"content"`
	ChannelID string  `json:"channel_id,omitempty"`

	EndedTTL     int  `json:"ended_ttl,omitempty"`
	StaleTTL     int  `json:"stale_ttl,omitempty"`
	DismissalTTL *int `json:"dismissal_ttl,omitempty"`

	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
	EndedAt   string `json:"ended_at,omitempty"`
	DeleteAt  string `json:"delete_at,omitempty"`
}

// Activity states as returned in Activity.State. Preempted is server-set only:
// it marks an activity evicted to make room for a higher-priority one.
const (
	ActivityStateOngoing   = "ongoing"
	ActivityStateEnded     = "ended"
	ActivityStatePreempted = "preempted"
)

// Answer returns the server-recorded approval resolution, or nil when the
// round is still open (or the activity is not an approval). It is the value a
// producer polls for after posting an approval whose options carry no URL of
// their own.
func (a *Activity) Answer() *ApprovalAnswer {
	if a == nil {
		return nil
	}
	return a.Content.Answer
}

// Widget is a widget as returned by GET /widgets/{slug}. Read shape, like
// Activity: writes go through CreateWidgetRequest and UpdateWidgetRequest.
type Widget struct {
	Slug         string        `json:"slug"`
	Name         string        `json:"name"`
	Content      WidgetContent `json:"content"`
	PushThrottle int           `json:"push_throttle,omitempty"`
	StaleAfter   int           `json:"stale_after,omitempty"`
	CreatedAt    string        `json:"created_at"`
	UpdatedAt    string        `json:"updated_at"`
}
