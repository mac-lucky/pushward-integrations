package pushward

import (
	"bytes"
	"context"
	crand "crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// maxRetryAfter caps how long a server-supplied Retry-After (header or
// problem.retry_after_ms) may park the calling goroutine. Legitimate throttle
// windows are seconds; this bounds a hostile or buggy value while still
// honoring realistic backoff requests.
const maxRetryAfter = 2 * time.Minute

// boundedDelay converts a server-supplied count of unit into a Duration that
// never exceeds maxRetryAfter. The bound is applied before the multiplication,
// not after: a count large enough to overflow int64 would otherwise come out
// negative, and a negative delay skips the backoff, slips past the retry
// budget and fires the timer at once, which is the opposite of a throttle.
// Zero and negative counts are "no hint".
func boundedDelay(n int64, unit time.Duration) time.Duration {
	if n <= 0 {
		return 0
	}
	if n > int64(maxRetryAfter/unit) {
		return maxRetryAfter
	}
	return time.Duration(n) * unit
}

// parseRetryAfter parses a Retry-After header value as either seconds or HTTP-date.
// Returns 0 if the header is empty or unparseable.
func parseRetryAfter(header string) time.Duration {
	if header == "" {
		return 0
	}
	seconds, err := strconv.ParseInt(header, 10, 64)
	if err == nil {
		return boundedDelay(seconds, time.Second)
	}
	if errors.Is(err, strconv.ErrRange) {
		// More digits than int64 holds is still a number, and a huge one; a
		// negative one is as meaningless as any other negative count.
		if strings.HasPrefix(header, "-") {
			return 0
		}
		return maxRetryAfter
	}
	if t, err := http.ParseTime(header); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

// throttleDelay picks how long to wait before retrying a throttled request:
// the Retry-After header first, else the Problem body's retry_after_ms. The
// result is clamped to maxRetryAfter so a misbehaving or compromised server
// cannot park the calling goroutine for hours. Zero means "no server hint",
// leaving the caller on its exponential backoff.
func throttleDelay(retryAfterHeader string, problemRetryAfterMs int64) time.Duration {
	d := parseRetryAfter(retryAfterHeader)
	if d == 0 {
		d = boundedDelay(problemRetryAfterMs, time.Millisecond)
	}
	return min(d, maxRetryAfter)
}

// ResultInfo is passed to the onResult callback after each API call completes.
type ResultInfo struct {
	Operation string // "create" or "update"
	Attempts  int    // 1 = no retries
	Err       error
	Duration  time.Duration
}

// Client is the PushWard API client used by all integrations.
//
// Logging policy: the client never logs an error it returns. Callers already
// log the returned error, and every field they might want is on the typed
// *HTTPError (or the *QuotaExceededError / *ActivityLimitError wrapping it) or
// on ResultInfo (attempts, duration). It logs only conditions a caller cannot
// otherwise observe, such as being throttled mid-retry.
type Client struct {
	httpClient  *http.Client
	baseURL     string
	apiKey      string
	onResult    func(context.Context, ResultInfo)
	breaker     Breaker
	retryBudget time.Duration
}

// ClientOption configures a Client.
type ClientOption func(*Client)

// WithHTTPClient sets a custom HTTP client (e.g. with an instrumented transport).
func WithHTTPClient(c *http.Client) ClientOption {
	return func(cl *Client) { cl.httpClient = c }
}

// WithOnResult registers a callback invoked after each API call completes.
func WithOnResult(fn func(context.Context, ResultInfo)) ClientOption {
	return func(cl *Client) { cl.onResult = fn }
}

// WithCircuitBreaker attaches a circuit breaker to the client. A nil cb means
// no breaker.
func WithCircuitBreaker(cb *CircuitBreaker) ClientOption {
	return func(cl *Client) {
		// A nil *CircuitBreaker stored in the interface field would not
		// compare equal to nil and would panic on the first call.
		if cb == nil {
			cl.breaker = nil
			return
		}
		cl.breaker = cb
	}
}

// WithBreaker attaches any Breaker implementation. A nil b, a nil
// *CircuitBreaker included, means no breaker.
func WithBreaker(b Breaker) ClientOption {
	if cb, ok := b.(*CircuitBreaker); ok {
		return WithCircuitBreaker(cb)
	}
	return func(cl *Client) { cl.breaker = b }
}

// WithRetryBudget caps the total wall-clock time a single call may spend
// sleeping between retries. Once the next backoff would push the call past the
// budget, it stops retrying and returns the last error instead of sleeping.
//
// Zero, the default, means unlimited: a background poller can afford to sit
// through the full backoff schedule. Request-scoped callers cannot. A relay
// serving webhooks from an HTTP handler must set this, because a server that
// keeps answering 429 with a large Retry-After would otherwise park the
// handler goroutine for maxRetryAfter on each of the remaining attempts. Note
// that Go's http.Server WriteTimeout does not cancel the handler's context, so
// nothing else bounds that park.
//
// The budget covers sleeping only. A call can still exceed it by up to one
// http.Client timeout, since the final attempt is already in flight.
func WithRetryBudget(d time.Duration) ClientOption {
	return func(cl *Client) { cl.retryBudget = d }
}

// NewClient creates a new PushWard API client.
func NewClient(baseURL, apiKey string, opts ...ClientOption) *Client {
	c := &Client{
		httpClient: &http.Client{Timeout: 10 * time.Second},
		baseURL:    baseURL,
		apiKey:     apiKey,
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

// idempotencyKeyCtx carries the Idempotency-Key of one call into
// doWithRetryInto, which sends it on every attempt.
type idempotencyKeyCtx struct{}

// withIdempotencyKey gives one send call a fresh random Idempotency-Key, so a
// retry of a POST the server already took returns that first send instead of
// sending it again. Two calls still make two sends.
func withIdempotencyKey(ctx context.Context) context.Context {
	return context.WithValue(ctx, idempotencyKeyCtx{}, crand.Text())
}

// doWithRetry executes an HTTP request with exponential backoff and jitter.
// It handles 429 rate limiting (Retry-After header), retries on 5xx and network
// errors, and returns immediately on 2xx or non-retryable 4xx errors.
// The handleConflict callback, if non-nil, is invoked on 409 responses; it
// receives the response body and returns (done bool, err error). If done is
// true, doWithRetry returns err immediately.
// If contentType is empty, "application/json" is used. Widget PATCH requests
// must pass "application/merge-patch+json" to satisfy RFC 7396 content
// negotiation enforced by pushward-server.
//
// It runs a request whose success body is not needed. It is the common case:
// every write in this client discards the 2xx body.
func (c *Client) doWithRetry(ctx context.Context, operation, method, url, contentType string, body interface{}, handleConflict func([]byte) (bool, error)) error {
	return c.doWithRetryInto(ctx, operation, method, url, contentType, body, handleConflict, nil)
}

// doWithRetryInto is doWithRetry plus an optional decode sink. When out is
// non-nil the 2xx body is JSON-decoded into it; when nil the body is drained
// and dropped, which is what every write path wants. Retry, backoff, throttle
// and breaker behavior are identical either way - only the success branch
// differs.
func (c *Client) doWithRetryInto(ctx context.Context, operation, method, url, contentType string, body interface{}, handleConflict func([]byte) (bool, error), out any) error {
	if c.breaker != nil && !c.breaker.Allow() {
		err := ErrCircuitOpen
		if c.onResult != nil {
			c.onResult(ctx, ResultInfo{Operation: operation, Attempts: 0, Err: err})
		}
		return err
	}

	start := time.Now()

	var reqBody []byte
	if body != nil {
		var err error
		reqBody, err = json.Marshal(body)
		if err != nil {
			// The breaker may have admitted this as a half-open probe; the
			// request never reached the backend, so re-arm rather than wedge.
			if c.breaker != nil {
				c.breaker.Abort()
			}
			return fmt.Errorf("marshaling request body: %w", err)
		}
	}

	var lastErr error
	var lastThrottled bool
	var budgetExhausted bool
	var retryAfterOverride time.Duration
	attempts := 0
	for attempt := 0; attempt < 5; attempt++ {
		if attempt > 0 {
			backoff := retryAfterOverride
			if backoff == 0 {
				// Integer-based exponential backoff capped at 30s with equal jitter.
				base := min(time.Second<<(attempt-1), 30*time.Second)
				backoff = base/2 + rand.N(base/2) // #nosec G404 -- jitter for retry backoff, not security-sensitive
			}
			retryAfterOverride = 0
			// Stop rather than sleep past the budget: the sleep would be pure
			// dead time for a request-scoped caller.
			if c.retryBudget > 0 && time.Since(start)+backoff > c.retryBudget {
				budgetExhausted = true
				break
			}
			slog.Debug("retrying PushWard request", "method", method, "url", url, "attempt", attempt+1, "backoff", backoff)
			retryTimer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				retryTimer.Stop()
				// Probe abandoned before reaching the backend; re-arm the
				// breaker so a half-open probe is not left dangling.
				if c.breaker != nil {
					c.breaker.Abort()
				}
				return ctx.Err()
			case <-retryTimer.C:
			}
		}

		attempts++

		var bodyReader io.Reader
		if reqBody != nil {
			bodyReader = bytes.NewReader(reqBody)
		}

		httpReq, err := http.NewRequestWithContext(ctx, method, url, bodyReader)
		if err != nil {
			if c.breaker != nil {
				c.breaker.Abort()
			}
			return fmt.Errorf("creating request: %w", err)
		}
		if reqBody != nil {
			ct := contentType
			if ct == "" {
				ct = "application/json"
			}
			httpReq.Header.Set("Content-Type", ct)
		}
		httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
		if key, ok := ctx.Value(idempotencyKeyCtx{}).(string); ok {
			httpReq.Header.Set("Idempotency-Key", key)
		}

		resp, err := c.httpClient.Do(httpReq)
		if err != nil {
			lastErr = fmt.Errorf("sending request: %w", err)
			lastThrottled = false
			continue
		}

		if resp.StatusCode == http.StatusConflict && handleConflict != nil {
			respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			_ = resp.Body.Close()
			if done, cerr := handleConflict(respBody); done {
				// Backend answered (409) - it is reachable but this is not a
				// success, so it must not zero the closed-state failure streak.
				c.recordResult(ctx, operation, attempts, start, cerr, breakerReachable)
				return cerr
			}
			// If handleConflict says not done, fall through to default handling
			lastErr = fmt.Errorf("conflict (409)")
			lastThrottled = false
			continue
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			var decodeErr error
			if out != nil {
				// Bounded like the error path below. A success body here is a
				// single resource or one list page, never a stream.
				respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
				switch {
				case err != nil:
					decodeErr = fmt.Errorf("reading response body: %w", err)
				default:
					if err := json.Unmarshal(respBody, out); err != nil {
						decodeErr = fmt.Errorf("decoding response body: %w", err)
					}
				}
			} else {
				_, _ = io.Copy(io.Discard, resp.Body)
			}
			_ = resp.Body.Close()
			// breakerHealthy even when the body did not decode: the backend
			// answered 2xx, so it is up. A malformed body is a contract drift
			// or a bug on this side, and no retry can fix either - so the
			// error is returned without being retried and without faulting
			// the (relay-wide shared) breaker.
			c.recordResult(ctx, operation, attempts, start, decodeErr, breakerHealthy)
			return decodeErr
		}

		// Read body for error diagnostics. Problem bodies routinely exceed
		// a few hundred bytes (type URL + detail + errors array), so cap at
		// 64 KiB - enough for any realistic Problem, still bounded.
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()

		problem := parseProblem(respBody)

		if resp.StatusCode == http.StatusTooManyRequests {
			// quota.exceeded is a sticky monthly cap, not transient
			// backpressure: Retry-After can be weeks out and no retry inside
			// this call can ever succeed. Fail fast instead of parking the
			// goroutine for maxRetryAfter on every remaining attempt. The
			// backend answered, so this is breakerReachable, not a fault:
			// same classification as the 4xx branch below.
			// answer_wait.limit_exceeded fails fast too: the server is out of
			// long-poll slots, and a retry would re-send the same wait and
			// queue for the same slots. The caller can read at once without a
			// wait instead.
			if problem.Code == ErrCodeQuotaExceeded || problem.Code == ErrCodeAnswerWaitLimit {
				lastErr = newHTTPError(http.StatusTooManyRequests, problem)
				c.recordResult(ctx, operation, attempts, start, lastErr, breakerReachable)
				return lastErr
			}

			retryAfterOverride = throttleDelay(resp.Header.Get("Retry-After"), problem.RetryAfterMs)
			// Warn, not Debug: being throttled is an operational condition the
			// caller cannot see per attempt. Contrast the errors below, which
			// are returned and so must not also be logged here.
			slog.Warn("rate limited by PushWard", "url", url, "retry_after", retryAfterOverride, "code", problem.Code)
			// Typed error so callers can errors.As the 429 (status + Retry-After).
			lastErr = newHTTPError(http.StatusTooManyRequests, problem)
			lastThrottled = true
			continue
		}
		lastErr = newHTTPError(resp.StatusCode, problem)
		lastThrottled = false
		if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			// 4xx client errors are not retryable, and the backend is clearly
			// reachable, so this must not trip the breaker - but it is not a
			// success either, so it must not zero the closed-state streak.
			c.recordResult(ctx, operation, attempts, start, lastErr, breakerReachable)
			return lastErr
		}
	}
	err := fmt.Errorf("max retries exceeded: %w", lastErr)
	if budgetExhausted {
		err = fmt.Errorf("retry budget %s exhausted after %d attempts: %w", c.retryBudget, attempts, lastErr)
	}
	// Sustained 429 throttling is backpressure from a reachable backend, not a
	// health fault - it must not open the (relay-wide shared) breaker. Only
	// 5xx/network exhaustion counts as a fault. 429 is reachable-not-success, so
	// it un-wedges a half-open probe without zeroing the closed-state streak.
	signal := breakerFault
	if lastThrottled {
		signal = breakerReachable
	}
	c.recordResult(ctx, operation, attempts, start, err, signal)
	return err
}

// Stable programmatic error codes emitted by pushward-server on the Problem
// body. Callers branch on HTTPError.Code instead of the human-readable Detail.
//
// The 429 codes mean very different things. ErrCodeRateLimitExceeded is
// transient IP backpressure and is retried automatically. ErrCodeQuotaExceeded
// is the free-tier monthly cap: it stays exhausted until the reset date on the
// returned *QuotaExceededError, or until the user upgrades, so the client fails
// fast rather than retrying. ErrCodeAnswerWaitLimit (too many concurrent
// GetNotificationAnswer or GetNotificationReceipt long-polls) also fails
// fast, as a plain *HTTPError.
const (
	ErrCodeActivityLimitExceeded        = "activity.limit_exceeded"
	ErrCodeWidgetLimitExceeded          = "widget.limit_exceeded"
	ErrCodeQuotaExceeded                = "quota.exceeded"
	ErrCodeRateLimitExceeded            = "rate_limit.exceeded"
	ErrCodeActivityNotFound             = "activity.not_found"
	ErrCodeActivityContentInvalid       = "activity.content_invalid"
	ErrCodeActivityUpsertForbidden      = "activity.upsert_forbidden"
	ErrCodeNotificationActivityNotFound = "notification.activity_not_found"
	ErrCodeSubscriptionRequired         = "subscription.required"
	ErrCodeSubscriptionOwnerInactive    = "subscription.owner_inactive"
	ErrCodeWidgetTokenNotPermitted      = "widget.token_not_permitted"

	ErrCodeScheduledNotificationInvalid  = "scheduled_notification.invalid"
	ErrCodeScheduledNotificationNotFound = "scheduled_notification.not_found"
	ErrCodeScheduledNotificationLimit    = "scheduled_notification.limit_exceeded"
	// ErrCodeScheduledNotificationInFlight comes only from servers before
	// v1.21.0, as a 409 on canceling a one-shot while it was being sent.
	// Treat it as "retry shortly": the send finishes within seconds.
	ErrCodeScheduledNotificationInFlight = "scheduled_notification.in_flight"

	// ErrCodeNotificationInvalid is the 400 for a send the handler refuses:
	// a bad url, media, action or metadata, a malformed envelope or text sent
	// next to one, and the acknowledge rules (push false, level passive, the
	// reserved pw_ack id, no room for its button, a tag off the pattern,
	// tags or callback_url without acknowledge, a callback_url it will not
	// call). What the schema bounds
	// (repeat_seconds, expire_seconds, action_title, more than 10 tags or
	// actions) is a 422 with no code.
	ErrCodeNotificationInvalid = "notification.invalid"

	// ErrCodeNotificationOpenURLOnTapRequiresURL is the 422 for
	// SendNotificationRequest.OpenURLOnTap without URL or Encrypted.
	ErrCodeNotificationOpenURLOnTapRequiresURL = "notification.open_url_on_tap_requires_url"

	ErrCodeNotificationAnswerURLUnavailable = "notification.answer_url_unavailable"
	ErrCodeNotificationAnswerNotFound       = "notification_answer.not_found"
	ErrCodeAnswerWaitLimit                  = "answer_wait.limit_exceeded"

	// End-to-end encryption (SendNotificationRequest.Encrypted).
	// encryption_unavailable is the 422 an organization key gets only while
	// PushWard has not enabled encryption for organizations; an encrypted
	// push whose payload, with actions and media, would pass 4 KB is refused
	// as too large (send it with Push false, or shorten it).
	ErrCodeNotificationEncryptionUnavailable = "notification.encryption_unavailable"
	ErrCodeNotificationEncryptedTooLarge     = "notification.encrypted_too_large"

	// Acknowledged notifications (SendNotificationRequest.Acknowledge).
	// limit_exceeded is a 409 past 25 active receipts per account, an
	// organization's sends counting against the organization.
	ErrCodeNotificationReceiptNotFound = "notification_receipt.not_found"
	ErrCodeNotificationReceiptLimit    = "notification_receipt.limit_exceeded"
	ErrCodeNotificationReceiptDisabled = "notification_receipt.disabled"

	// Organization targets (OrgTargetRequest). target_unknown is the one a
	// configured bridge sees after a group or tag was renamed or deleted, or
	// a targeted member left the organization.
	ErrCodeOrgTargetUnavailable       = "org.target_unavailable"
	ErrCodeOrgTargetInvalid           = "org.target_invalid"
	ErrCodeOrgTargetUnknown           = "org.target_unknown"
	ErrCodeIntegrationKeyTargetDenied = "integration_key.target_denied"
)

// problem is the parsed RFC 9457 error body. It is an internal parsing
// helper; callers inspect errors via *HTTPError, which carries the same
// fields.
type problem struct {
	Type         string `json:"type,omitempty"`
	Title        string `json:"title,omitempty"`
	Status       int    `json:"status,omitempty"`
	Detail       string `json:"detail,omitempty"`
	Code         string `json:"code,omitempty"`
	RetryAfterMs int64  `json:"retry_after_ms,omitempty"`

	// Quota extension members, present only on a quota.exceeded 429.
	Kind    string `json:"kind,omitempty"`
	Used    int    `json:"used,omitempty"`
	Limit   int    `json:"limit,omitempty"`
	ResetAt string `json:"reset_at,omitempty"`
}

// parseProblem decodes an RFC 9457 Problem Details body, tolerating legacy
// {"error":"..."} shapes by promoting `error` into Detail. Returns a zero
// problem if the body is empty or not JSON. The legacy fallback is a
// rollout-safety net; remove it once all deployed servers emit Problem
// bodies.
func parseProblem(body []byte) problem {
	var p problem
	if len(body) == 0 {
		return p
	}
	_ = json.Unmarshal(body, &p)
	if p.Detail == "" && p.Title == "" && p.Code == "" {
		var legacy struct {
			Error        string `json:"error"`
			RetryAfterMs int64  `json:"retry_after_ms"`
		}
		if err := json.Unmarshal(body, &legacy); err == nil && legacy.Error != "" {
			p.Detail = legacy.Error
			if p.RetryAfterMs == 0 {
				p.RetryAfterMs = legacy.RetryAfterMs
			}
		}
	}
	return p
}

// HTTPError is returned when PushWard responds with a non-2xx, non-retryable
// status that is not handled by handleConflict. Callers can use errors.As to
// inspect the status code and Problem Details fields (e.g. to surface 401/403
// upstream instead of masking as a 502, or to branch on the stable `Code`
// identifier).
type HTTPError struct {
	StatusCode   int
	Type         string // Problem.type (typically "about:blank")
	Title        string // Problem.title
	Detail       string // Problem.detail
	Code         string // Problem.code - stable programmatic identifier
	RetryAfterMs int64  // Problem.retry_after_ms (populated on 409/429)
}

// QuotaExceededError is returned when the server reports Code
// ErrCodeQuotaExceeded, whatever the status. It wraps the *HTTPError, so a
// caller that only cares about the status or the code keeps using
// errors.As(err, &httpErr); one that wants the quota detail reaches for
// errors.As(err, &quotaErr) instead of zero-checking fields that are
// meaningless on every other error.
//
// A quota is a monthly cap. It stays exhausted until ResetAt or until the user
// upgrades, so retrying before then cannot succeed: surface an upgrade prompt
// rather than a retry loop.
type QuotaExceededError struct {
	*HTTPError

	// Kind names the exhausted counter: "notifications",
	// "live_activity_updates", "widget_updates", or "emails".
	Kind    string
	Used    int
	Limit   int
	ResetAt string // RFC 3339 UTC, the start of next calendar month
}

func (e *QuotaExceededError) Error() string {
	return fmt.Sprintf("%s (%s quota %d/%d, resets %s)", e.HTTPError.Error(), e.Kind, e.Used, e.Limit, e.ResetAt)
}

// Unwrap lets errors.As reach the embedded *HTTPError. Embedding alone would
// not: a *QuotaExceededError is not assignable to a *HTTPError target.
func (e *QuotaExceededError) Unwrap() error { return e.HTTPError }

// ActivityLimitError is the 409 activity.limit_exceeded: the account already
// has as many activities as its plan allows, from CreateActivity or a
// PatchActivity WithUpsert that would create one. It clears only when one of
// them ends, so a retry of the same call fails the same way. It wraps the
// *HTTPError, so errors.As(err, &httpErr) still sees the 409 and its code.
type ActivityLimitError struct {
	*HTTPError
}

// Error keeps the text CreateActivity has always returned for the limit.
func (e *ActivityLimitError) Error() string { return "activity limit reached" }

// Unwrap lets errors.As reach the embedded *HTTPError.
func (e *ActivityLimitError) Unwrap() error { return e.HTTPError }

func (p problem) httpError(status int) *HTTPError {
	return &HTTPError{
		StatusCode:   status,
		Type:         p.Type,
		Title:        p.Title,
		Detail:       p.Detail,
		Code:         p.Code,
		RetryAfterMs: p.RetryAfterMs,
	}
}

// newHTTPError builds the typed error for a Problem body, upgrading it to a
// *QuotaExceededError or *ActivityLimitError when the code says so.
func newHTTPError(status int, p problem) error {
	he := p.httpError(status)
	switch p.Code {
	case ErrCodeQuotaExceeded:
		return &QuotaExceededError{HTTPError: he, Kind: p.Kind, Used: p.Used, Limit: p.Limit, ResetAt: p.ResetAt}
	case ErrCodeActivityLimitExceeded:
		return &ActivityLimitError{HTTPError: he}
	}
	return he
}

func (e *HTTPError) Error() string {
	switch {
	case e.Detail != "":
		return fmt.Sprintf("status %d: %s", e.StatusCode, e.Detail)
	case e.Title != "":
		return fmt.Sprintf("status %d: %s", e.StatusCode, e.Title)
	default:
		return fmt.Sprintf("unexpected status %d", e.StatusCode)
	}
}

var (
	_ error = (*HTTPError)(nil)
	_ error = (*QuotaExceededError)(nil)
	_ error = (*ActivityLimitError)(nil)
)

// breakerSignal classifies a request outcome for the circuit breaker. The
// breaker tracks backend *health*, which is distinct from request success: a
// 4xx/409/429 proves the backend is reachable and serving (healthy), even
// though the request itself failed.
type breakerSignal int

const (
	// breakerHealthy: a genuine 2xx. Resets the failure count and closes a
	// half-open probe.
	breakerHealthy breakerSignal = iota
	// breakerReachable: a response came back proving the backend is up but the
	// request itself failed - a non-retryable 4xx, a resolved 409 conflict, or
	// sustained 429 throttling. Closes a half-open probe (the backend recovered)
	// but leaves the closed-state failure streak intact, so it neither counts as
	// a fault nor zeroes a climbing streak of real 5xx/network faults.
	breakerReachable
	// breakerFault: the backend is unreachable or unhealthy - 5xx or network
	// errors that survived all retries. Counts toward the open threshold and
	// re-opens a half-open probe.
	breakerFault
)

// recordResult records the breaker outcome and fires the onResult callback.
// Only genuine backend faults (5xx/network exhaustion) trip the breaker; a 2xx
// is breakerHealthy, while 4xx client errors, 429 throttling, and conflict
// resolutions are breakerReachable (un-wedge a half-open probe without zeroing
// the closed-state streak). The circuit-open short-circuit returns before
// reaching recordResult (it calls c.onResult directly at the Allow() guard), and
// a probe admitted by Allow() that never reaches the backend must call
// breaker.Abort() directly, not recordResult, so it does not register a fake
// success - see the early-return paths in doWithRetry.
func (c *Client) recordResult(ctx context.Context, operation string, attempts int, start time.Time, err error, signal breakerSignal) {
	if c.breaker != nil {
		switch signal {
		case breakerHealthy:
			c.breaker.RecordSuccess()
		case breakerReachable:
			c.breaker.RecordReachable()
		case breakerFault:
			c.breaker.RecordFailure()
		}
	}
	if c.onResult != nil {
		c.onResult(ctx, ResultInfo{
			Operation: operation,
			Attempts:  attempts,
			Err:       err,
			Duration:  time.Since(start),
		})
	}
}

// CreateOption tunes a single CreateActivity call. It is the growth path for
// POST /activities body fields; the positional parameters are frozen.
type CreateOption func(*CreateActivityRequest)

// WithDismissalTTL sets dismissal_ttl: seconds after ENDED before the Live
// Activity leaves the Lock Screen, with 0 removing it immediately. Values are
// clamped to 0..DismissalTTLMax rather than rejected, because an option func
// cannot return an error and a clamped window beats a 422 that loses the whole
// create - the same trade ClampStepShape makes.
//
// Set this at create, not only on the end frame: the server applies
// dismissal_ttl to auto-ends too (stale_ttl expiry, countdown expiry), and
// those never receive a PATCH from a bridge.
func WithDismissalTTL(seconds int) CreateOption {
	v := min(max(seconds, 0), DismissalTTLMax)
	// A fresh pointer per application: one option value is applied to every
	// request a long-lived caller sends, and a shared address would let any
	// later mutation reach back into requests already built.
	return func(r *CreateActivityRequest) { r.DismissalTTL = IntPtr(v) }
}

// WithTarget sets target: who an organization's activity reaches (see
// OrgTargetRequest). The lists are copied when the option is made, so later
// changes to the caller's slices do not reach it, and again per request, so
// one request's target cannot reach into another's.
func WithTarget(t OrgTargetRequest) CreateOption {
	t = t.clone()
	return func(r *CreateActivityRequest) {
		c := t.clone()
		r.Target = &c
	}
}

func (t OrgTargetRequest) clone() OrgTargetRequest {
	return OrgTargetRequest{
		Groups:  slices.Clone(t.Groups),
		Tags:    slices.Clone(t.Tags),
		Members: slices.Clone(t.Members),
	}
}

// DismissalTTLOptions adapts an optional configured duration to the option
// slice, so a call site can splat it unconditionally:
//
//	pw.CreateActivity(ctx, slug, name, prio, endedTTL, staleTTL,
//	    pushward.DismissalTTLOptions(cfg.DismissalDelay)...)
//
// A nil duration yields no options, leaving the server default in force.
func DismissalTTLOptions(d *time.Duration) []CreateOption {
	if d == nil {
		return nil
	}
	return []CreateOption{WithDismissalTTL(int(d.Seconds()))}
}

// CreateActivity creates (or refreshes) an activity via POST /activities.
// The server upserts and always returns 201 with an X-Resource-Action header
// distinguishing created vs. updated, so duplicate slugs are no longer a 409.
// A 409 now signals only activity.limit_exceeded, returned as *ActivityLimitError.
// Optional body fields ride in as CreateOption rather than more positional
// parameters: the signature is frozen by pushward-grafana-plugin, which pins
// this module and calls CreateActivity from two places, so widening it is a
// cross-repo compile break on a v0 module with no major-version escape hatch.
func (c *Client) CreateActivity(ctx context.Context, slug, name string, priority, endedTTL, staleTTL int, opts ...CreateOption) error {
	req := CreateActivityRequest{
		Slug:     slug,
		Name:     name,
		Priority: priority,
		EndedTTL: endedTTL,
		StaleTTL: staleTTL,
	}
	for _, opt := range opts {
		opt(&req)
	}
	return c.doWithRetry(ctx, "create", http.MethodPost, fmt.Sprintf("%s/activities", c.baseURL), "",
		req,
		func(body []byte) (bool, error) {
			p := parseProblem(body)
			// bytes.Contains is a rollout-safety net for servers that have
			// not yet migrated to RFC 9457 Problem bodies; remove once the
			// Code path is universally available.
			if p.Code == ErrCodeActivityLimitExceeded || bytes.Contains(body, []byte("limit")) {
				return true, &ActivityLimitError{HTTPError: p.httpError(http.StatusConflict)}
			}
			return true, newHTTPError(http.StatusConflict, p)
		},
	)
}

// UpdateActivity sends a typed UpdateRequest via PATCH /activities/{slug}. Use
// it for the seed (establishes template/icon/accent) and the final ENDED
// frame; use PatchActivity for mid-sequence ticks.
func (c *Client) UpdateActivity(ctx context.Context, slug string, req UpdateRequest) error {
	return c.doWithRetry(ctx, "update", http.MethodPatch, c.activityURL(slug), "", req, nil)
}

// activityURL escapes the slug into the path. net/http sends the request path
// close to verbatim, so an unescaped slug carrying "?" or "/" would let a
// caller graft a query parameter (e.g. upsert=true) or a path segment onto the
// request. Every slug in this repo is already restricted to [a-zA-Z0-9_-], so
// this is a no-op today and a guard against a future caller that is not.
func (c *Client) activityURL(slug string) string {
	return fmt.Sprintf("%s/activities/%s", c.baseURL, url.PathEscape(slug))
}

func (c *Client) widgetURL(slug string) string {
	return fmt.Sprintf("%s/widgets/%s", c.baseURL, url.PathEscape(slug))
}

// PatchOption tunes a single PatchActivity call.
type PatchOption func(*patchOptions)

type patchOptions struct {
	upsert bool
}

// WithUpsert makes PatchActivity create the activity when the slug does not
// exist, instead of failing with 404. The server names the new activity after
// the slug and gives it no TTLs, so prefer CreateActivity whenever a
// human-readable name, ended_ttl or stale_ttl matters, which is every bridge
// in this repo today. Requires an activity:manage or full-access key;
// activity:update keys get 403 activity.upsert_forbidden.
func WithUpsert() PatchOption {
	return func(o *patchOptions) { o.upsert = true }
}

// PatchActivity sends a typed RFC 7396 merge-patch body to
// PATCH /activities/{slug}. Unset ContentPatch pointer fields are omitted and
// preserved server-side; present fields overwrite. To arm the AlarmKit alarm,
// set ContentPatch.Alarm to BoolPtr(true); the server clears alarm on any
// transition to ENDED.
func (c *Client) PatchActivity(ctx context.Context, slug string, req PatchRequest, opts ...PatchOption) error {
	var o patchOptions
	for _, opt := range opts {
		opt(&o)
	}
	endpoint := c.activityURL(slug)
	if o.upsert {
		endpoint += "?upsert=true"
	}
	return c.doWithRetry(ctx, "update", http.MethodPatch, endpoint, "", req, nil)
}

// SendNotification creates a notification record and optionally pushes an APNs alert.
func (c *Client) SendNotification(ctx context.Context, req SendNotificationRequest) error {
	return c.sendNotification(ctx, req, nil)
}

// SendNotificationResult is SendNotification that also returns the created
// notification's id and whether its answer is recorded (see
// NotificationAction). A decode error here comes after a 2xx: the
// notification was sent, so do not send it again.
func (c *Client) SendNotificationResult(ctx context.Context, req SendNotificationRequest) (*SentNotification, error) {
	var sn SentNotification
	if err := c.sendNotification(ctx, req, &sn); err != nil {
		return nil, err
	}
	return &sn, nil
}

// sendNotification backs both send calls. SendNotification passes a nil out,
// so its response body is still drained unread and a body it never looked at
// cannot turn a delivered notification into an error.
func (c *Client) sendNotification(ctx context.Context, req SendNotificationRequest, out any) error {
	req.FillSourceDisplayName()
	return c.doWithRetryInto(withIdempotencyKey(ctx), "notify", http.MethodPost,
		fmt.Sprintf("%s/notifications", c.baseURL), "", req, nil, out)
}

// NotificationAnswerWaitMax is the longest GetNotificationAnswer wait the
// server honors.
const NotificationAnswerWaitMax = 25 * time.Second

// GetNotificationAnswer reads the recorded answer to a notification via
// GET /notifications/answers/{id}. notificationID is SentNotification.ID, or
// ScheduledNotification.NotificationID for a scheduled send.
//
// A positive wait long-polls: the server holds the request until the answer
// lands or the wait runs out, then returns Status AnswerStatusPending. It is
// sent in whole seconds (the fraction is dropped) and capped at
// NotificationAnswerWaitMax. Each attempt of a waiting call may take the
// HTTP client's timeout plus the wait, so the default 10s timeout does not cut
// a 25s poll short; a custom client with no timeout is left as it is.
//
// A notification with no url-less action has no answer and returns a
// *HTTPError with Code ErrCodeNotificationAnswerNotFound. When the server is
// out of long-poll slots it answers 429 ErrCodeAnswerWaitLimit, which is
// returned at once as a *HTTPError rather than retried; call again with a zero
// wait for a plain read.
func (c *Client) GetNotificationAnswer(ctx context.Context, notificationID int64, wait time.Duration) (*NotificationAnswer, error) {
	secs := int(min(max(wait, 0), NotificationAnswerWaitMax) / time.Second)
	endpoint := fmt.Sprintf("%s/notifications/answers/%d", c.baseURL, notificationID)
	cl := c
	if secs > 0 {
		endpoint += "?wait=" + strconv.Itoa(secs)
		cl = c.withLongerTimeout(time.Duration(secs) * time.Second)
	}
	var a NotificationAnswer
	if err := cl.doWithRetryInto(ctx, "notify.answer.get", http.MethodGet, endpoint, "", nil, nil, &a); err != nil {
		return nil, err
	}
	return &a, nil
}

// GetNotificationReceipt reads the receipt of a notification sent with
// Acknowledge via GET /notifications/receipts/{id}. notificationID is
// SentNotification.ID, or ScheduledNotification.NotificationID for a
// scheduled send.
//
// A positive wait long-polls while the receipt is ReceiptStatusActive: the
// server answers as soon as it is acknowledged, expires or is canceled, or
// with it still active when the wait runs out. The wait is handled as in
// GetNotificationAnswer (whole seconds, capped at NotificationAnswerWaitMax,
// a 429 ErrCodeAnswerWaitLimit returned at once).
//
// An integration key reads only receipts of notifications it sent; any other
// id, or one sent without Acknowledge, returns a *HTTPError with Code
// ErrCodeNotificationReceiptNotFound.
func (c *Client) GetNotificationReceipt(ctx context.Context, notificationID int64, wait time.Duration) (*NotificationReceipt, error) {
	secs := int(min(max(wait, 0), NotificationAnswerWaitMax) / time.Second)
	endpoint := c.notificationReceiptURL(notificationID)
	cl := c
	if secs > 0 {
		endpoint += "?wait=" + strconv.Itoa(secs)
		cl = c.withLongerTimeout(time.Duration(secs) * time.Second)
	}
	var r NotificationReceipt
	if err := cl.doWithRetryInto(ctx, "notify.receipt.get", http.MethodGet, endpoint, "", nil, nil, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// CancelNotificationReceipt stops an acknowledged notification from
// repeating via POST /notifications/receipts/{id}/cancel and returns the
// receipt, ReceiptStatusCanceled with ReceiptCancelAPI. Its callback is not
// sent. A receipt that already finished comes back unchanged, so a retry is
// harmless. Same scope as GetNotificationReceipt.
func (c *Client) CancelNotificationReceipt(ctx context.Context, notificationID int64) (*NotificationReceipt, error) {
	var r NotificationReceipt
	if err := c.doWithRetryInto(ctx, "notify.receipt.cancel", http.MethodPost, c.notificationReceiptURL(notificationID)+"/cancel", "", nil, nil, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// CancelNotificationReceiptsByTag stops every active acknowledged
// notification sent with tag via POST /notifications/receipts/cancel and
// returns how many it stopped. An integration key reaches only what it sent
// itself. Their callbacks are not sent. The call is retried like any other,
// so when the first attempt canceled them but its response was lost, the
// retry reports 0: the count is not proof that nothing was repeating.
func (c *Client) CancelNotificationReceiptsByTag(ctx context.Context, tag string) (int, error) {
	var out struct {
		Canceled int `json:"canceled"`
	}
	if err := c.doWithRetryInto(ctx, "notify.receipt.cancel_tag", http.MethodPost,
		fmt.Sprintf("%s/notifications/receipts/cancel", c.baseURL), "", map[string]string{"tag": tag}, nil, &out); err != nil {
		return 0, err
	}
	return out.Canceled, nil
}

// RetractNotifications takes back every notification shown under
// collapseID via POST /notifications/retract and returns how many devices
// the silent retract push went to. A person's key, or an organization key
// not scoped by groups or tags, reaches every device of the account: what
// any key sent under that id is removed, and every active acknowledged
// receipt under it ends canceled with ReceiptCancelRetracted. An
// organization key scoped by groups or tags reaches only its audience's
// devices and cancels only the receipts it sent. It is best effort (no
// Apple Watch, iOS and macOS apps from 1.20 only), so devices > 0 does not
// prove removal and 0 means nothing could be reached.
// The server allows 10 retracts a minute per key and per account. Never
// send under the same id right after a retract: the delayed silent push can
// remove the new notification too.
func (c *Client) RetractNotifications(ctx context.Context, collapseID string) (int, error) {
	var out struct {
		Devices int `json:"devices"`
	}
	if err := c.doWithRetryInto(ctx, "notify.retract", http.MethodPost,
		fmt.Sprintf("%s/notifications/retract", c.baseURL), "", map[string]string{"collapse_id": collapseID}, nil, &out); err != nil {
		return 0, err
	}
	return out.Devices, nil
}

func (c *Client) notificationReceiptURL(id int64) string {
	return fmt.Sprintf("%s/notifications/receipts/%d", c.baseURL, id)
}

// withLongerTimeout returns a shallow copy of c whose HTTP client timeout is
// extended by d, for a request the server is asked to hold open. Only the
// http.Client value is copied: the transport (connection pool), breaker and
// callbacks stay shared, and the caller's client is never mutated. A client
// with no timeout already allows any wait and is returned unchanged.
func (c *Client) withLongerTimeout(d time.Duration) *Client {
	if c.httpClient.Timeout <= 0 {
		return c
	}
	hc := *c.httpClient
	hc.Timeout += d
	cc := *c
	cc.httpClient = &hc
	return &cc
}

// ScheduleNotification queues a notification via POST /notifications/scheduled
// and returns the schedule: once at req.SendAt, or repeatedly when
// req.Recurrence is set. At most 25 can be pending per account, and a
// repeating series holds one slot; one more fails with a *HTTPError whose
// Code is ErrCodeScheduledNotificationLimit. An account already out of
// notification quota gets the same quota.exceeded error as SendNotification.
// The list, get and cancel calls below only see schedules this client's key
// created.
func (c *Client) ScheduleNotification(ctx context.Context, req ScheduleNotificationRequest) (*ScheduledNotification, error) {
	req.FillSourceDisplayName()
	var sn ScheduledNotification
	if err := c.doWithRetryInto(withIdempotencyKey(ctx), "notify.schedule", http.MethodPost,
		fmt.Sprintf("%s/notifications/scheduled", c.baseURL), "", req, nil, &sn); err != nil {
		return nil, err
	}
	return &sn, nil
}

// ListScheduledNotifications pages in 25s, the pending cap, so the default
// "scheduled" list is one request. A schedule can carry a 4096-rune body, 8 KB
// of metadata and ten action webhooks, and a page of 100 large ones can
// overrun the 1 MiB success-body read in doWithRetryInto; 25 leaves four
// times the room. 40 pages is 1000 schedules; only a long history (sent and
// failed rows are kept 7 days) gets near it.
const (
	scheduledListPageSize = 25
	maxScheduledListPages = 40
)

// ListScheduledNotifications lists schedules via GET /notifications/scheduled,
// following next_cursor for up to 1000 of them. status is "scheduled"
// (pending, including ones being sent, soonest first), "sent", "failed",
// "canceled" or "all" (latest first); empty means the server default,
// "scheduled". The server keeps canceled rows for 24 hours and sent or failed
// ones for 7 days. Past the bound the rest is silently left out.
func (c *Client) ListScheduledNotifications(ctx context.Context, status string) ([]ScheduledNotification, error) {
	base := fmt.Sprintf("%s/notifications/scheduled?limit=%d", c.baseURL, scheduledListPageSize)
	if status != "" {
		base += "&status=" + url.QueryEscape(status)
	}
	var items []ScheduledNotification
	cursor := ""
	for range maxScheduledListPages {
		endpoint := base
		if cursor != "" {
			endpoint += "&cursor=" + url.QueryEscape(cursor)
		}
		var page struct {
			Items      []ScheduledNotification `json:"items"`
			NextCursor string                  `json:"next_cursor"`
		}
		if err := c.doWithRetryInto(ctx, "notify.schedule.list", http.MethodGet, endpoint, "", nil, nil, &page); err != nil {
			return nil, err
		}
		items = append(items, page.Items...)
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	return items, nil
}

// GetScheduledNotification reads one schedule. A missing id returns a
// *HTTPError with Code ErrCodeScheduledNotificationNotFound.
func (c *Client) GetScheduledNotification(ctx context.Context, id int64) (*ScheduledNotification, error) {
	var sn ScheduledNotification
	if err := c.doWithRetryInto(ctx, "notify.schedule.get", http.MethodGet, c.scheduledNotificationURL(id), "", nil, nil, &sn); err != nil {
		return nil, err
	}
	return &sn, nil
}

// CancelOption tunes a single CancelScheduledNotification call.
type CancelOption func(*cancelOptions)

type cancelOptions struct {
	purge bool
}

// WithPurge deletes the schedule outright instead of leaving a canceled
// record, for a caller that is about to re-create it and does not want the
// old one listed as canceled for a day.
func WithPurge() CancelOption {
	return func(o *cancelOptions) { o.purge = true }
}

// CancelScheduledNotification cancels a schedule via
// DELETE /notifications/scheduled/{id}. A scheduled one, or one being sent
// right now, becomes ScheduledStatusCanceled and nothing more is sent; for a
// repeating one that stops the whole series. The canceled record stays
// readable for 24 hours, then GET returns 404. Canceling a canceled schedule
// is a no-op, and a sent or failed one is simply deleted. All of these return
// nil; an unknown id returns a *HTTPError with Code
// ErrCodeScheduledNotificationNotFound. WithPurge deletes the schedule in any
// status, leaving no canceled record.
//
// The row lock waits for a send already committing, so a one-shot that got
// out first counts as sent (deleted) and a series is canceled after that send.
// A server before v1.21.0 deletes on every cancel, so WithPurge changes
// nothing there, and it refuses a one-shot being sent with
// ErrCodeScheduledNotificationInFlight.
func (c *Client) CancelScheduledNotification(ctx context.Context, id int64, opts ...CancelOption) error {
	var o cancelOptions
	for _, opt := range opts {
		opt(&o)
	}
	endpoint := c.scheduledNotificationURL(id)
	if o.purge {
		endpoint += "?purge=true"
	}
	return c.doWithRetry(ctx, "notify.schedule.cancel", http.MethodDelete, endpoint, "", nil, nil)
}

func (c *Client) scheduledNotificationURL(id int64) string {
	return fmt.Sprintf("%s/notifications/scheduled/%d", c.baseURL, id)
}

// CreateWidget creates (or upserts) a widget via POST /widgets. The server
// upserts on (user, slug) so idempotent calls at startup are safe. A 409
// signals widget.limit_exceeded - surfaced as a typed *HTTPError with that
// stable Code.
func (c *Client) CreateWidget(ctx context.Context, req CreateWidgetRequest) error {
	return c.doWithRetry(ctx, "widget.create", http.MethodPost,
		fmt.Sprintf("%s/widgets", c.baseURL), "", req,
		func(body []byte) (bool, error) {
			return true, newHTTPError(http.StatusConflict, parseProblem(body))
		},
	)
}

// UpdateWidget sends a merge-patch body to PATCH /widgets/{slug}. The widget
// API requires Content-Type "application/merge-patch+json" (RFC 7396); absent
// fields are preserved, present fields overwrite, null clears.
func (c *Client) UpdateWidget(ctx context.Context, slug string, req UpdateWidgetRequest) error {
	return c.doWithRetry(ctx, "widget.update", http.MethodPatch,
		c.widgetURL(slug),
		"application/merge-patch+json", req, nil)
}

// MarshalJSON writes the request with each ClearContent key as a null in the
// content object; without ClearContent it is the plain struct encoding.
func (r UpdateWidgetRequest) MarshalJSON() ([]byte, error) {
	type plain UpdateWidgetRequest
	if len(r.ClearContent) == 0 {
		return json.Marshal(plain(r))
	}
	content := map[string]json.RawMessage{}
	if r.Content != nil {
		b, err := json.Marshal(r.Content)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(b, &content); err != nil {
			return nil, err
		}
	}
	for _, k := range r.ClearContent {
		if _, set := content[k]; !set {
			content[k] = json.RawMessage("null")
		}
	}
	return json.Marshal(struct {
		plain
		Content map[string]json.RawMessage `json:"content"`
	}{plain(r), content})
}

// DeleteWidget removes a widget via DELETE /widgets/{slug}.
func (c *Client) DeleteWidget(ctx context.Context, slug string) error {
	return c.doWithRetry(ctx, "widget.delete", http.MethodDelete,
		c.widgetURL(slug), "", nil, nil)
}

// GetActivity reads a single activity via GET /activities/{slug}.
//
// It exists for the approval template: an option posted without a URL of its
// own gets a server-minted answer URL, and the tap is recorded on
// Content.Answer rather than delivered to the producer. Polling this call
// until Answer is non-nil is how a bridge with no inbound endpoint learns the
// outcome. It is also how a producer reads a checklist's ticks: each item's
// Checked in Content.Items is what the server recorded. A missing slug returns a typed *HTTPError with Code
// ErrCodeActivityNotFound, so a caller can tell "no such round" from "round
// still open" without string matching.
func (c *Client) GetActivity(ctx context.Context, slug string) (*Activity, error) {
	var a Activity
	if err := c.doWithRetryInto(ctx, "get", http.MethodGet, c.activityURL(slug), "", nil, nil, &a); err != nil {
		return nil, err
	}
	return &a, nil
}

// GetWidget reads a single widget via GET /widgets/{slug}. Useful as a
// producer's own state store: a bridge that must survive a restart can write
// what it knows into a widget and rehydrate from it on boot, which also puts
// that state on the user's Home Screen instead of hiding it in a volume.
func (c *Client) GetWidget(ctx context.Context, slug string) (*Widget, error) {
	var w Widget
	if err := c.doWithRetryInto(ctx, "widget.get", http.MethodGet, c.widgetURL(slug), "", nil, nil, &w); err != nil {
		return nil, err
	}
	return &w, nil
}
