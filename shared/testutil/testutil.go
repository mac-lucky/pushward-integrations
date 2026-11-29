package testutil

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/mac-lucky/pushward-integrations/shared/pushward"
)

// APICall records a PushWard API call made by a handler/poller under test.
type APICall struct {
	Method string
	Path   string
	Body   json.RawMessage
}

var (
	slugPattern    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,127}$`)
	hexColor       = regexp.MustCompile(`^#[0-9a-fA-F]{6}([0-9a-fA-F]{2})?$`)
	validTemplates = map[string]bool{"generic": true, "alert": true, "steps": true, "countdown": true, "timer": true, "gauge": true, "timeline": true, "board": true, "log": true, "media": true, "approval": true, "checklist": true, "code": true, "queue": true}
	// validDirections includes "" because an omitted direction counts down.
	validDirections = map[string]bool{"": true, string(pushward.CountdownDown): true, string(pushward.CountdownUp): true}
	// durationString is the server's string form of duration and goal.
	durationString = regexp.MustCompile(`^(\d+|(\d+[hms])+)$`)
	// validTrends / validLogLevels include "" because trend and level are
	// optional - an omitted value is valid; only a non-empty unknown value fails.
	validTrends     = map[string]bool{"": true, pushward.TrendUp: true, pushward.TrendDown: true, pushward.TrendFlat: true}
	validLogLevels  = map[string]bool{"": true, pushward.LogInfo: true, pushward.LogWarn: true, pushward.LogError: true}
	validTapMethods = map[string]bool{"": true, "GET": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true, "HEAD": true}
	validStates     = map[string]bool{pushward.StateOngoing: true, pushward.StateEnded: true}
	validSeverities = map[string]bool{"critical": true, "warning": true, "info": true}
	// validImageShapes includes "" because image_shape is optional; the server
	// stores an omitted shape verbatim and the client renders it as square.
	validImageShapes = map[string]bool{
		"":                                true,
		string(pushward.ImageShapePoster): true,
		string(pushward.ImageShapeSquare): true,
		string(pushward.ImageShapeCircle): true,
	}
	// imageTemplates are the only three templates the server accepts an
	// activity image on; anything else is a 422.
	imageTemplates = map[string]bool{pushward.TemplateGeneric: true, pushward.TemplateSteps: true, pushward.TemplateMedia: true}
	// validPlaybackStates includes "" because playback_state is optional; the
	// server defaults an omitted value to paused.
	validPlaybackStates = map[string]bool{
		"":                                 true,
		string(pushward.PlaybackPlaying):   true,
		string(pushward.PlaybackPaused):    true,
		string(pushward.PlaybackStopped):   true,
		string(pushward.PlaybackBuffering): true,
	}
	// approvalOptionID is the server's option-id charset: the slug charset at
	// half the length.
	approvalOptionID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)
	// validApprovalStyles includes "" because style is optional; with it
	// omitted the first option renders primary and the rest secondary.
	validApprovalStyles = map[string]bool{
		"":                                      true,
		string(pushward.ApprovalStylePrimary):   true,
		string(pushward.ApprovalStyleSecondary): true,
		string(pushward.ApprovalStyleDestructive): true,
	}
	checklistItemID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,16}$`)
	// validQueueStatuses, validRowProgress and validQueueOrders include "" because
	// each is optional: an omitted status is active, the others bar and sender.
	validQueueStatuses = map[string]bool{
		"":                               true,
		string(pushward.QueueRowActive):  true,
		string(pushward.QueueRowPending): true,
		string(pushward.QueueRowDone):    true,
		string(pushward.QueueRowFailed):  true,
	}
	validRowProgress = map[string]bool{"": true, string(pushward.QueueRowProgressBar): true, string(pushward.QueueRowProgressRing): true}
	validQueueOrders = map[string]bool{"": true, string(pushward.QueueOrderSender): true, string(pushward.QueueOrderStatus): true}
)

// Media template bounds, mirroring the server's validation. The clock-skew
// allowance is the same one the server applies to fired_at and history points.
const (
	maxMediaTitleRunes      = 128
	maxMediaDurationSeconds = 604800 // 7 days
	maxMediaExtraControls   = 3
	maxMediaClockSkew       = 300 * time.Second

	// maxTTLSeconds is the server's shared ceiling for ended_ttl and stale_ttl
	// (30 days). dismissal_ttl has its own, much lower one.
	maxTTLSeconds = 2592000
)

type createRequest struct {
	Slug         string `json:"slug"`
	Name         string `json:"name"`
	Priority     *int   `json:"priority,omitempty"`
	EndedTTL     *int   `json:"ended_ttl,omitempty"`
	StaleTTL     *int   `json:"stale_ttl,omitempty"`
	DismissalTTL *int   `json:"dismissal_ttl,omitempty"`
}

type updateRequest struct {
	State        string     `json:"state"`
	Content      apiContent `json:"content"`
	Priority     *int       `json:"priority,omitempty"`
	EndedTTL     *int       `json:"ended_ttl,omitempty"`
	StaleTTL     *int       `json:"stale_ttl,omitempty"`
	DismissalTTL *int       `json:"dismissal_ttl,omitempty"`
}

type apiContent struct {
	Template             string                             `json:"template"`
	Progress             float64                            `json:"progress"`
	State                string                             `json:"state,omitempty"`
	Icon                 string                             `json:"icon,omitempty"`
	Subtitle             string                             `json:"subtitle,omitempty"`
	CompactLabel         string                             `json:"compact_label,omitempty"`
	CompactTrailingLabel string                             `json:"compact_trailing_label,omitempty"`
	CompactTrailingIcon  string                             `json:"compact_trailing_icon,omitempty"`
	AccentColor          string                             `json:"accent_color,omitempty"`
	BackgroundColor      string                             `json:"background_color,omitempty"`
	TextColor            string                             `json:"text_color,omitempty"`
	CurrentStep          *int                               `json:"current_step,omitempty"`
	TotalSteps           *int                               `json:"total_steps,omitempty"`
	StepRows             []int                              `json:"step_rows,omitempty"`
	StepLabels           []string                           `json:"step_labels,omitempty"`
	StepColors           []string                           `json:"step_colors,omitempty"`
	StepWeights          []float64                          `json:"step_weights,omitempty"`
	URL                  string                             `json:"url,omitempty"`
	SecondaryURL         string                             `json:"secondary_url,omitempty"`
	Severity             string                             `json:"severity,omitempty"`
	FiredAt              *int64                             `json:"fired_at,omitempty"`
	SeverityLabel        string                             `json:"severity_label,omitempty"`
	RemainingTime        *int                               `json:"remaining_time,omitempty"`
	CompletionMessage    string                             `json:"completion_message,omitempty"`
	EndDate              *int64                             `json:"end_date,omitempty"`
	StartDate            *int64                             `json:"start_date,omitempty"`
	LiveProgress         *bool                              `json:"live_progress,omitempty"`
	Alarm                *bool                              `json:"alarm,omitempty"`
	SnoozeSeconds        *int                               `json:"snooze_seconds,omitempty"`
	WarningThreshold     *int                               `json:"warning_threshold,omitempty"`
	Direction            string                             `json:"direction,omitempty"`
	Goal                 any                                `json:"goal,omitempty"`
	ShowRuler            *bool                              `json:"show_ruler,omitempty"`
	Paused               *bool                              `json:"paused,omitempty"`
	Value                any                                `json:"value,omitempty"`
	MinValue             *float64                           `json:"min_value,omitempty"`
	MaxValue             *float64                           `json:"max_value,omitempty"`
	Unit                 string                             `json:"unit,omitempty"`
	Scale                string                             `json:"scale,omitempty"`
	Decimals             *int                               `json:"decimals,omitempty"`
	Smoothing            *bool                              `json:"smoothing,omitempty"`
	Thresholds           []testThreshold                    `json:"thresholds,omitempty"`
	Units                map[string]string                  `json:"units,omitempty"`
	History              map[string][]pushward.HistoryPoint `json:"history,omitempty"`
	PrimarySeries        string                             `json:"primary_series,omitempty"`
	Duration             *string                            `json:"duration,omitempty"`
	Tiles                []testBoardTile                    `json:"tiles,omitempty"`
	Lines                []testLogLine                      `json:"lines,omitempty"`
	TapAction            *testTapAction                     `json:"tap_action,omitempty"`
	URLAction            *testTapAction                     `json:"url_action,omitempty"`
	SecondaryURLAction   *testTapAction                     `json:"secondary_url_action,omitempty"`
	ImageURL             string                             `json:"image_url,omitempty"`
	ImageShape           string                             `json:"image_shape,omitempty"`
	ImageThumbhash       string                             `json:"image_thumbhash,omitempty"`
	MediaTitle           string                             `json:"media_title,omitempty"`
	PlaybackState        string                             `json:"playback_state,omitempty"`
	PositionSeconds      *float64                           `json:"position_seconds,omitempty"`
	DurationSeconds      *float64                           `json:"duration_seconds,omitempty"`
	PositionAt           *int64                             `json:"position_at,omitempty"`
	Volume               *float64                           `json:"volume,omitempty"`
	Favorite             *bool                              `json:"favorite,omitempty"`
	Controls             *testMediaControls                 `json:"controls,omitempty"`
	Options              []testApprovalOption               `json:"options,omitempty"`
	Source               string                             `json:"source,omitempty"`
	Details              []testApprovalDetail               `json:"details,omitempty"`
	OnExpire             string                             `json:"on_expire,omitempty"`
	Answer               map[string]any                     `json:"answer,omitempty"`
	Step                 *int                               `json:"step,omitempty"`
	StepCount            *int                               `json:"step_count,omitempty"`
	// tick_url is left out on purpose: the server strips it from writes.
	Items   []testChecklistItem `json:"items,omitempty"`
	AutoEnd *bool               `json:"auto_end,omitempty"`
	// Code and queue fields. Sensitive is a bool so a non-bool value fails the
	// decode, as on the server.
	Code        string         `json:"code,omitempty"`
	QR          string         `json:"qr,omitempty"`
	Sensitive   bool           `json:"sensitive,omitempty"`
	Rows        []testQueueRow `json:"rows,omitempty"`
	RowProgress string         `json:"row_progress,omitempty"`
	Order       string         `json:"order,omitempty"`
}

// testQueueRow mirrors pushward.QueueRow.
type testQueueRow struct {
	Label    string   `json:"label"`
	Status   string   `json:"status,omitempty"`
	Progress *float64 `json:"progress,omitempty"`
	Value    string   `json:"value,omitempty"`
}

// testChecklistItem mirrors pushward.ChecklistItem. Checked is typed so a
// non-bool value fails the decode, as on the server.
type testChecklistItem struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Checked *bool  `json:"checked,omitempty"`
}

// testApprovalOption mirrors pushward.ApprovalOption.
type testApprovalOption struct {
	ID         string            `json:"id"`
	Title      string            `json:"title"`
	Style      string            `json:"style,omitempty"`
	Icon       string            `json:"icon,omitempty"`
	URL        string            `json:"url,omitempty"`
	Foreground bool              `json:"foreground,omitempty"`
	Method     string            `json:"method,omitempty"`
	Headers    map[string]string `json:"headers,omitempty"`
	Body       string            `json:"body,omitempty"`
	// AuthenticationRequired is typed so a non-bool value fails the decode, as on the server.
	AuthenticationRequired bool `json:"authentication_required,omitempty"`
}

// testApprovalDetail mirrors pushward.ApprovalDetail.
type testApprovalDetail struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

type testThreshold struct {
	Value float64 `json:"value"`
	Color string  `json:"color,omitempty"`
	Label string  `json:"label,omitempty"`
}

type testBoardTile struct {
	Label     string         `json:"label"`
	Value     string         `json:"value"`
	Unit      string         `json:"unit,omitempty"`
	Icon      string         `json:"icon,omitempty"`
	Color     string         `json:"color,omitempty"`
	Trend     string         `json:"trend,omitempty"`
	URLAction *testTapAction `json:"url_action,omitempty"`
}

type testLogLine struct {
	Text  string `json:"text"`
	At    *int64 `json:"at,omitempty"`
	Level string `json:"level,omitempty"`
}

type testTapAction struct {
	URL        string            `json:"url"`
	Foreground bool              `json:"foreground,omitempty"`
	Method     string            `json:"method,omitempty"`
	Headers    map[string]string `json:"headers,omitempty"`
	Body       string            `json:"body,omitempty"`
	Title      string            `json:"title,omitempty"`
	Icon       string            `json:"icon,omitempty"`
}

// testMediaControls mirrors pushward.MediaControls: nine named slots plus up
// to three extras.
type testMediaControls struct {
	Previous   *testTapAction  `json:"previous,omitempty"`
	PlayPause  *testTapAction  `json:"play_pause,omitempty"`
	Play       *testTapAction  `json:"play,omitempty"`
	Pause      *testTapAction  `json:"pause,omitempty"`
	Next       *testTapAction  `json:"next,omitempty"`
	Stop       *testTapAction  `json:"stop,omitempty"`
	Favorite   *testTapAction  `json:"favorite,omitempty"`
	VolumeDown *testTapAction  `json:"volume_down,omitempty"`
	VolumeUp   *testTapAction  `json:"volume_up,omitempty"`
	Extra      []testTapAction `json:"extra,omitempty"`
}

// testNotificationAction mirrors pushward.NotificationAction. Unlike a tap
// action its URL is optional (an action may exist purely to surface its id to
// the app), so it gets its own validator rather than reusing validateTapAction.
type testNotificationAction struct {
	ID         string            `json:"id"`
	Title      string            `json:"title"`
	URL        string            `json:"url,omitempty"`
	Foreground bool              `json:"foreground,omitempty"`
	Method     string            `json:"method,omitempty"`
	Headers    map[string]string `json:"headers,omitempty"`
	Body       string            `json:"body,omitempty"`
	Icon       string            `json:"icon,omitempty"`
}

// testAcknowledge mirrors pushward.NotificationAcknowledge.
type testAcknowledge struct {
	RepeatSeconds int    `json:"repeat_seconds,omitempty"`
	ExpireSeconds int    `json:"expire_seconds,omitempty"`
	ActionTitle   string `json:"action_title,omitempty"`
}

// notificationRequest is the part of POST /notifications the mock checks.
type notificationRequest struct {
	Title        string                   `json:"title"`
	Subtitle     string                   `json:"subtitle,omitempty"`
	Body         string                   `json:"body"`
	URL          string                   `json:"url,omitempty"`
	Level        string                   `json:"level,omitempty"`
	CollapseID   string                   `json:"collapse_id,omitempty"`
	ActivitySlug string                   `json:"activity_slug,omitempty"`
	Actions      []testNotificationAction `json:"actions,omitempty"`
	Push         *bool                    `json:"push,omitempty"`
	Encrypted    string                   `json:"encrypted,omitempty"`
	Acknowledge  *testAcknowledge         `json:"acknowledge,omitempty"`
	Tags         []string                 `json:"tags,omitempty"`
	CallbackURL  string                   `json:"callback_url,omitempty"`
}

// Acknowledged-alert bounds, as the server applies them.
const (
	defaultAckRepeatSeconds = 60
	defaultAckExpireSeconds = 3600
	maxActiveReceipts       = 25
	maxReceiptTags          = 10
)

var receiptTagPattern = regexp.MustCompile(`^[\x21-\x7E]{1,64}$`)

// mockReceipt is a receipt as the mock holds it. key is the sender's
// Authorization header, and every read, cancel and supersede matches it
// exactly. The server scopes that way only for integration keys: an hla_ app
// token reaches every receipt on the account.
type mockReceipt struct {
	id         int64
	key        string
	collapseID string
	status     string
	reason     string
	repeat     int
	tags       []string
	created    time.Time
	expires    time.Time
	canceled   time.Time
}

// active reports whether r still repeats, expiring it first when its time
// is up, as the server's sweep would have.
func (r *mockReceipt) active(now time.Time) bool {
	if r.status == pushward.ReceiptStatusActive && !now.Before(r.expires) {
		r.status = pushward.ReceiptStatusExpired
	}
	return r.status == pushward.ReceiptStatusActive
}

func (r *mockReceipt) cancel(now time.Time, reason string) {
	r.status, r.reason, r.canceled = pushward.ReceiptStatusCanceled, reason, now
}

func (r *mockReceipt) view(now time.Time) map[string]any {
	r.active(now)
	v := map[string]any{
		"notification_id": r.id, "status": r.status, "repeat_seconds": r.repeat, "repeats_sent": 0,
		"expires_at": r.expires, "created_at": r.created,
	}
	if len(r.tags) > 0 {
		v["tags"] = r.tags
	}
	if r.status == pushward.ReceiptStatusCanceled {
		v["canceled_at"], v["cancel_reason"] = r.canceled, r.reason
	}
	return v
}

// MockOptions changes how MockPushWardServerWith answers. The zero value is
// MockPushWardServer.
type MockOptions struct {
	// NotifyStatus and ActivityStatus answer every POST /notifications and
	// POST /activities that validates (see MockPushWardServerRejecting).
	// 0 keeps the success path.
	NotifyStatus   int
	ActivityStatus int
	// AckStatus answers only the acknowledged sends, with AckCode as the
	// Problem code when it is set; a send without acknowledge still
	// succeeds. It drives a fallback that resends without acknowledge.
	AckStatus int
	AckCode   string
	// CancelStatus answers both receipt cancels, by id and by tag, once the
	// request validates. The client retries a 5xx with backoff, so a test
	// that wants a quick failure picks a 4xx.
	CancelStatus int
	// RetractStatus answers POST /notifications/retract once the request
	// validates, like CancelStatus.
	RetractStatus int
	// RetractDevices is the devices count a retract answers; nil answers 1,
	// a retract that reached a device.
	RetractDevices *int
	// WidgetStatus answers every POST /widgets that validates and every
	// PATCH /widgets/{slug}, like ActivityStatus; 403 is what a key without
	// the widgets scope gets.
	WidgetStatus int
}

// MockPushWardServer starts an httptest server that records all requests and
// validates them against the PushWard public API contract.
//
// Acknowledged sends are held as receipts the way the server holds them:
// ids count up from 1 across all sends, a newer acknowledged send from the
// same key with the same collapse_id cancels the older receipt (superseded),
// and the 26th active receipt is a 409 notification_receipt.limit_exceeded.
// GET /notifications/receipts/{id} (no long-poll), POST
// /notifications/receipts/{id}/cancel and POST /notifications/receipts/cancel
// read and cancel them; POST /notifications/retract cancels every active
// receipt under its collapse_id, whichever key sent it. Receipts expire on time but never repeat. Acknowledge
// fields out of range and more than 10 tags are a 422 with no code, from the
// server's schema; the rest of the acknowledge rules are a 400
// notification.invalid.
//
// Widgets are held too: POST /widgets stores one whole (an upsert), PATCH
// /widgets/{slug} merges onto it and is a 404 widget.not_found for a slug
// never created, and GET /widgets/{slug} reads it back.
func MockPushWardServer(t *testing.T) (*httptest.Server, *[]APICall, *sync.Mutex) {
	t.Helper()
	return mockPushWardServer(t, MockOptions{})
}

// MockPushWardServerWith is MockPushWardServer answering as opts says.
func MockPushWardServerWith(t *testing.T, opts MockOptions) (*httptest.Server, *[]APICall, *sync.Mutex) {
	t.Helper()
	return mockPushWardServer(t, opts)
}

// MockPushWardServerRejectingAck is MockPushWardServer answering status, with
// code as the Problem code when it is not empty, to every acknowledged send
// that validates. Sends without acknowledge succeed, so a sender that falls
// back to a plain send gets through on its second try.
func MockPushWardServerRejectingAck(t *testing.T, status int, code string) (*httptest.Server, *[]APICall, *sync.Mutex) {
	t.Helper()
	return mockPushWardServer(t, MockOptions{AckStatus: status, AckCode: code})
}

// MockPushWardServerRejecting is MockPushWardServer answering notifyStatus to
// every POST /notifications and activityStatus to every POST /activities. Pass
// 0 for either to keep that side on the success path, which is what separates
// the two cases worth testing: a push the server refuses while activities still
// work, and an integration key it refuses outright (401/403) or a tenant over
// quota (429), where nothing gets through. An activityStatus of 409 answers as
// the server does at the account's activity limit (activity.limit_exceeded). Handlers are expected to surface the
// latter unchanged rather than as a generic 502, since the caller is the one
// holding the key. Requests are validated before being rejected, so a test can
// tell a rejected call from a malformed one.
func MockPushWardServerRejecting(t *testing.T, notifyStatus, activityStatus int) (*httptest.Server, *[]APICall, *sync.Mutex) {
	t.Helper()
	return mockPushWardServer(t, MockOptions{NotifyStatus: notifyStatus, ActivityStatus: activityStatus})
}

// AssertUpstreamRefusalSurfaces checks that a webhook handler passes an upstream
// refusal of the caller's own key back to the caller unchanged, rather than
// collapsing it into a generic 502. The relay forwards the caller's hlk_ key
// rather than one of its own, so "the next hop rejected this key" is a fact
// about the sender's configuration, and answering Bad Gateway sends them looking
// for an outage instead.
//
// deliver builds a handler whose upstream answers status to everything and puts
// one webhook through it, returning the recorded response.
//
// 429 is deliberately not covered: the pushward client retries it five times
// with backoff, so driving it through a handler costs ~11s of sleeping to prove
// what humautil's own TestUpstreamError already covers directly.
func AssertUpstreamRefusalSurfaces(t *testing.T, deliver func(t *testing.T, status int) *httptest.ResponseRecorder) {
	t.Helper()
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			w := deliver(t, status)
			if w.Code != status {
				t.Fatalf("expected %d, got %d (%s)", status, w.Code, w.Body.String())
			}
			if status == http.StatusUnauthorized && w.Header().Get("WWW-Authenticate") == "" {
				t.Error("RFC 9110 section 15.5.2 requires a challenge on a 401")
			}
		})
	}
}

func mockPushWardServer(t *testing.T, opts MockOptions) (*httptest.Server, *[]APICall, *sync.Mutex) {
	t.Helper()
	notifyStatus, activityStatus := opts.NotifyStatus, opts.ActivityStatus
	if notifyStatus == 0 {
		notifyStatus = http.StatusCreated
	}
	var calls []APICall
	var mu sync.Mutex
	// activities is each slug's content as the server would hold it: every
	// accepted PATCH merged onto the last (RFC 7396), so a tick that names no
	// template is still validated against the template the activity has.
	// Guarded by mu.
	activities := make(map[string]map[string]any)
	// names is each slug's activity name, the state of a sensitive code card
	// without a subtitle. Guarded by mu.
	names := make(map[string]string)
	// receipts holds the acknowledged sends by notification id, and lastID
	// is the id of the latest accepted send. Guarded by mu.
	receipts := make(map[int64]*mockReceipt)
	var lastID int64
	// widgets is each slug's widget (slug, name, content) as the server holds
	// it: a POST replaces it whole, a PATCH merges onto it. Guarded by mu.
	widgets := make(map[string]map[string]any)

	mux := http.NewServeMux()

	mux.HandleFunc("POST /activities", func(w http.ResponseWriter, r *http.Request) {
		body := recordCall(&calls, &mu, r)

		var req createRequest
		if err := json.Unmarshal(body, &req); err != nil {
			respondError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
			return
		}

		if err := validateCreateRequest(&req); err != nil {
			respondError(w, http.StatusBadRequest, err.Error())
			return
		}

		if activityStatus == http.StatusConflict {
			// The only 409 the server answers here, as the create is an
			// upsert; same code and detail as the server sends.
			respondProblem(w, activityStatus, pushward.ErrCodeActivityLimitExceeded, "activity limit reached (max 50)")
			return
		}
		if activityStatus >= 400 {
			respondError(w, activityStatus, "activity rejected")
			return
		}

		// POST /activities is an upsert - always 201, never 409 for duplicate
		// slug. X-Resource-Action distinguishes the two cases.
		mu.Lock()
		action := "created"
		if _, ok := activities[req.Slug]; ok {
			action = "updated"
		}
		activities[req.Slug] = map[string]any{}
		names[req.Slug] = req.Name
		mu.Unlock()
		w.Header().Set("X-Resource-Action", action)
		w.WriteHeader(http.StatusCreated)
	})

	mux.HandleFunc("PATCH /activities/", func(w http.ResponseWriter, r *http.Request) {
		body := recordCall(&calls, &mu, r)

		slug := strings.TrimPrefix(r.URL.Path, "/activities/")
		if slug == "" {
			respondError(w, http.StatusBadRequest, "missing slug")
			return
		}

		var req updateRequest
		if err := json.Unmarshal(body, &req); err != nil {
			respondError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
			return
		}

		if err := validateUpdateFields(&req); err != nil {
			respondError(w, http.StatusBadRequest, err.Error())
			return
		}

		// The content is validated as the server sees it: the patch merged onto
		// what the activity already holds. Validating the patch on its own let a
		// poller's ticks, which carry no template, past every per-template bound
		// the server enforces, and an omitted array that no longer fit a grown
		// total_steps passed here while the server rejected the whole payload.
		var patch struct {
			Content map[string]any `json:"content"`
		}
		if err := json.Unmarshal(body, &patch); err != nil {
			respondError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
			return
		}

		mu.Lock()
		defer mu.Unlock()
		stored, exists := activities[slug]
		if !exists {
			respondError(w, http.StatusNotFound, "activity not found")
			return
		}
		merged := mergePatch(cloneJSON(stored), patch.Content)
		// Like the server on a switch into or out of a checklist, code or
		// queue, drop the inherited fields the new template refuses;
		// validateContent rejects only the ones this patch sent. Other
		// switches keep what they inherit here, though the server clears
		// those too.
		tmpl, _ := merged["template"].(string)
		var drop []string
		if tmpl != pushward.TemplateChecklist {
			drop = append(drop, "items")
		}
		if tmpl != pushward.TemplateChecklist && tmpl != pushward.TemplateQueue {
			drop = append(drop, "auto_end")
		}
		if tmpl != pushward.TemplateCode {
			drop = append(drop, "code", "qr", "sensitive")
		}
		if tmpl != pushward.TemplateQueue {
			drop = append(drop, "rows", "row_progress", "order")
		}
		switch tmpl {
		case pushward.TemplateChecklist, pushward.TemplateCode, pushward.TemplateQueue:
			drop = append(drop,
				"tiles", "lines", "alarm",
				"image_url", "image_shape", "image_thumbhash", "live_progress",
				"media_title", "playback_state", "position_seconds", "duration_seconds", "position_at", "volume", "favorite", "controls",
				"options", "source", "details", "on_expire", "answer", "step", "step_count",
				"direction", "show_ruler", "goal", "paused_at", "paused_seconds",
			)
			// A queue keeps its buttons; the other two have none.
			if tmpl != pushward.TemplateQueue {
				drop = append(drop, "url", "secondary_url", "url_action", "secondary_url_action")
			}
		}
		// A new code, or a switch into code, drops the qr and end_date it
		// would inherit, as on the server; an unchanged code keeps them.
		if tmpl == pushward.TemplateCode && merged["code"] != stored["code"] {
			drop = append(drop, "qr", "end_date")
		}
		// The server also clears an inherited set over gauge's cap (a switch
		// from a timeline with 5) rather than refuse what the caller never sent.
		if th, _ := merged["thresholds"].([]any); tmpl == pushward.TemplateGauge && len(th) > 4 {
			drop = append(drop, "thresholds")
		}
		for _, k := range drop {
			if _, sent := patch.Content[k]; !sent {
				delete(merged, k)
			}
		}
		var content apiContent
		if err := reencode(merged, &content); err != nil {
			respondError(w, http.StatusBadRequest, "invalid content: "+err.Error())
			return
		}
		if err := validateContent(&content); err != nil {
			respondError(w, http.StatusBadRequest, err.Error())
			return
		}
		// Stored only once it validates: a rejected patch leaves the activity
		// as it was, so the next patch merges onto what the server would hold.
		// That is countdown for a timer, and never the write-only paused switch.
		if merged["template"] == pushward.TemplateTimer {
			merged["template"] = pushward.TemplateCountdown
		}
		delete(merged, "paused")
		for k, v := range map[string]string{
			"compact_label":          content.CompactLabel,
			"compact_trailing_label": content.CompactTrailingLabel,
			"compact_trailing_icon":  content.CompactTrailingIcon,
		} {
			if _, ok := merged[k]; ok {
				merged[k] = v
			}
		}
		if tmpl == pushward.TemplateCode && content.Sensitive {
			content.State = cmp.Or(content.Subtitle, names[slug])
		}
		switch tmpl {
		case pushward.TemplateChecklist, pushward.TemplateCode, pushward.TemplateQueue:
			merged["progress"], merged["state"] = content.Progress, content.State
		}
		// A code card's start_date is the server's, cleared again on a switch
		// away, so a caller's never reaches the next template.
		if tmpl == pushward.TemplateCode {
			delete(merged, "start_date")
		}
		activities[slug] = merged

		w.WriteHeader(http.StatusOK)
	})

	mux.HandleFunc("POST /notifications", func(w http.ResponseWriter, r *http.Request) {
		body := recordCall(&calls, &mu, r)

		var req notificationRequest
		if err := json.Unmarshal(body, &req); err != nil {
			respondError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
			return
		}
		if err := validateAcknowledgeSchema(&req); err != nil {
			respondError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		// An encrypted send carries its text inside the envelope, so title
		// and body are required only without one. The mock checks the prefix,
		// not the full envelope form.
		if req.Encrypted != "" {
			if req.Title != "" || req.Subtitle != "" || req.Body != "" || req.URL != "" {
				respondError(w, http.StatusBadRequest, "title, subtitle, body and url go inside encrypted")
				return
			}
			if !strings.HasPrefix(req.Encrypted, "pw1.") {
				respondError(w, http.StatusBadRequest, "encrypted: not a pw1 envelope")
				return
			}
		} else {
			// 422 like the server, which checks these after the schema since
			// an encrypted send leaves them out.
			if req.Title == "" {
				respondError(w, http.StatusUnprocessableEntity, "title is required unless encrypted is set")
				return
			}
			if req.Body == "" {
				respondError(w, http.StatusUnprocessableEntity, "body is required unless encrypted is set")
				return
			}
		}
		if req.ActivitySlug != "" && !slugPattern.MatchString(req.ActivitySlug) {
			respondError(w, http.StatusBadRequest, "invalid activity_slug: "+req.ActivitySlug)
			return
		}
		if len(req.Actions) > 10 {
			respondError(w, http.StatusBadRequest, "actions must have at most 10 entries")
			return
		}
		for i, a := range req.Actions {
			if err := validateNotificationAction(a, fmt.Sprintf("actions[%d]", i)); err != nil {
				respondError(w, http.StatusBadRequest, err.Error())
				return
			}
		}
		// Last, as on the server.
		if err := validateAcknowledge(&req); err != nil {
			respondProblem(w, http.StatusBadRequest, pushward.ErrCodeNotificationInvalid, err.Error())
			return
		}

		if notifyStatus >= 400 {
			respondError(w, notifyStatus, "notification rejected")
			return
		}
		ack := req.Acknowledge
		if ack != nil && opts.AckStatus >= 400 {
			respondProblem(w, opts.AckStatus, opts.AckCode, "acknowledge rejected")
			return
		}

		mu.Lock()
		defer mu.Unlock()
		now := time.Now().UTC()
		var rec *mockReceipt
		if ack != nil {
			// The same key's active receipt with this collapse id is
			// superseded before the cap is counted, so a resend never
			// hits the limit on its own predecessor.
			key := r.Header.Get("Authorization")
			var superseded []*mockReceipt
			active := 0
			for _, rc := range receipts {
				switch {
				case !rc.active(now):
				case req.CollapseID != "" && rc.key == key && rc.collapseID == req.CollapseID:
					superseded = append(superseded, rc)
				default:
					active++
				}
			}
			if active >= maxActiveReceipts {
				respondProblem(w, http.StatusConflict, pushward.ErrCodeNotificationReceiptLimit,
					fmt.Sprintf("acknowledged notification limit reached (max %d active)", maxActiveReceipts))
				return
			}
			for _, rc := range superseded {
				rc.cancel(now, pushward.ReceiptCancelSuperseded)
			}
			rec = &mockReceipt{
				key: key, collapseID: req.CollapseID, status: pushward.ReceiptStatusActive,
				repeat: ack.RepeatSeconds, tags: req.Tags,
				created: now, expires: now.Add(time.Duration(ack.ExpireSeconds) * time.Second),
			}
		}
		lastID++
		pushed := req.Push == nil || *req.Push
		resp := map[string]any{"id": lastID, "pushed": pushed}
		// As on the server: a url-less silent action has its answer recorded.
		for _, a := range req.Actions {
			if a.URL == "" && !a.Foreground {
				resp["answerable"] = true
			}
		}
		// An acknowledged send is always answerable (the server adds a
		// pw_ack button when no action records an answer) and returns its
		// receipt.
		if rec != nil {
			rec.id = lastID
			receipts[lastID] = rec
			resp["answerable"] = true
			resp["receipt"] = rec.view(now)
		}

		w.WriteHeader(notifyStatus)
		_ = json.NewEncoder(w).Encode(resp)
	})

	// receipt looks up the {id} of a receipt request as the server would for
	// this caller, or answers it: 422 for an id that is not a number (huma's
	// path check), 404 for one this key did not send with acknowledge. Call
	// with mu held.
	receipt := func(w http.ResponseWriter, r *http.Request) *mockReceipt {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			respondError(w, http.StatusUnprocessableEntity, "id must be an integer")
			return nil
		}
		rc := receipts[id]
		if rc == nil || rc.key != r.Header.Get("Authorization") {
			respondProblem(w, http.StatusNotFound, pushward.ErrCodeNotificationReceiptNotFound,
				"notification has no receipt (it was not sent with acknowledge)")
			return nil
		}
		return rc
	}

	mux.HandleFunc("GET /notifications/receipts/{id}", func(w http.ResponseWriter, r *http.Request) {
		recordCall(&calls, &mu, r)
		mu.Lock()
		defer mu.Unlock()
		if rc := receipt(w, r); rc != nil {
			respondJSON(w, http.StatusOK, rc.view(time.Now().UTC()))
		}
	})

	// A receipt that already finished comes back unchanged.
	mux.HandleFunc("POST /notifications/receipts/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		recordCall(&calls, &mu, r)
		if opts.CancelStatus >= 400 {
			respondError(w, opts.CancelStatus, "cancel rejected")
			return
		}
		mu.Lock()
		defer mu.Unlock()
		rc := receipt(w, r)
		if rc == nil {
			return
		}
		now := time.Now().UTC()
		if rc.active(now) {
			rc.cancel(now, pushward.ReceiptCancelAPI)
		}
		respondJSON(w, http.StatusOK, rc.view(now))
	})

	mux.HandleFunc("POST /notifications/receipts/cancel", func(w http.ResponseWriter, r *http.Request) {
		body := recordCall(&calls, &mu, r)
		var req struct {
			Tag string `json:"tag"`
		}
		// The server's schema check, so a 422 without a code.
		if err := json.Unmarshal(body, &req); err != nil || !receiptTagPattern.MatchString(req.Tag) {
			respondError(w, http.StatusUnprocessableEntity, "tag must be 1-64 printable ASCII characters without spaces")
			return
		}
		if opts.CancelStatus >= 400 {
			respondError(w, opts.CancelStatus, "cancel rejected")
			return
		}
		mu.Lock()
		defer mu.Unlock()
		now := time.Now().UTC()
		key := r.Header.Get("Authorization")
		n := 0
		for _, rc := range receipts {
			if rc.key == key && rc.active(now) && slices.Contains(rc.tags, req.Tag) {
				rc.cancel(now, pushward.ReceiptCancelTag)
				n++
			}
		}
		respondJSON(w, http.StatusOK, map[string]int{"canceled": n})
	})

	// Account-wide, unlike the tag cancel: the mock holds one account, so
	// every key's receipt under the collapse id ends.
	mux.HandleFunc("POST /notifications/retract", func(w http.ResponseWriter, r *http.Request) {
		body := recordCall(&calls, &mu, r)
		var req struct {
			CollapseID string `json:"collapse_id"`
		}
		if err := json.Unmarshal(body, &req); err != nil || req.CollapseID == "" || utf8.RuneCountInString(req.CollapseID) > 64 {
			respondError(w, http.StatusUnprocessableEntity, "collapse_id must be 1-64 characters")
			return
		}
		if opts.RetractStatus >= 400 {
			respondError(w, opts.RetractStatus, "retract rejected")
			return
		}
		mu.Lock()
		defer mu.Unlock()
		now := time.Now().UTC()
		for _, rc := range receipts {
			if rc.collapseID == req.CollapseID && rc.active(now) {
				rc.cancel(now, pushward.ReceiptCancelRetracted)
			}
		}
		devices := 1
		if opts.RetractDevices != nil {
			devices = *opts.RetractDevices
		}
		respondJSON(w, http.StatusAccepted, map[string]int{"devices": devices})
	})

	mux.HandleFunc("POST /widgets", func(w http.ResponseWriter, r *http.Request) {
		body := recordCall(&calls, &mu, r)
		var req widgetRequest
		if err := json.Unmarshal(body, &req); err != nil {
			respondError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
			return
		}
		if err := validateWidget(&req); err != nil {
			respondError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		if opts.WidgetStatus >= 400 {
			respondError(w, opts.WidgetStatus, "widget rejected")
			return
		}
		var stored map[string]any
		_ = json.Unmarshal(body, &stored)
		mu.Lock()
		widgets[req.Slug] = stored
		mu.Unlock()
		respondJSON(w, http.StatusCreated, req)
	})

	// PATCH merges onto the stored widget (RFC 7396, so a null removes a key)
	// and validates the result; a slug never created is a 404
	// widget.not_found.
	mux.HandleFunc("PATCH /widgets/{slug}", func(w http.ResponseWriter, r *http.Request) {
		body := recordCall(&calls, &mu, r)
		var patch map[string]any
		if err := json.Unmarshal(body, &patch); err != nil || patch == nil {
			respondError(w, http.StatusBadRequest, "request body must be a JSON object")
			return
		}
		if opts.WidgetStatus >= 400 {
			respondError(w, opts.WidgetStatus, "widget rejected")
			return
		}
		mu.Lock()
		defer mu.Unlock()
		stored, ok := widgets[r.PathValue("slug")]
		if !ok {
			respondProblem(w, http.StatusNotFound, "widget.not_found", "widget not found")
			return
		}
		merged := mergePatch(cloneJSON(stored), patch)
		var req widgetRequest
		b, _ := json.Marshal(merged)
		if err := json.Unmarshal(b, &req); err != nil {
			respondError(w, http.StatusBadRequest, "invalid content: "+err.Error())
			return
		}
		if err := validateWidget(&req); err != nil {
			respondError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		widgets[req.Slug] = merged
		respondJSON(w, http.StatusOK, merged)
	})

	mux.HandleFunc("GET /widgets/{slug}", func(w http.ResponseWriter, r *http.Request) {
		recordCall(&calls, &mu, r)
		mu.Lock()
		defer mu.Unlock()
		stored, ok := widgets[r.PathValue("slug")]
		if !ok {
			respondProblem(w, http.StatusNotFound, "widget.not_found", "widget not found")
			return
		}
		respondJSON(w, http.StatusOK, stored)
	})

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		recordCall(&calls, &mu, r)
		w.WriteHeader(http.StatusOK)
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, &calls, &mu
}

// MockPushWardServerFailingPatches records every PushWard call and fails the
// first failPatches PATCH /activities/ requests with 400 (which the pushward
// client treats as fail-fast, keeping the test quick), succeeding on subsequent
// PATCHes. POST /activities and POST /notifications always succeed. It drives
// handler update-failure scenarios where a final ONGOING tick fails but the
// lifecycle must still proceed.
func MockPushWardServerFailingPatches(t *testing.T, failPatches int) (*httptest.Server, *[]APICall, *sync.Mutex) {
	t.Helper()
	var calls []APICall
	var mu sync.Mutex
	patchN := 0

	mux := http.NewServeMux()
	mux.HandleFunc("POST /activities", func(w http.ResponseWriter, r *http.Request) {
		recordCall(&calls, &mu, r)
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("POST /notifications", func(w http.ResponseWriter, r *http.Request) {
		recordCall(&calls, &mu, r)
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("PATCH /activities/", func(w http.ResponseWriter, r *http.Request) {
		recordCall(&calls, &mu, r)
		mu.Lock()
		patchN++
		fail := patchN <= failPatches
		mu.Unlock()
		if fail {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, &calls, &mu
}

// CountPath returns the number of recorded calls whose path equals path.
func CountPath(calls []APICall, path string) int {
	n := 0
	for _, c := range calls {
		if c.Path == path {
			n++
		}
	}
	return n
}

// CallsTo returns the recorded calls to method and path, in the order they
// were made.
func CallsTo(calls []APICall, method, path string) []APICall {
	var out []APICall
	for _, c := range calls {
		if c.Method == method && c.Path == path {
			out = append(out, c)
		}
	}
	return out
}

// GetCalls returns a snapshot of the recorded API calls.
func GetCalls(calls *[]APICall, mu *sync.Mutex) []APICall {
	mu.Lock()
	defer mu.Unlock()
	result := make([]APICall, len(*calls))
	copy(result, *calls)
	return result
}

// WaitForCalls polls until at least n calls have been recorded, then settles
// briefly and returns everything recorded by the end of that window. A loaded CI
// box gets more time instead of a flake, and a caller asserting an exact count
// still sees a call that arrives just after the nth.
func WaitForCalls(t *testing.T, calls *[]APICall, mu *sync.Mutex, n int, timeout time.Duration) []APICall {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		got := GetCalls(calls, mu)
		if len(got) >= n {
			time.Sleep(10 * time.Millisecond)
			return GetCalls(calls, mu)
		}
		if time.Now().After(deadline) {
			return got
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// UnmarshalBody decodes the JSON body of a recorded API call into v.
func UnmarshalBody(t *testing.T, raw json.RawMessage, v any) {
	t.Helper()
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatalf("failed to unmarshal body: %v (body: %s)", err, string(raw))
	}
}

// StoredWidget is the widget a MockPushWardServer holds under slug after
// every POST and PATCH so far: what a device reloading it would draw.
func StoredWidget(t *testing.T, srv *httptest.Server, slug string) pushward.Widget {
	t.Helper()
	w, err := pushward.NewClient(srv.URL, "hlk_test").GetWidget(t.Context(), slug)
	if err != nil {
		t.Fatalf("GET /widgets/%s: %v", slug, err)
	}
	return *w
}

// Thumbhash is a real ThumbHash (of a 32x48 gradient), so a payload carrying it
// survives the base64 validation MockPushWardServer applies to image_thumbhash.
// Pair it with poster.Static to give a handler artwork without a network fetch.
const Thumbhash = "WfcJhRqPdTeXeIhXiXiYd3BmB/eH"

// LastActivityUpdate returns the content of the last PATCH /activities call,
// which is the frame that actually reaches the Lock Screen.
func LastActivityUpdate(t *testing.T, calls []APICall) pushward.Content {
	t.Helper()
	for i := len(calls) - 1; i >= 0; i-- {
		if calls[i].Method == "PATCH" {
			var update pushward.UpdateRequest
			UnmarshalBody(t, calls[i].Body, &update)
			return update.Content
		}
	}
	t.Fatal("no PATCH /activities call recorded")
	return pushward.Content{}
}

// AssertImageTrio checks the three activity image fields together: a shape
// without a URL or a hash renders nothing, so they are only ever meaningful as
// a set.
func AssertImageTrio(t *testing.T, c pushward.Content, wantURL, wantHash string, wantShape pushward.ImageShape) {
	t.Helper()
	if c.ImageURL != wantURL {
		t.Errorf("image_url = %q, want %q", c.ImageURL, wantURL)
	}
	if c.ImageThumbhash != wantHash {
		t.Errorf("image_thumbhash = %q, want %q", c.ImageThumbhash, wantHash)
	}
	if c.ImageShape != wantShape {
		t.Errorf("image_shape = %q, want %q", c.ImageShape, wantShape)
	}
}

func recordCall(calls *[]APICall, mu *sync.Mutex, r *http.Request) json.RawMessage {
	body, _ := io.ReadAll(r.Body)
	mu.Lock()
	*calls = append(*calls, APICall{
		Method: r.Method,
		Path:   r.URL.Path,
		Body:   json.RawMessage(body),
	})
	mu.Unlock()
	return json.RawMessage(body)
}

func respondError(w http.ResponseWriter, status int, msg string) {
	respondProblem(w, status, "", msg)
}

// respondProblem is respondError with the Problem code the client exposes
// as HTTPError.Code; an empty code is left out, as the server leaves it out
// of a schema check's 422.
func respondProblem(w http.ResponseWriter, status int, code, msg string) {
	p := map[string]any{
		"type":   "about:blank",
		"title":  http.StatusText(status),
		"status": status,
		"detail": msg,
	}
	if code != "" {
		p["code"] = code
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(p)
}

func respondJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// validateAcknowledgeSchema is the part of the acknowledged-alert rules that
// lives in the server's OpenAPI schema. huma checks it before the handler
// runs and answers 422 with no code. An omitted field (0 here) takes the
// server default instead.
func validateAcknowledgeSchema(req *notificationRequest) error {
	if len(req.Tags) > maxReceiptTags {
		return fmt.Errorf("tags must have at most %d entries", maxReceiptTags)
	}
	ack := req.Acknowledge
	if ack == nil {
		return nil
	}
	if ack.RepeatSeconds != 0 && (ack.RepeatSeconds < 30 || ack.RepeatSeconds > 3600) {
		return fmt.Errorf("acknowledge.repeat_seconds must be between 30 and 3600")
	}
	if ack.ExpireSeconds != 0 && (ack.ExpireSeconds < 60 || ack.ExpireSeconds > 10800) {
		return fmt.Errorf("acknowledge.expire_seconds must be between 60 and 10800")
	}
	if utf8.RuneCountInString(ack.ActionTitle) > 64 {
		return fmt.Errorf("acknowledge.action_title must be at most 64 characters")
	}
	return nil
}

// validateAcknowledge is the handler's check of the acknowledged-alert
// fields, each refusal a 400 notification.invalid: tags and callback_url need
// acknowledge, acknowledge needs a push that alerts, pw_ack is reserved, the
// button it adds needs room among the actions, and each tag must match the
// pattern. Like the server it fills the defaults and de-duplicates the tags
// in place.
func validateAcknowledge(req *notificationRequest) error {
	ack := req.Acknowledge
	if ack == nil {
		if len(req.Tags) > 0 || req.CallbackURL != "" {
			return fmt.Errorf("tags and callback_url require acknowledge")
		}
		return nil
	}
	if req.Push != nil && !*req.Push {
		return fmt.Errorf("acknowledge requires push")
	}
	if req.Level == pushward.LevelPassive {
		return fmt.Errorf("acknowledge is not available for level passive")
	}
	if ack.RepeatSeconds == 0 {
		ack.RepeatSeconds = defaultAckRepeatSeconds
	}
	if ack.ExpireSeconds == 0 {
		ack.ExpireSeconds = defaultAckExpireSeconds
	}

	answerable := false
	for _, a := range req.Actions {
		if a.ID == pushward.AckActionID {
			return fmt.Errorf("actions[].id pw_ack is reserved for the acknowledge button")
		}
		answerable = answerable || (a.URL == "" && !a.Foreground)
	}
	if !answerable && len(req.Actions) >= 10 {
		return fmt.Errorf("acknowledge adds an acknowledge button, and 10 actions leave no room for it")
	}

	tags := make([]string, 0, len(req.Tags))
	for _, tag := range req.Tags {
		if !receiptTagPattern.MatchString(tag) {
			return fmt.Errorf("tags must be 1-64 printable ASCII characters without spaces")
		}
		if !slices.Contains(tags, tag) {
			tags = append(tags, tag)
		}
	}
	req.Tags = tags

	// The server also refuses private and cluster hosts, and a callback
	// sent with anything but an integration key; the mock checks only the
	// scheme and host.
	if req.CallbackURL != "" {
		if u, err := url.Parse(req.CallbackURL); err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
			return fmt.Errorf("callback_url must be an https URL with a host")
		}
	}
	return nil
}

func validateCreateRequest(req *createRequest) error {
	if req.Slug == "" {
		return fmt.Errorf("slug is required")
	}
	if !slugPattern.MatchString(req.Slug) {
		return fmt.Errorf("slug must match ^[a-zA-Z0-9][a-zA-Z0-9_-]{0,127}$")
	}
	if req.Name == "" {
		return fmt.Errorf("name is required")
	}
	if utf8.RuneCountInString(req.Name) > 256 {
		return fmt.Errorf("name must be at most 256 runes")
	}
	if req.Priority != nil && (*req.Priority < 0 || *req.Priority > 10) {
		return fmt.Errorf("priority must be 0-10")
	}
	if err := validateTTLs(req.EndedTTL, req.StaleTTL); err != nil {
		return err
	}
	// dismissal_ttl allows 0 where the other two do not: it is the "remove the
	// card immediately" value, and the whole reason the field is a pointer.
	return validateDismissalTTL(req.DismissalTTL)
}

// validateTTLs range-checks the ended/stale pair, which the create and update
// paths bound identically.
func validateTTLs(endedTTL, staleTTL *int) error {
	if endedTTL != nil && (*endedTTL < 1 || *endedTTL > maxTTLSeconds) {
		return fmt.Errorf("ended_ttl must be 1-%d", maxTTLSeconds)
	}
	if staleTTL != nil && (*staleTTL < 1 || *staleTTL > maxTTLSeconds) {
		return fmt.Errorf("stale_ttl must be 1-%d", maxTTLSeconds)
	}
	return nil
}

func validateDismissalTTL(v *int) error {
	if v != nil && (*v < 0 || *v > pushward.DismissalTTLMax) {
		return fmt.Errorf("dismissal_ttl must be 0-%d", pushward.DismissalTTLMax)
	}
	return nil
}

// validateUpdateFields checks everything on a PATCH but its content, which is
// validated after the merge (see the PATCH handler).
func validateUpdateFields(req *updateRequest) error {
	// state is optional under RFC 7396 merge-patch - an absent field means
	// "preserve server-side value". Only validate when present (non-empty).
	if req.State != "" && !validStates[req.State] {
		return fmt.Errorf("state must be ongoing or ended")
	}
	if req.Priority != nil && (*req.Priority < 0 || *req.Priority > 10) {
		return fmt.Errorf("priority must be 0-10")
	}
	if err := validateTTLs(req.EndedTTL, req.StaleTTL); err != nil {
		return err
	}
	return validateDismissalTTL(req.DismissalTTL)
}

// mergePatch applies src onto dst per RFC 7396: null removes a key, an object
// merges into the object under the same key, anything else replaces it. dst is
// mutated and returned; a nil dst starts empty.
func mergePatch(dst, src map[string]any) map[string]any {
	if dst == nil {
		dst = make(map[string]any, len(src))
	}
	for k, v := range src {
		switch v := v.(type) {
		case nil:
			delete(dst, k)
		case map[string]any:
			sub, _ := dst[k].(map[string]any)
			dst[k] = mergePatch(sub, v)
		default:
			dst[k] = v
		}
	}
	return dst
}

// cloneJSON deep-copies a decoded JSON object, so a merge can be thrown away
// when its result does not validate.
func cloneJSON(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		if sub, ok := v.(map[string]any); ok {
			out[k] = cloneJSON(sub)
			continue
		}
		out[k] = v
	}
	return out
}

// reencode decodes a JSON object into a typed struct by way of its wire form,
// which is what the validators are written against.
func reencode(m map[string]any, into any) error {
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, into)
}

// iconName is the charset the server holds compact_trailing_icon to: every SF
// Symbol and mdi: name fits it.
var iconName = regexp.MustCompile(`^[A-Za-z0-9._:-]*$`)

func validateContent(c *apiContent) error {
	// Under merge-patch, template may be absent on ticks; only per-template
	// required-field validation is gated on it.
	if c.Template != "" && !validTemplates[c.Template] {
		return fmt.Errorf("template must be one of: generic, alert, steps, countdown, timer, gauge, timeline, board, log, media, approval, checklist, code, queue")
	}
	// The server overwrites progress and state on a checklist with the
	// checked count before their caps, whatever the caller sent, and does the
	// same on a queue (the mean over the rows) and a code card.
	switch c.Template {
	case pushward.TemplateChecklist:
		c.Progress, c.State = 0, ""
		if n := len(c.Items); n > 0 {
			done := 0
			for _, it := range c.Items {
				if it.Checked != nil && *it.Checked {
					done++
				}
			}
			c.Progress, c.State = float64(done)/float64(n), fmt.Sprintf("%d of %d", done, n)
		}
	case pushward.TemplateQueue:
		c.Progress, c.State = 0, ""
		if n := len(c.Rows); n > 0 {
			sum, done := 0.0, 0
			for _, r := range c.Rows {
				switch r.Status {
				case string(pushward.QueueRowDone):
					sum++
					done++
				case string(pushward.QueueRowPending):
				default:
					if r.Progress != nil && *r.Progress >= 0 && *r.Progress <= 1 {
						sum += *r.Progress
					}
				}
			}
			c.Progress, c.State = sum/float64(n), fmt.Sprintf("%d of %d", done, n)
		}
	case pushward.TemplateCode:
		// start_date is the server's too. A sensitive card's state is the
		// subtitle or the activity name, which the PATCH handler writes.
		c.Progress, c.State, c.StartDate = 0, c.Code, nil
	}
	if c.Progress < 0 || c.Progress > 1 {
		return fmt.Errorf("progress must be 0.0-1.0")
	}
	if c.RemainingTime != nil && *c.RemainingTime < 0 {
		return fmt.Errorf("remaining_time must be >= 0")
	}
	if utf8.RuneCountInString(c.State) > 256 {
		return fmt.Errorf("content.state must be at most 256 runes")
	}
	if utf8.RuneCountInString(c.Subtitle) > 256 {
		return fmt.Errorf("subtitle must be at most 256 runes")
	}
	// The server trims the compact ear fields before it caps them, and stores
	// the trimmed value.
	c.CompactLabel = strings.TrimSpace(c.CompactLabel)
	c.CompactTrailingLabel = strings.TrimSpace(c.CompactTrailingLabel)
	c.CompactTrailingIcon = strings.TrimSpace(c.CompactTrailingIcon)
	if utf8.RuneCountInString(c.CompactLabel) > pushward.MaxCompactLabelRunes {
		return fmt.Errorf("compact_label must be at most %d runes", pushward.MaxCompactLabelRunes)
	}
	if utf8.RuneCountInString(c.CompactTrailingLabel) > pushward.MaxCompactTrailingLabelRunes {
		return fmt.Errorf("compact_trailing_label must be at most %d runes", pushward.MaxCompactTrailingLabelRunes)
	}
	if utf8.RuneCountInString(c.CompactTrailingIcon) > pushward.MaxCompactTrailingIconRunes {
		return fmt.Errorf("compact_trailing_icon must be at most %d runes", pushward.MaxCompactTrailingIconRunes)
	}
	if !iconName.MatchString(c.CompactTrailingIcon) {
		return fmt.Errorf("compact_trailing_icon must be an SF Symbol or mdi: icon name (letters, digits, '.', '-', '_' and ':')")
	}
	if utf8.RuneCountInString(c.CompletionMessage) > 512 {
		return fmt.Errorf("completion_message must be at most 512 runes")
	}
	if utf8.RuneCountInString(c.Icon) > 128 {
		return fmt.Errorf("icon must be at most 128 runes")
	}
	if err := validateURL(c.URL, "url"); err != nil {
		return err
	}
	if err := validateURL(c.SecondaryURL, "secondary_url"); err != nil {
		return err
	}
	// url / secondary_url (and the structured tap-action slots) are accepted on
	// every template but approval, checklist and code, whose validators refuse them -
	// the server no longer gates tap routing to steps/alert.
	if err := validateColor(c.AccentColor, "accent_color"); err != nil {
		return err
	}
	if err := validateColor(c.BackgroundColor, "background_color"); err != nil {
		return err
	}
	if err := validateColor(c.TextColor, "text_color"); err != nil {
		return err
	}
	if err := validateTapAction(c.TapAction, "tap_action"); err != nil {
		return err
	}
	if err := validateTapAction(c.URLAction, "url_action"); err != nil {
		return err
	}
	if err := validateTapAction(c.SecondaryURLAction, "secondary_url_action"); err != nil {
		return err
	}
	if err := validateImageFields(c); err != nil {
		return err
	}
	if err := validateMedia(c); err != nil {
		return err
	}
	if err := validateApprovalFields(c); err != nil {
		return err
	}
	if err := validateClockFields(c); err != nil {
		return err
	}
	if c.Template != "" {
		if len(c.Items) > 0 && c.Template != pushward.TemplateChecklist {
			return fmt.Errorf("items are only valid on the checklist template, got %q", c.Template)
		}
		if c.AutoEnd != nil && c.Template != pushward.TemplateChecklist && c.Template != pushward.TemplateQueue {
			return fmt.Errorf("auto_end is only valid on the checklist and queue templates, got %q", c.Template)
		}
		if (c.Code != "" || c.QR != "" || c.Sensitive) && c.Template != pushward.TemplateCode {
			return fmt.Errorf("code, qr and sensitive are only supported by the %q template", pushward.TemplateCode)
		}
		if (len(c.Rows) > 0 || c.RowProgress != "" || c.Order != "") && c.Template != pushward.TemplateQueue {
			return fmt.Errorf("rows, row_progress and order are only supported by the %q template", pushward.TemplateQueue)
		}
	}
	if err := validateWindow(c); err != nil {
		return err
	}

	switch c.Template {
	case "alert":
		if err := validateAlert(c); err != nil {
			return err
		}
	case "steps":
		if err := validateSteps(c); err != nil {
			return err
		}
	case pushward.TemplateCountdown, pushward.TemplateTimer:
		if err := validateCountdown(c); err != nil {
			return err
		}
	case "gauge":
		if err := validateGauge(c); err != nil {
			return err
		}
	case "timeline":
		if err := validateTimeline(c); err != nil {
			return err
		}
	case "board":
		if err := validateBoard(c); err != nil {
			return err
		}
	case "log":
		if err := validateLog(c); err != nil {
			return err
		}
	case "approval":
		if err := validateApproval(c); err != nil {
			return err
		}
	case pushward.TemplateChecklist:
		if err := validateChecklist(c); err != nil {
			return err
		}
	case pushward.TemplateCode:
		if err := validateCode(c); err != nil {
			return err
		}
	case pushward.TemplateQueue:
		if err := validateQueue(c); err != nil {
			return err
		}
	}

	return nil
}

// codeLineBreaks are the characters the server refuses in a code: each would
// put it on two lines.
const codeLineBreaks = "\n\r\v\f\u0085\u2028\u2029"

// validateNoRowsOrButtons is the refusal checklist, code and queue share, as
// on the server: the board and log rows and alarm belong to other templates,
// and buttons is false on the templates whose card has no room for the two
// button slots and their legacy url strings.
func validateNoRowsOrButtons(c *apiContent, buttons bool, why string) error {
	if len(c.Tiles) > 0 || len(c.Lines) > 0 {
		return fmt.Errorf("tiles and lines are not valid on the %s template", c.Template)
	}
	if !buttons && (c.URL != "" || c.SecondaryURL != "" || c.URLAction != nil || c.SecondaryURLAction != nil) {
		return fmt.Errorf("url, secondary_url, url_action and secondary_url_action are not valid on the %s template; %s", c.Template, why)
	}
	if c.Alarm != nil {
		return fmt.Errorf("alarm is not valid on the %s template", c.Template)
	}
	return nil
}

// validateCode re-implements the server's code rules: a one-line code of
// 1-16 runes, a qr payload of at most 84 bytes, and no board tiles, log
// lines, button slots, alarm or live_progress sent with it (the PATCH handler
// has already dropped inherited ones). The image, checklist and queue gates
// in validateContent refuse their fields here.
func validateCode(c *apiContent) error {
	if err := validateNoRowsOrButtons(c, false, "the card has no buttons"); err != nil {
		return err
	}
	if c.LiveProgress != nil {
		return fmt.Errorf("live_progress is filled by the server on the code template")
	}
	if n := utf8.RuneCountInString(c.Code); n < 1 || n > 16 {
		return fmt.Errorf("code is required and must be between 1 and 16 characters, got %d", n)
	}
	if strings.ContainsAny(c.Code, codeLineBreaks) {
		return fmt.Errorf("code must be one line")
	}
	if len(c.QR) > 84 {
		return fmt.Errorf("qr must be at most 84 bytes, got %d", len(c.QR))
	}
	return nil
}

// validateQueue re-implements the server's queue rules: 1-8 rows with a
// label of 1-40 runes, a known status, progress 0..1 and a value of at most
// 16 runes, a known row_progress and order, and no board tiles, log lines,
// alarm or live_progress (the PATCH handler has already dropped inherited
// ones). The buttons stay: a queue may carry one.
func validateQueue(c *apiContent) error {
	if err := validateNoRowsOrButtons(c, true, ""); err != nil {
		return err
	}
	if c.LiveProgress != nil {
		return fmt.Errorf("live_progress is not valid on the queue template")
	}
	if len(c.Rows) < 1 || len(c.Rows) > 8 {
		return fmt.Errorf("rows must have between 1 and 8 entries for queue template, got %d", len(c.Rows))
	}
	for i, r := range c.Rows {
		if n := utf8.RuneCountInString(r.Label); n < 1 || n > 40 {
			return fmt.Errorf("rows[%d].label is required and at most 40 runes", i)
		}
		if !validQueueStatuses[r.Status] {
			return fmt.Errorf("rows[%d].status must be one of active, pending, done, failed", i)
		}
		if r.Progress != nil && (*r.Progress < 0 || *r.Progress > 1) {
			return fmt.Errorf("rows[%d].progress must be 0.0-1.0", i)
		}
		if utf8.RuneCountInString(r.Value) > 16 {
			return fmt.Errorf("rows[%d].value must be at most 16 runes", i)
		}
	}
	if !validRowProgress[c.RowProgress] {
		return fmt.Errorf("row_progress must be one of bar, ring")
	}
	if !validQueueOrders[c.Order] {
		return fmt.Errorf("order must be one of sender, status")
	}
	return nil
}

// validateChecklist re-implements the server's checklist rules: 1-8 items
// with unique ids of 1-16 [A-Za-z0-9_-] characters and labels of 1-40 runes,
// and no board tiles, log lines, button slots or alarm sent with it (the PATCH
// handler has already dropped inherited ones). The approval, media, clock and
// image gates in validateContent already refuse their fields here.
func validateChecklist(c *apiContent) error {
	if err := validateNoRowsOrButtons(c, false, "every item is a tap target"); err != nil {
		return err
	}
	if len(c.Items) < 1 || len(c.Items) > 8 {
		return fmt.Errorf("items must have between 1 and 8 entries for checklist template, got %d", len(c.Items))
	}
	seen := make(map[string]bool, len(c.Items))
	for i, it := range c.Items {
		if !checklistItemID.MatchString(it.ID) {
			return fmt.Errorf("items[%d].id must be 1-16 characters of A-Z, a-z, 0-9, '_' or '-'", i)
		}
		if seen[it.ID] {
			return fmt.Errorf("items[%d].id %q is already used", i, it.ID)
		}
		seen[it.ID] = true
		if n := utf8.RuneCountInString(it.Label); n < 1 || n > 40 {
			return fmt.Errorf("items[%d].label is required and at most 40 runes", i)
		}
	}
	return nil
}

// validateWindow holds the rules that travel with the start_date..end_date
// window onto every template that carries one: countdown counts it down, the
// steps template animates its current pill across it and generic fills the
// whole bar. They cannot sit with the countdown rules, since a poller's tick
// re-anchors the window on a patch that names no template.
func validateWindow(c *apiContent) error {
	if c.EndDate != nil && *c.EndDate <= 0 {
		return fmt.Errorf("end_date must be > 0")
	}
	if c.StartDate != nil {
		if *c.StartDate <= 0 {
			return fmt.Errorf("start_date must be > 0")
		}
		if c.EndDate != nil && *c.StartDate >= *c.EndDate {
			return fmt.Errorf("start_date must be < end_date")
		}
	}
	if c.LiveProgress != nil && *c.LiveProgress && c.EndDate == nil {
		return fmt.Errorf("live_progress requires end_date")
	}
	if c.SnoozeSeconds != nil && (*c.SnoozeSeconds < 60 || *c.SnoozeSeconds > 3600) {
		return fmt.Errorf("snooze_seconds must be 60-3600")
	}
	return nil
}

// validateApprovalFields is the off-template gate: approval fields on any
// other template are a 422, same shape as validateMedia's gate. Answer counts
// here (the server's hasApprovalFields includes it) even though on the
// approval template itself a client-sent answer is stripped, not rejected.
func validateApprovalFields(c *apiContent) error {
	hasApproval := len(c.Options) > 0 || c.Source != "" || len(c.Details) > 0 ||
		c.OnExpire != "" || c.Answer != nil || c.Step != nil || c.StepCount != nil
	if hasApproval && c.Template != "" && c.Template != pushward.TemplateApproval {
		return fmt.Errorf("options, source, details, on_expire, answer, step and step_count are only valid on the approval template, got %q", c.Template)
	}
	return nil
}

// validateApproval re-implements the server's approval template rules: 2-4
// options with unique slug-charset ids, the two generic button slots
// reserved, step and step_count together with 1 <= step <= step_count <= 10,
// and on_expire tied to end_date and an option id. The per-option
// rules live in validateApprovalOption. The server also fills an empty method
// with POST on http(s) options (not echoed here; the mock is stateless) and
// strips a client-sent answer instead of rejecting it.
func validateApproval(c *apiContent) error {
	if len(c.Options) < 2 || len(c.Options) > 4 {
		return fmt.Errorf("options must have 2-4 entries for approval template, got %d", len(c.Options))
	}
	if c.URLAction != nil || c.SecondaryURLAction != nil {
		return fmt.Errorf("url_action and secondary_url_action are not valid on the approval template")
	}
	if c.Alarm != nil || c.SnoozeSeconds != nil {
		return fmt.Errorf("alarm and snooze_seconds are not valid on the approval template")
	}
	seen := make(map[string]bool, len(c.Options))
	for i := range c.Options {
		field := fmt.Sprintf("options[%d]", i)
		o := &c.Options[i]
		if err := validateApprovalOption(o, field, len(c.Options)); err != nil {
			return err
		}
		if seen[o.ID] {
			return fmt.Errorf("%s.id %q is already used", field, o.ID)
		}
		seen[o.ID] = true
	}
	if utf8.RuneCountInString(c.Source) > 24 {
		return fmt.Errorf("source must be at most 24 runes")
	}
	if len(c.Details) > 2 {
		return fmt.Errorf("details must have at most 2 entries")
	}
	for i, d := range c.Details {
		if d.Label == "" || utf8.RuneCountInString(d.Label) > 24 {
			return fmt.Errorf("details[%d].label is required and at most 24 runes", i)
		}
		if d.Value == "" || utf8.RuneCountInString(d.Value) > 64 {
			return fmt.Errorf("details[%d].value is required and at most 64 runes", i)
		}
	}
	// Checked on the merged content, like the server: a next-step patch that
	// carries only step is fine while step_count is stored.
	if (c.Step == nil) != (c.StepCount == nil) {
		return fmt.Errorf("step and step_count must be set together")
	}
	if c.StepCount != nil {
		if *c.StepCount < 1 || *c.StepCount > 10 {
			return fmt.Errorf("step_count must be between 1 and 10, got %d", *c.StepCount)
		}
		if *c.Step < 1 || *c.Step > *c.StepCount {
			return fmt.Errorf("step must be between 1 and step_count (%d), got %d", *c.StepCount, *c.Step)
		}
	}
	if c.OnExpire == "" {
		return nil
	}
	if c.EndDate == nil {
		return fmt.Errorf("on_expire requires end_date")
	}
	if c.OnExpire != pushward.ApprovalAnswerNone && !seen[c.OnExpire] {
		return fmt.Errorf("on_expire must be \"none\" or an option id, got %q", c.OnExpire)
	}
	return nil
}

// validateApprovalOption checks one answer button: its identity (slug-shaped
// id, short title, known style, and an icon once total reaches three, where
// the buttons render as icon-first tiles), then its routing.
//
// Mode A is the producer's own endpoint, validated like any other action and,
// on http(s), always silent. Mode B omits url entirely and leaves the slot
// for the signed answer URL the server fills in: that fill overwrites method
// with POST and passes headers and body through untouched, so none of the
// three is rejected here. Foreground still is - the filled URL is http(s),
// where the server refuses the foreground shape (an explicit false marshals
// away and reads as absent).
func validateApprovalOption(o *testApprovalOption, field string, total int) error {
	if !approvalOptionID.MatchString(o.ID) {
		return fmt.Errorf("%s.id is required and must be slug-shaped (at most 64 chars)", field)
	}
	if o.Title == "" || utf8.RuneCountInString(o.Title) > 24 {
		return fmt.Errorf("%s.title is required and at most 24 runes", field)
	}
	if !validApprovalStyles[o.Style] {
		return fmt.Errorf("%s.style must be primary, secondary or destructive", field)
	}
	if utf8.RuneCountInString(o.Icon) > 64 {
		return fmt.Errorf("%s.icon must be at most 64 runes", field)
	}
	if o.Icon == "" && total >= 3 {
		return fmt.Errorf("%s.icon is required with three or more options", field)
	}
	if o.URL == "" {
		if o.Foreground {
			return fmt.Errorf("%s.foreground must not be true without a url: the server fills an http(s) answer url and approval options are silent webhooks", field)
		}
		// The fill makes the option http(s), so the body cap still applies.
		if utf8.RuneCountInString(o.Body) > 1024 {
			return fmt.Errorf("%s.body must be at most 1024 characters", field)
		}
		return nil
	}
	action := testTapAction{URL: o.URL, Foreground: o.Foreground, Method: o.Method, Headers: o.Headers, Body: o.Body}
	return validateSilentAction(&action, field, "approval options")
}

func validateAlert(c *apiContent) error {
	if !validSeverities[c.Severity] {
		return fmt.Errorf("severity is required and must be critical, warning, or info")
	}
	if utf8.RuneCountInString(c.SeverityLabel) > pushward.MaxSeverityLabelRunes {
		return fmt.Errorf("severity_label must be at most %d runes", pushward.MaxSeverityLabelRunes)
	}
	if c.FiredAt != nil && *c.FiredAt <= 0 {
		return fmt.Errorf("fired_at must be > 0")
	}
	return nil
}

func validateSteps(c *apiContent) error {
	if c.TotalSteps == nil {
		return fmt.Errorf("total_steps is required for steps template")
	}
	if *c.TotalSteps < 1 {
		return fmt.Errorf("total_steps must be >= 1")
	}
	if c.CurrentStep == nil {
		return fmt.Errorf("current_step is required for steps template")
	}
	if *c.CurrentStep < 0 || *c.CurrentStep > *c.TotalSteps {
		return fmt.Errorf("current_step must be >= 0 and <= total_steps")
	}
	if c.StepRows != nil {
		if len(c.StepRows) != *c.TotalSteps {
			return fmt.Errorf("step_rows length must equal total_steps")
		}
		for i, v := range c.StepRows {
			if v < pushward.MinStepRows || v > pushward.MaxStepRows {
				return fmt.Errorf("step_rows[%d] must be %d-%d", i, pushward.MinStepRows, pushward.MaxStepRows)
			}
		}
	}
	if c.StepLabels != nil {
		if len(c.StepLabels) != *c.TotalSteps {
			return fmt.Errorf("step_labels length must equal total_steps")
		}
		for i, label := range c.StepLabels {
			if utf8.RuneCountInString(label) > pushward.MaxStepLabelLen {
				return fmt.Errorf("step_labels[%d] must be at most %d runes", i, pushward.MaxStepLabelLen)
			}
		}
	}
	if c.StepColors != nil && len(c.StepColors) != *c.TotalSteps {
		return fmt.Errorf("step_colors length must equal total_steps")
	}
	if c.StepWeights != nil {
		if len(c.StepWeights) != *c.TotalSteps {
			return fmt.Errorf("step_weights length must equal total_steps")
		}
		for i, w := range c.StepWeights {
			if w < 0 {
				return fmt.Errorf("step_weights[%d] must not be negative", i)
			}
		}
	}
	return nil
}

// validateClockFields is the off-template gate for the countdown clock, the
// shape of validateApprovalFields.
func validateClockFields(c *apiContent) error {
	hasClock := c.Direction != "" || c.Goal != nil || c.ShowRuler != nil || c.Paused != nil
	if hasClock && c.Template != "" && c.Template != pushward.TemplateCountdown && c.Template != pushward.TemplateTimer {
		return fmt.Errorf("direction, show_ruler, goal and paused are only valid on the timer (countdown) template, got %q", c.Template)
	}
	return nil
}

func validateCountdown(c *apiContent) error {
	if !validDirections[c.Direction] {
		return fmt.Errorf("direction must be down or up, got %q", c.Direction)
	}
	if c.Direction == string(pushward.CountdownUp) {
		// The server starts a new run on a flip to up and drops the stored
		// down-only fields; the mock does not, so a test that flips a stored
		// countdown has to null them in the same patch.
		if c.EndDate != nil || c.Duration != nil || c.WarningThreshold != nil ||
			c.CompletionMessage != "" || c.Alarm != nil || c.SnoozeSeconds != nil {
			return fmt.Errorf("end_date, duration, warning_threshold, completion_message, alarm and snooze_seconds are not used when direction is up")
		}
		return validateGoal(c.Goal)
	}
	if c.Goal != nil {
		return fmt.Errorf("goal is only used when direction is up")
	}
	// The window's own bounds are validateWindow's, on every template.
	if c.EndDate == nil {
		return fmt.Errorf("end_date is required for countdown template")
	}
	if c.WarningThreshold != nil && *c.WarningThreshold < 0 {
		return fmt.Errorf("warning_threshold must be >= 0")
	}
	return nil
}

// maxGoalSeconds is the server's 5-year cap on goal (and duration).
const maxGoalSeconds = 157788000

// validateGoal takes goal the way the server does: integer seconds, or a
// duration string like 2h or 1h30m.
func validateGoal(goal any) error {
	switch g := goal.(type) {
	case nil:
		return nil
	case float64:
		if g != float64(int64(g)) || g < 1 || g > maxGoalSeconds {
			return fmt.Errorf("goal must be whole seconds from 1 to %d, got %v", maxGoalSeconds, g)
		}
		return nil
	case string:
		if !durationString.MatchString(g) {
			return fmt.Errorf("goal must be integer seconds or a duration string (30s, 1h30m), got %q", g)
		}
		return nil
	default:
		return fmt.Errorf("goal must be integer seconds or a duration string")
	}
}

func validateGauge(c *apiContent) error {
	if c.Value == nil {
		return fmt.Errorf("value is required for gauge template")
	}
	v, ok := toFloat64(c.Value)
	if !ok {
		return fmt.Errorf("gauge value must be a number")
	}
	if c.MinValue == nil {
		return fmt.Errorf("min_value is required for gauge template")
	}
	if c.MaxValue == nil {
		return fmt.Errorf("max_value is required for gauge template")
	}
	if *c.MinValue >= *c.MaxValue {
		return fmt.Errorf("min_value must be < max_value")
	}
	if v < *c.MinValue || v > *c.MaxValue {
		return fmt.Errorf("value must be >= min_value and <= max_value")
	}
	if utf8.RuneCountInString(c.Unit) > 32 {
		return fmt.Errorf("unit must be at most 32 runes")
	}
	return validateThresholds(c, 4)
}

// validateThresholds bounds thresholds on a template that draws them; limit
// is that template's cap (timeline 5, gauge 4).
func validateThresholds(c *apiContent, limit int) error {
	if len(c.Thresholds) > limit {
		return fmt.Errorf("thresholds must have at most %d entries, got %d", limit, len(c.Thresholds))
	}
	for i, th := range c.Thresholds {
		if err := validateColor(th.Color, fmt.Sprintf("thresholds[%d].color", i)); err != nil {
			return err
		}
		if utf8.RuneCountInString(th.Label) > 12 {
			return fmt.Errorf("thresholds[%d].label must be at most 12 runes", i)
		}
	}
	return nil
}

func validateTimeline(c *apiContent) error {
	if c.Value == nil {
		return fmt.Errorf("value is required for timeline template")
	}
	values := toStringFloat64Map(c.Value)
	if values == nil {
		return fmt.Errorf("timeline value must be a labeled map (e.g. {\"CPU\": 72.5})")
	}
	if c.Scale != "" {
		switch c.Scale {
		case "linear", "logarithmic":
		default:
			return fmt.Errorf("scale must be \"linear\" or \"logarithmic\", got %q", c.Scale)
		}
	}
	if c.Decimals != nil && (*c.Decimals < 0 || *c.Decimals > 10) {
		return fmt.Errorf("decimals must be between 0 and 10, got %d", *c.Decimals)
	}
	if utf8.RuneCountInString(c.Unit) > 32 {
		return fmt.Errorf("unit must be at most 32 runes")
	}
	if err := validateThresholds(c, 5); err != nil {
		return err
	}
	if len(values) > 4 {
		return fmt.Errorf("value must have at most 4 series, got %d", len(values))
	}
	for k := range values {
		if utf8.RuneCountInString(k) > 32 {
			return fmt.Errorf("value key %q must be at most 32 characters", k)
		}
	}
	horizon := time.Now().Add(maxMediaClockSkew).Unix()
	for name, points := range c.History {
		for i, p := range points {
			if p.Timestamp <= 0 || p.Timestamp > horizon {
				return fmt.Errorf("history[%q][%d].timestamp must be > 0 and not in the future", name, i)
			}
		}
	}
	return nil
}

func validateBoard(c *apiContent) error {
	if len(c.Tiles) < 1 || len(c.Tiles) > 4 {
		return fmt.Errorf("tiles must have between 1 and 4 entries for board template, got %d", len(c.Tiles))
	}
	for i, tile := range c.Tiles {
		if tile.Label == "" {
			return fmt.Errorf("tiles[%d].label is required", i)
		}
		if utf8.RuneCountInString(tile.Label) > 32 {
			return fmt.Errorf("tiles[%d].label must be at most 32 characters", i)
		}
		if tile.Value == "" {
			return fmt.Errorf("tiles[%d].value is required", i)
		}
		if utf8.RuneCountInString(tile.Value) > 16 {
			return fmt.Errorf("tiles[%d].value must be at most 16 characters", i)
		}
		if utf8.RuneCountInString(tile.Unit) > 8 {
			return fmt.Errorf("tiles[%d].unit must be at most 8 characters", i)
		}
		if utf8.RuneCountInString(tile.Icon) > 128 {
			return fmt.Errorf("tiles[%d].icon must be at most 128 characters", i)
		}
		if err := validateColor(tile.Color, fmt.Sprintf("tiles[%d].color", i)); err != nil {
			return err
		}
		if !validTrends[tile.Trend] {
			return fmt.Errorf("tiles[%d].trend must be one of up, down, flat", i)
		}
		if err := validateTapAction(tile.URLAction, fmt.Sprintf("tiles[%d].url_action", i)); err != nil {
			return err
		}
	}
	return nil
}

// validateTapAction mirrors the server's TapAction.Validate for the checks the
// mock cares about, adding the url-is-required rule on top of the shared action
// shape. It does not reproduce the server's full http-only cross-field matrix:
// the mock is a contract sanity check, not a reimplementation. Custom schemes
// (e.g. homeassistant://) are allowed.
func validateTapAction(a *testTapAction, field string) error {
	if a == nil {
		return nil
	}
	if a.URL == "" {
		return fmt.Errorf("%s.url is required", field)
	}
	return validateActionShape(actionShape{URL: a.URL, Method: a.Method, Title: a.Title, Icon: a.Icon, Body: a.Body}, field)
}

// validateNotificationAction mirrors the server's NotificationAction validation
// for the checks the mock cares about. As with validateTapAction this is a
// contract sanity check, not a reimplementation of the server's cross-field
// matrix. Unlike a tap action, url is optional: an action may exist only to
// surface its id to the app.
func validateNotificationAction(a testNotificationAction, field string) error {
	if a.ID == "" {
		return fmt.Errorf("%s.id is required", field)
	}
	if a.Title == "" {
		return fmt.Errorf("%s.title is required", field)
	}
	if utf8.RuneCountInString(a.ID) > 64 {
		return fmt.Errorf("%s.id must be at most 64 characters", field)
	}
	return validateActionShape(actionShape{URL: a.URL, Method: a.Method, Title: a.Title, Icon: a.Icon, Body: a.Body}, field)
}

// actionShape is the field set that tap actions and notification actions
// validate identically. It mirrors the server's ActionFields/ValidateAction
// split, where the shared URL/method/caps rules live in one place and each
// action type layers on its own required-field rules.
type actionShape struct {
	URL, Method, Title, Icon, Body string
}

func validateActionShape(a actionShape, field string) error {
	if a.URL != "" && blockedScheme(a.URL) {
		return fmt.Errorf("%s.url scheme is not allowed", field)
	}
	if !validTapMethods[strings.ToUpper(a.Method)] {
		return fmt.Errorf("%s.method must be one of GET, POST, PUT, PATCH, DELETE, HEAD", field)
	}
	if utf8.RuneCountInString(a.Title) > 64 {
		return fmt.Errorf("%s.title must be at most 64 characters", field)
	}
	if utf8.RuneCountInString(a.Icon) > 64 {
		return fmt.Errorf("%s.icon must be at most 64 characters", field)
	}
	if utf8.RuneCountInString(a.Body) > 1024 {
		return fmt.Errorf("%s.body must be at most 1024 characters", field)
	}
	return nil
}

// blockedScheme reports whether a URL uses a scheme the server rejects outright
// on any action object.
func blockedScheme(rawURL string) bool {
	lower := strings.ToLower(rawURL)
	for _, bad := range []string{"javascript:", "data:", "file:", "vbscript:"} {
		if strings.HasPrefix(lower, bad) {
			return true
		}
	}
	return false
}

func validateLog(c *apiContent) error {
	if len(c.Lines) < 1 || len(c.Lines) > 20 {
		return fmt.Errorf("lines must have between 1 and 20 entries for log template, got %d", len(c.Lines))
	}
	for i, line := range c.Lines {
		if line.Text == "" {
			return fmt.Errorf("lines[%d].text is required", i)
		}
		if utf8.RuneCountInString(line.Text) > 512 {
			return fmt.Errorf("lines[%d].text must be at most 512 characters", i)
		}
		if !validLogLevels[line.Level] {
			return fmt.Errorf("lines[%d].level must be one of info, warn, error", i)
		}
	}
	return nil
}

// validateImageFields mirrors the server's activity-image rules. It is
// deliberately stricter than validateURL and does not reuse it: an activity
// image is https-only with a host and no userinfo, while url / secondary_url
// still accept plain http.
//
// The template gate only fires when the template is present. Under merge-patch
// a tick may omit it, and the mock is stateless - it cannot know the stored
// template - so a template-less patch carrying image fields passes here and is
// left to the real server.
func validateImageFields(c *apiContent) error {
	hasImage := c.ImageURL != "" || c.ImageShape != "" || c.ImageThumbhash != ""
	if hasImage && c.Template != "" && !imageTemplates[c.Template] {
		return fmt.Errorf("image_url, image_shape and image_thumbhash are only valid on the generic, steps and media templates, got %q", c.Template)
	}
	if c.ImageURL != "" {
		if utf8.RuneCountInString(c.ImageURL) > 2048 {
			return fmt.Errorf("image_url must be at most 2048 runes")
		}
		u, err := url.Parse(c.ImageURL)
		if err != nil {
			return fmt.Errorf("image_url is not a valid URL: %w", err)
		}
		if u.Scheme != "https" {
			return fmt.Errorf("image_url must use https")
		}
		if u.Host == "" {
			return fmt.Errorf("image_url must have a host")
		}
		if u.User != nil {
			return fmt.Errorf("image_url must not carry userinfo")
		}
	}
	if !validImageShapes[c.ImageShape] {
		return fmt.Errorf("image_shape must be one of poster, square, circle")
	}
	if c.ImageThumbhash != "" {
		if len(c.ImageThumbhash) > 64 {
			return fmt.Errorf("image_thumbhash must be at most 64 characters")
		}
		if _, err := base64.StdEncoding.DecodeString(c.ImageThumbhash); err != nil {
			return fmt.Errorf("image_thumbhash must be padded standard-alphabet base64: %w", err)
		}
	}
	return nil
}

// validateMedia mirrors the server's media-template rules. Like
// validateImageFields it runs on every payload rather than from the template
// switch: the eight media fields are all optional, so the template case would
// have nothing required to check, while a position tick under merge-patch may
// omit the template and its bounds still matter. The template gate only fires
// when the template is present; a template-less patch carrying media fields is
// left to the real server, since the mock is stateless.
//
// Not reproduced: the server also defaults an empty method to POST on http(s)
// controls (the mock does not echo content back) and rejects fields it does
// not know (JSON here decodes leniently).
func validateMedia(c *apiContent) error {
	hasMedia := c.MediaTitle != "" || c.PlaybackState != "" || c.PositionSeconds != nil ||
		c.DurationSeconds != nil || c.PositionAt != nil || c.Volume != nil || c.Favorite != nil ||
		c.Controls != nil
	if hasMedia && c.Template != "" && c.Template != pushward.TemplateMedia {
		return fmt.Errorf("media_title, playback_state, position_seconds, duration_seconds, position_at, volume, favorite and controls are only valid on the media template, got %q", c.Template)
	}
	if utf8.RuneCountInString(c.MediaTitle) > maxMediaTitleRunes {
		return fmt.Errorf("media_title must be at most %d runes", maxMediaTitleRunes)
	}
	if !validPlaybackStates[c.PlaybackState] {
		return fmt.Errorf("playback_state must be one of playing, paused, stopped, buffering")
	}
	if c.PositionSeconds != nil && *c.PositionSeconds < 0 {
		return fmt.Errorf("position_seconds must be >= 0")
	}
	if c.DurationSeconds != nil && (*c.DurationSeconds <= 0 || *c.DurationSeconds > maxMediaDurationSeconds) {
		return fmt.Errorf("duration_seconds must be > 0 and at most %d", maxMediaDurationSeconds)
	}
	if c.Volume != nil && (*c.Volume < 0 || *c.Volume > 1) {
		return fmt.Errorf("volume must be 0.0-1.0")
	}
	if c.PositionAt != nil {
		if *c.PositionAt <= 0 {
			return fmt.Errorf("position_at must be > 0")
		}
		if *c.PositionAt > time.Now().Add(maxMediaClockSkew).Unix() {
			return fmt.Errorf("position_at must not be more than %s in the future", maxMediaClockSkew)
		}
	}
	return validateMediaControls(c.Controls)
}

// validateMediaControls checks every control slot with the shared tap-action
// rules plus the two media-only ones: an http(s) slot is a silent webhook and
// may not ask for the foreground, and an extra button has no fixed glyph so
// it must bring its own icon.
func validateMediaControls(mc *testMediaControls) error {
	if mc == nil {
		return nil
	}
	slots := []struct {
		name   string
		action *testTapAction
	}{
		{"previous", mc.Previous},
		{"play_pause", mc.PlayPause},
		{"play", mc.Play},
		{"pause", mc.Pause},
		{"next", mc.Next},
		{"stop", mc.Stop},
		{"favorite", mc.Favorite},
		{"volume_down", mc.VolumeDown},
		{"volume_up", mc.VolumeUp},
	}
	for _, s := range slots {
		if err := validateSilentAction(s.action, "controls."+s.name, "media controls"); err != nil {
			return err
		}
	}
	if len(mc.Extra) > maxMediaExtraControls {
		return fmt.Errorf("controls.extra must have at most %d entries, got %d", maxMediaExtraControls, len(mc.Extra))
	}
	for i := range mc.Extra {
		field := fmt.Sprintf("controls.extra[%d]", i)
		if err := validateSilentAction(&mc.Extra[i], field, "media controls"); err != nil {
			return err
		}
		if mc.Extra[i].Icon == "" {
			return fmt.Errorf("%s.icon is required", field)
		}
	}
	return nil
}

// validateSilentAction is the rule the action slots that only ever fire in
// the background share: the tap-action shape, plus the refusal to open the
// foreground from an http(s) URL. kind names the slot family in the error
// ("media controls", "approval options").
func validateSilentAction(a *testTapAction, field, kind string) error {
	if err := validateTapAction(a, field); err != nil {
		return err
	}
	if a != nil && a.Foreground && isHTTPURL(a.URL) {
		return fmt.Errorf("%s.foreground must not be true on an http(s) url: %s are silent webhooks", field, kind)
	}
	return nil
}

func isHTTPURL(raw string) bool {
	lower := strings.ToLower(raw)
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}

func validateURL(u, field string) error {
	if u == "" {
		return nil
	}
	if utf8.RuneCountInString(u) > 2048 {
		return fmt.Errorf("%s must be at most 2048 runes", field)
	}
	if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		return fmt.Errorf("%s must start with http:// or https://", field)
	}
	return nil
}

func validateColor(c, field string) error {
	if c == "" {
		return nil
	}
	if hexColor.MatchString(c) {
		return nil
	}
	return fmt.Errorf("%s must be hex (#RRGGBB or #RRGGBBAA)", field)
}

func toFloat64(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

func toStringFloat64Map(v any) map[string]float64 {
	switch m := v.(type) {
	case map[string]float64:
		return m
	case map[string]any:
		result := make(map[string]float64, len(m))
		for k, val := range m {
			f, ok := toFloat64(val)
			if !ok {
				return nil
			}
			result[k] = f
		}
		return result
	default:
		return nil
	}
}

// RequireValueMap extracts a map[string]float64 from a polymorphic value field,
// failing the test if the value is nil or not a map.
func RequireValueMap(t testing.TB, v any) map[string]float64 {
	t.Helper()
	m := toStringFloat64Map(v)
	if m == nil {
		t.Fatalf("expected map[string]float64, got %T", v)
	}
	return m
}

// widgetRequest is the part of a POST /widgets body the mock checks.
type widgetRequest struct {
	Slug    string `json:"slug"`
	Name    string `json:"name"`
	Content struct {
		Template string `json:"template"`
		Label    string `json:"label,omitempty"`
		Subtitle string `json:"subtitle,omitempty"`
		Severity string `json:"severity,omitempty"`
		Segments *int   `json:"segments,omitempty"`
		Checks   []struct {
			Label    string `json:"label"`
			Severity string `json:"severity"`
		} `json:"checks,omitempty"`
	} `json:"content"`
}

var (
	validWidgetTemplates = map[string]bool{
		"value": true, "progress": true, "status": true, "gauge": true, "stat_list": true, "trend": true,
		"countdown": true, "battery": true, "schedule": true, "flow": true, "heatmap": true,
	}
	validWidgetSeverities = map[string]bool{"info": true, "warning": true, "critical": true, "success": true}
)

// validateWidget re-implements the server's create rules for the fields the
// bridges send: slug, name, template, label, subtitle and severity, the 2-10
// segments of progress and gauge, and the 1-20 checks of status with a label
// of 1-32 runes that is not blank and a severity, case as written.
func validateWidget(req *widgetRequest) error {
	c := &req.Content
	switch {
	case !slugPattern.MatchString(req.Slug):
		return fmt.Errorf("slug must match ^[a-zA-Z0-9][a-zA-Z0-9_-]{0,127}$")
	case req.Name == "" || utf8.RuneCountInString(req.Name) > 256:
		return fmt.Errorf("name is required and at most 256 runes")
	case !validWidgetTemplates[c.Template]:
		return fmt.Errorf("content.template %q is not a widget template", c.Template)
	case utf8.RuneCountInString(c.Label) > 256 || utf8.RuneCountInString(c.Subtitle) > 256:
		return fmt.Errorf("content.label and content.subtitle must be at most 256 runes")
	case c.Severity != "" && !validWidgetSeverities[c.Severity]:
		return fmt.Errorf("content.severity must be one of info, warning, critical, success")
	}
	if c.Segments != nil {
		if *c.Segments < 2 || *c.Segments > 10 {
			return fmt.Errorf("segments must be between 2 and 10, got %d", *c.Segments)
		}
		if c.Template != "progress" && c.Template != "gauge" {
			return fmt.Errorf("segments is only available for templates \"progress\" and \"gauge\", not %q", c.Template)
		}
	}
	if len(c.Checks) > 0 && c.Template != "status" {
		return fmt.Errorf("checks is only available for template \"status\", not %q", c.Template)
	}
	if len(c.Checks) > 20 {
		return fmt.Errorf("checks must have at most 20 entries, got %d", len(c.Checks))
	}
	for i, ch := range c.Checks {
		if strings.TrimSpace(ch.Label) == "" || utf8.RuneCountInString(ch.Label) > 32 {
			return fmt.Errorf("checks[%d].label must not be empty or exceed 32 characters", i)
		}
		if !validWidgetSeverities[ch.Severity] {
			return fmt.Errorf("checks[%d].severity must be one of info, warning, critical, success", i)
		}
	}
	return nil
}
