[![Website](https://img.shields.io/badge/pushward.app-5B4FE5?style=for-the-badge&logo=safari&logoColor=white)](https://pushward.app)
[![App Store](https://img.shields.io/badge/App_Store-Download-0D96F6?style=for-the-badge&logo=apple&logoColor=white)](https://apps.apple.com/app/id6759689999)
[![CI](https://github.com/mac-lucky/pushward-integrations/actions/workflows/ci.yml/badge.svg)](https://github.com/mac-lucky/pushward-integrations/actions/workflows/ci.yml)

# PushWard Integrations - Shared Library

Common Go building blocks every PushWard integration bridge reuses so each bridge only writes its provider-specific webhook/poll logic. It ships a hand-written [pushward-server](https://pushward.app) REST client (activities, notifications, widgets) with retry + circuit breaker, YAML+env config loading, health/ready HTTP scaffolding, a generic widget poller, fail-closed header auth, small concurrency primitives, string/slug/byte helpers, end-to-end encryption of notification text, and a contract-validating mock server for tests.

This is a **library only** - no `main` package, no Dockerfile, no runnable binary. The bridges that import it (`github`, `sabnzbd`, `bambulab`, `grafana`, `relay`) are the things you build and run; see the [root README](../README.md) for those.

> **New to PushWard?** Learn what it is at **[pushward.app](https://pushward.app)** and download the app from the **[App Store](https://apps.apple.com/app/id6759689999)**.

## How it works

A bridge turns an external event into a PushWard API call; this library is the layer between the bridge and the server.

```
external event -> bridge handler -> shared/pushward.Client -> pushward-server (api.pushward.app) -> APNs -> iOS Live Activity / widget
                  (provider logic)   (retry - breaker - auth)        (REST)
```

The client speaks the public pushward-server REST surface (`/activities`, `/notifications`, `/widgets`) and surfaces RFC 9457 Problem details as typed errors. Everything else in the module is supporting infrastructure the bridges share.

## Packages

| Package | Import suffix | What it provides |
|---|---|---|
| `pushward` | `.../shared/pushward` | Hand-written pushward-server REST client (activities, notifications, widgets), retry, circuit breaker, content/widget models, template/level/severity/color constants, pointer helpers, typed `HTTPError` |
| `e2e` | `.../shared/e2e` | End-to-end encryption of notification text: `ParseKey`, `SealRequest` (and `Seal` / `SealFit` / `Fit` underneath) into the `pw1` envelope, `Open` for tests |
| `config` | `.../shared/config` | `LoadYAML` (tolerates a missing file), `PushWardConfig` (with `DefaultPushWardConfig` for the two-phase-end defaults) / `ServerConfig` / `RenderConfig` with `PUSHWARD_*` env overrides + `Validate`, `PollingConfig` (the two-tier poll cadence: `ApplyActiveDefault` derives the active tier from the idle one, `Validate` checks both), `TimelineConfig`, the `EnvBool` / `EnvDuration` / `EnvInt` / `EnvInt64` / `EnvFloat64` override helpers |
| `server` | `.../shared/server` | `NewMux` (`/health` + `/ready` with readiness checks) and `ListenAndServe` with graceful shutdown |
| `ci` | `.../shared/ci` | The CI steps ladder: job to step-group folding (matrix legs and reusable-workflow prefixes), step colors, prior-run duration weights, live-progress anchors; `QueueRows` maps the same jobs onto queue rows |
| `cipoll` | `.../shared/cipoll` | The whole poll-a-forge orchestration on top of `ci`: one activity per repo, the total-steps clamp, redundant-tick suppression, live-progress anchoring, the two-phase end. A forge plugs in through the `Forge` interface |
| `widgets` | `.../shared/widgets` | Generic background poller publishing numeric values to the widget API; `ValueSource` / `MultiValueSource` / `StatListSource` / `ChecksSource` |
| `poster` | `.../shared/poster` | Activity poster images: `ValidImageURL` for the `image_url` rules, a `Source` that resolves artwork to a ThumbHash (SSRF-guarded fetch, decode-size budget, LRU cache, inline-wait budget), and `Apply` / `ApplyFetchURL` to set the trio on a `Content` |
| `auth` | `.../shared/auth` | Constant-time, fail-closed header auth middleware + inline check |
| `syncx` | `.../shared/syncx` | Small concurrency primitives: `DropCounter`, `Periodic`, `TimerGroup` |
| `text` | `.../shared/text` | `FormatBytes`, `Truncate`/`TruncateHard`, `Slug`/`SlugHash`/`HashHex`, `SanitizeURL` |
| `testutil` | `.../shared/testutil` | Contract-validating mock pushward-server for bridge tests |

## Install / Import

The module path is `github.com/mac-lucky/pushward-integrations/shared` (Go 1.27.2). It is a member of the repo-root Go workspace (`go.work` declares `use ./shared`), so the bridges import it directly - **no `replace` directive needed**.

```go
import "github.com/mac-lucky/pushward-integrations/shared/pushward"
```

Its only direct dependency is `gopkg.in/yaml.v3`; everything else is the Go standard library.

## Configuration

Bridges carry `config.PushWardConfig` and `config.ServerConfig` as named fields of their own config struct, load YAML, then apply env overrides. **Environment variables override YAML**, and the standardized prefix is `PUSHWARD_*`. The two forge bridges take `config.RenderConfig` and `config.PollingConfig` the same way and hand them to `cipoll` whole; `PollingConfig` needs an `ApplyActiveDefault()` after the last override layer, because its active tier is derived from the idle one.

```yaml
pushward:
  url: https://api.pushward.app
  api_key: YOUR_API_KEY
  priority: 5
  cleanup_delay: 15m
  stale_timeout: 30m
  end_delay: 5s
  end_display_time: 10s

server:
  address: ":8080"
  metrics_address: ":9090"
```

### `PushWardConfig` (`yaml: pushward`)

| Env Variable | Config Key | Description | Required |
|---|---|---|---|
| `PUSHWARD_URL` | `pushward.url` | Base URL of the pushward-server REST API (e.g. `https://api.pushward.app`) | Yes |
| `PUSHWARD_API_KEY` | `pushward.api_key` | App API key sent as `Authorization: Bearer <key>`. Use `YOUR_API_KEY` in docs | Yes |
| `PUSHWARD_PRIORITY` | `pushward.priority` | Default activity priority, `0`-`10` (parsed strictly with `strconv.Atoi`) | No (default `0`) |
| `PUSHWARD_CLEANUP_DELAY` | `pushward.cleanup_delay` | Go duration (e.g. `15m`); consumed by bridges for activity cleanup timing | No (default `0`) |
| `PUSHWARD_STALE_TIMEOUT` | `pushward.stale_timeout` | Go duration before an activity is considered stale without updates | No (default `0`) |
| `PUSHWARD_END_DELAY` | `pushward.end_delay` | Go duration before an activity transitions to `ended` | No (default `0`) |
| `PUSHWARD_END_DISPLAY_TIME` | `pushward.end_display_time` | Go duration the final completion frame stays visible before `ended` (two-phase end) | No (default `0`) |

`PushWardConfig.Validate()` requires `url` and `api_key` and rejects a priority outside `0`-`10`.

### Logging (`NewLogger`, env only)

`NewLogger` builds the JSON `slog` handler every bridge installs as its default, at the level named by `PUSHWARD_LOG_LEVEL` (`debug`, `info`, `warn`/`warning`, `error`; case and surrounding whitespace are ignored). It has no config key on purpose: a bridge installs the logger before it loads config, so the level is available to report a config load that fails.

Unlike the `Env*` helpers, an unrecognised value does not abort startup. It warns through the logger it just built and stays at `info` - refusing to boot over a diagnostics knob fails hardest at the moment someone is reaching for it, and the warning is the first line in the log, so the fallback is not silent.

### `ServerConfig` (`yaml: server`)

| Env Variable | Config Key | Description | Required |
|---|---|---|---|
| `PUSHWARD_SERVER_ADDRESS` | `server.address` | Listen address for a bridge's webhook HTTP server (e.g. `:8080`) | No (bridge-defined) |
| `PUSHWARD_SERVER_METRICS_ADDRESS` | `server.metrics_address` | Listen address for the internal metrics server; the consuming bridge applies the `:9090` default | No |

### `TimelineConfig` (`yaml: timeline`)

Visual display settings for the `timeline` template, applied to a `pushward.Content` via `TimelineConfig.Apply`. No env overrides.

| Config Key | Type | Description | Default |
|---|---|---|---|
| `timeline.smoothing` | `*bool` | Smooth the timeline sparkline | unset |
| `timeline.scale` | `string` | Axis scale (`linear` / `logarithmic`) | `""` |
| `timeline.decimals` | `*int` | Value decimal places | unset |

## Usage

### Bootstrap pattern

```go
var cfg struct {
    PushWard config.PushWardConfig `yaml:"pushward"`
    Server   config.ServerConfig   `yaml:"server"`
}
if err := config.LoadYAML(configPath, &cfg); err != nil { // missing file is tolerated (ENOENT)
    log.Fatal(err)
}
if err := cfg.PushWard.ApplyEnvOverrides(); err != nil {
    log.Fatal(err)
}
cfg.Server.ApplyEnvOverrides()
if err := cfg.PushWard.Validate(); err != nil {
    log.Fatal(err)
}

client := pushward.NewClient(cfg.PushWard.URL, cfg.PushWard.APIKey)

// /health (liveness) + /ready (readiness checks), plus your webhook route.
// Pass any number of readiness checks; /ready returns 503 if any fails within 2s.
mux := server.NewMux(func(ctx context.Context) error { return backend.Ping(ctx) })
mux.HandleFunc("/webhook", myHandler)
server.ListenAndServe(ctx, cfg.Server.Address, mux) // graceful shutdown on ctx cancel
```

### Client

`NewClient(baseURL, apiKey string, opts ...ClientOption) *Client` - default `http.Client` timeout is 10s; auth is `Authorization: Bearer <apiKey>`. Functional options: `WithHTTPClient`, `WithOnResult` (per-call result callback), `WithCircuitBreaker`, `WithBreaker` (any `Breaker` implementation).

| Method | REST call | Notes |
|---|---|---|
| `CreateActivity(ctx, slug, name, priority, endedTTL, staleTTL)` | `POST /activities` | Upsert -> always `201`; `409` surfaced only as `activity.limit_exceeded` |
| `UpdateActivity(ctx, slug, UpdateRequest)` | `PATCH /activities/{slug}` | Full-content body: seed the session or send the final `ended` frame |
| `PatchActivity(ctx, slug, PatchRequest)` | `PATCH /activities/{slug}` | RFC 7396 merge-patch for mid-session ticks (uses `ContentPatch`) |
| `SendNotification(ctx, SendNotificationRequest)` | `POST /notifications` | Auto-fills `source_display_name` from `source` |
| `GetNotificationReceipt(ctx, id, wait)` | `GET /notifications/receipts/{id}` | Receipt of a send with `Acknowledge`; `wait` long-polls while it is active |
| `CancelNotificationReceipt(ctx, id)` / `CancelNotificationReceiptsByTag(ctx, tag)` | `POST /notifications/receipts/{id}/cancel`, `POST /notifications/receipts/cancel` | Stop the repeats; a key reaches only what it sent |
| `RetractNotifications(ctx, collapseID)` | `POST /notifications/retract` | Take back what the devices show under a collapse id; returns the device count |
| `CreateWidget(ctx, CreateWidgetRequest)` | `POST /widgets` | Upsert on (user, slug); `409` = `widget.limit_exceeded` |
| `UpdateWidget(ctx, slug, UpdateWidgetRequest)` | `PATCH /widgets/{slug}` | Sends `Content-Type: application/merge-patch+json` (RFC 7396) |
| `DeleteWidget(ctx, slug)` | `DELETE /widgets/{slug}` | - |
| `GetActivity(ctx, slug)` / `GetWidget(ctx, slug)` | `GET /activities/{slug}`, `GET /widgets/{slug}` | Read shapes; an approval's answer and a checklist's ticks come back on `Content`. `GetActivity` does not pass the server's `?wait=` long-poll, so poll on your own interval |

```go
client.CreateActivity(ctx, "build-42", "CI Build #42", cfg.PushWard.Priority, 900, 1800)

// Seed (full body) with a known template/state.
client.UpdateActivity(ctx, "build-42", pushward.UpdateRequest{
    State: pushward.StateOngoing, // "ongoing"
    Content: pushward.Content{
        Template: pushward.TemplateSteps,
        Progress: 0.5,
        State:    "Building",
    },
})

// Mid-session tick (merge-patch - unset fields preserved server-side).
client.PatchActivity(ctx, "build-42", pushward.PatchRequest{
    Content: &pushward.ContentPatch{Progress: pushward.Float64Ptr(0.75)},
})
```

> Activity state constants are **lowercase**: `StateOngoing = "ongoing"`, `StateEnded = "ended"`.

**Acknowledged notifications:** set `Acknowledge: &pushward.NotificationAcknowledge{}` (zero fields
take the server defaults: a repeat every 60s for up to an hour) and the push comes back until
someone taps an action without a URL that does not open the app; `SendNotificationResult`
then returns `Receipt`. `Tags`
group sends for `CancelNotificationReceiptsByTag`. With `CallbackURL` the server POSTs a
`CallbackEvent` once it is acknowledged or expires, signed with a secret derived from the
sending key; in the receiving handler, `pushward.VerifyCallback(r, apiKey)` checks the Standard
Webhooks headers (5 minute tolerance) and returns the event. `CallbackSecret(apiKey)` gives the
`whsec_` form for other webhook libraries. At most 25 alerts repeat at once per account
(`ErrCodeNotificationReceiptLimit`). The client retries a send after a network error or a 5xx,
which can deliver it twice, so set `CollapseID` too: a newer acknowledged send from the same key
with the same collapse id replaces the older one's repeats. For the same reason a retried
`CancelNotificationReceiptsByTag` can report 0 after the first attempt did the work.

**Retracting notifications:** `RetractNotifications(ctx, collapseID)` sends a silent push that
removes what each device shows under that collapse id and ends active receipts under it with
`ReceiptCancelRetracted`. Unlike the receipt cancels, a person's key or an organization key not
scoped by groups or tags reaches the whole account: a notification any other key sent under the
same id goes too, and so do the other keys' receipts under it. An organization key scoped by
groups or tags reaches only its audience's devices (there it still removes whatever shows under
the id) and ends only the receipts it sent. It is best effort. Apple Watch never gets it, the
iOS and macOS apps only from 1.20, so the returned device count is not proof of removal and 0
means nothing could be reached. The server allows 10 a minute per key and per account, shared
with every other caller on that account. Bound the call with your own context. Never retract and
then send under the same collapse id: the retract is a delayed low-priority push and can remove
the new notification too. Either send under the id (it replaces) or retract it, not both.

**Encrypted notifications:** the client sends what it is given. To encrypt, seal the request
first with [`e2e.SealRequest`](#end-to-end-encryption-e2e), which moves `Title`, `Subtitle`, `Body`
and `URL` into a `pw1` envelope in `Encrypted` and clears them. Level, collapse and thread ids,
source, icon, media, metadata, actions, acknowledge and tags stay readable: the server needs them
to deliver the push. The bridges and the relay send readable text and never hold a user's key.

**Models & constants:** `Content` (superset for full updates) vs `ContentPatch` (all-pointer, every field keeps `json:",omitempty"` per RFC 7396); template constants `TemplateGeneric` / `Alert` / `Steps` / `Countdown` / `Gauge` / `Timeline` / `Board` / `Log` / `Media` / `Approval` / `Checklist` / `Code` / `Queue`, plus `TemplateTimer`, the docs' name for countdown, which the server accepts and stores as `countdown`; the countdown clock takes `Direction` (`CountdownDown` by default, or `CountdownUp` to count up from `start_date` with no end), `Goal` (up only, in seconds), `ShowRuler` and the write-only `Paused` switch; the `board` template carries `[]BoardTile` (1-4 tiles), `log` carries `[]LogLine` (1-20 lines, newest-first), `media` carries the player fields below, `approval` carries `[]ApprovalOption` (2-4 options) plus the answer fields below, `checklist` carries `[]ChecklistItem` (1-8 items), the optional `AutoEnd` and the read-only `tick_url`, `code` carries `Code`, `QR` and `Sensitive`, `queue` carries `[]QueueRow` (1-8 rows) with `RowProgress` (`QueueRowProgressBar` / `Ring`), `Order` (`QueueOrderSender` / `Status`) and `AutoEnd`, and row statuses `QueueRowActive` / `Pending` / `Done` / `Failed`; approval style constants `ApprovalStylePrimary` / `Secondary` / `Destructive` and answer constants `ApprovalAnswerNone` / `ByUser` / `ByExpired`; trend constants `TrendUp` / `TrendDown` / `TrendFlat` (board tiles); log-level constants `LogInfo` / `LogWarn` / `LogError`; `TapAction` routing on every template/widget via `tap_action` / `url_action` / `secondary_url_action` (richer than the legacy `url` / `secondary_url` strings - adds method/headers/body for silent webhooks); notification levels `LevelActive` / `LevelPassive`; widget templates `WidgetTemplateValue` / `Progress` / `Status` / `Gauge` / `StatList` / `Trend` / `Countdown` / `Battery` / `Schedule` / `Flow` / `Heatmap`, plus `Segments` (progress and gauge) and `Checks` (`[]WidgetCheck`, status); severities `SeverityCritical` / `Warning` / `Info`, and `SeveritySuccess` for widgets only; accent colors `ColorRed` / `Orange` / `Green` / `Blue` (matching iOS system colors). Helpers: `BoolPtr` / `IntPtr` / `Int64Ptr` / `Float64Ptr` / `StringPtr`, `SeverityColor` / `SeverityIcon`, `CheckRank` and `SummarizeChecks` (a status widget's worst severity and "3 of 4 OK" label for apps without checks), `ClampQueueRows` with the `MaxQueueRows` / `MaxQueueRowLabelRunes` / `MaxQueueRowValueRunes` and `MaxWidgetChecks` / `MaxWidgetCheckLabelRune` bounds, `DisplayNameFor` / `(SendNotificationRequest).FillSourceDisplayName`, `MediaImage(url)`.

**Activity images:** `generic`, `steps` and `media` carry an optional poster image - `image_url` + `image_shape` (`ImageShapePoster` / `Square` / `Circle`, square when omitted) + `image_thumbhash`. The server answers **422 on every other template**, so never set them on `alert`, `countdown`, `gauge`, `timeline`, `board`, `log`, `approval`, `checklist`, `code` or `queue`. Switching *to* one of those templates clears an inherited trio server-side, so a merge-patch never has to null them; a switch between `generic`, `steps` and `media` keeps them, because all three have the slot. `image_url` must be https with a host and no userinfo (max 2048 runes). The **device** fetches it, not the server, and it also refuses private/LAN hosts - so a LAN URL is accepted by the API and never renders. `image_thumbhash` is padded standard-alphabet base64 (max 64 chars) and is the only tier that survives an unreachable URL, so for a self-hosted media server it *is* the image. Widgets have no image support. See the [`poster`](#packages) package for building all three from a provider's artwork URL.

**Media template:** a now-playing card. `media_title` (<=128 runes, the big line; the activity `name` is the source device and `subtitle` the artist / show / channel), `playback_state` (`PlaybackPlaying` / `Paused` / `Stopped` / `Buffering`, paused when omitted; only playing ticks on the device), `position_seconds` (>=0) sampled at `position_at` (unix seconds; the server stamps its receipt time when omitted and rejects more than 300s in the future), `duration_seconds` (>0, <=604800; omit for an indeterminate stream - no bar, elapsed still ticks), `volume` (0..1), `favorite`, and `controls` - a `MediaControls` of optional `TapAction` slots (`previous`, `play_pause`, `play`, `pause`, `next`, `stop`, `favorite`, `volume_down`, `volume_up`) plus `extra` (<=3, `icon` required). iOS picks `play` / `pause` by state and falls back to `play_pause`. An http(s) control is always a silent webhook: the server defaults an empty method to `POST` and answers **422 to `foreground: true`**; a custom scheme opens that app. All eight fields are **422 on any other template** and a switch away from `media` clears them. On `ContentPatch`, re-sending `position_seconds` without `position_at` makes the server re-stamp `position_at` (so send both to keep your own clock); `controls` deep-merges per slot while `controls.extra` replaces wholesale. Position-only ticks go out as low-priority coalescable pushes, everything else as structural. `url_action` / `secondary_url_action` are accepted but not rendered on `media`.

**Approval template:** a question card with 2-4 answer buttons. `state` is the question, `options` is `[]ApprovalOption`: `id` (required, unique, `^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$` - it lands in `answer.option`), `title` (required, <=24 runes), `style` (`ApprovalStylePrimary` / `Secondary` / `Destructive`; omitted, the first option renders primary and the rest secondary), `icon` (required with 3+ options), `authentication_required` (the phone asks for an unlock before the option fires; the server cannot enforce it, and Android builds older than the field fire with one tap; a locked iPhone asks for Face ID or the passcode before any button on the card anyway). An option **with** a `url` is a producer webhook and follows the silent-webhook rules above (empty method becomes `POST`, `foreground: true` is 422 on http(s)); an option **without** one gets a server-signed answer URL filled in: the first tap wins, the server records `answer` (`option` + `at` + `by`), pushes the answered card high-priority and ends the activity a few seconds later (`dismissal_ttl` controls how long it lingers). `source` (<=24 runes) labels who is asking; `details` holds up to 2 label/value rows. `end_date` plus `on_expire` (an option id or `ApprovalAnswerNone`) arms a deadline: the sweep records the default with `by: "expired"`; any `on_expire` requires `end_date` on the merged content. `answer` is **server-owned and read-only** - never send it. Re-sending a changed `options` set (any field, `authentication_required` included) or a new `step` starts a new round and clears it; an identical set on the same step keeps it. All of these fields are 422 on other templates, and `approval` rejects `url_action` / `secondary_url_action` (those slots mirror the first two options for older app builds) plus `alarm` / `snooze_seconds`.

**Checklist template:** a short list the user ticks from the Lock Screen, Dynamic Island, watch, Mac or Android notification. `items` is `[]ChecklistItem`, 1-8 of them: `id` (1-16 characters of `[A-Za-z0-9_-]`, unique), `label` (1-40 runes) and `checked`. Every write replaces the whole list, but `checked` is a `*bool` for a reason: on a PATCH an item whose `id` is already stored keeps the server's value when `checked` is nil, so relabelling or adding items does not untick what the user did. Set it only to force a state. The exception is a restart: an update with `State: StateOngoing` on an activity that has ended starts a new run, and there a nil `checked` means unchecked, so running the example below again after the list finished brings back Milk and Eggs unticked and Bread ticked, as sent. The server fills `progress` and `state` ("3 of 8") for older app builds and ends the activity a few seconds after the last tick; unticking before then keeps it alive. Set `AutoEnd: pushward.BoolPtr(false)` to keep a finished list on screen ("All done") until you end it yourself; nil keeps the stored value (true on an activity that never set it), and setting it back to true on a fully ticked list ends it after the same delay. `tick_url` is the signed URL the devices tick through - read-only, decoded from responses and stripped from writes. There is no callback and no answers feed: read the ticks back with `GetActivity`. Every item is a tap target, so `checklist` answers 422 to `url`, `secondary_url`, `url_action`, `secondary_url_action` and `alarm` (`tap_action` is fine), and to the approval, media, clock, board, log or image fields; switching an activity to `checklist` clears the ones it inherited, so a merge-patch never has to null them. `items` or `auto_end` on any other template is a 422, and a switch away from `checklist` clears the stored ones.

```go
client.CreateActivity(ctx, "groceries", "Groceries", 5, 3600, 0)
client.UpdateActivity(ctx, "groceries", pushward.UpdateRequest{
    State: pushward.StateOngoing,
    Content: pushward.Content{
        Template: pushward.TemplateChecklist,
        Icon:     "cart",
        Items: []pushward.ChecklistItem{
            {ID: "milk", Label: "Milk"},
            {ID: "eggs", Label: "Eggs"},
            {ID: "bread", Label: "Bread", Checked: pushward.BoolPtr(true)},
        },
    },
})

a, err := client.GetActivity(ctx, "groceries")
if err != nil {
    return err
}
for _, it := range a.Content.Items {
    if it.Checked != nil && *it.Checked {
        log.Printf("ticked: %s", it.Label)
    }
}
```

**Code template:** a one-line code to type or show somewhere: a parcel locker, a counter, a login prompt. `code` is required, 1-16 runes, drawn exactly as sent (spaces and dashes too), and a line break in it is a 422. `qr` is an optional payload of at most 84 bytes (bytes, not runes) that the Lock Screen draws as a QR code next to the code; the Dynamic Island and the watch skip it, and Android shows it in the app. With `end_date` the card counts down, and the server ends the activity by itself when the date passes, so there is no final update to send. `Sensitive: pushward.BoolPtr(true)` keeps the code off the Lock Screen (dots), the Dynamic Island, the watch, the Android lock screen (the whole card is hidden while the phone is locked) and the Android chip, and out of `state`, which means out of every alert too. The PushWard app and the Mac show it. A card made anew (after it ended and was removed, or another template used the slug) starts unhidden, so send `Sensitive` on every send of a private code. The card has no buttons: `url`, `secondary_url`, `url_action`, `secondary_url_action`, `alarm`, `live_progress` and the image fields are a 422, `tap_action` is fine. Leave `progress`, `state` and `start_date` alone, the server fills them for older app builds, which show the generic card with the code in its state line. Every code change is a high-priority push.

```go
end := time.Now().Add(48 * time.Hour).Unix()
client.UpdateActivity(ctx, "locker", pushward.UpdateRequest{
    State: pushward.StateOngoing,
    Content: pushward.Content{
        Template: pushward.TemplateCode,
        Code:     "482 913",
        QR:       pushward.StringPtr("P|00000000000|482913"),
        Subtitle: "Locker WAW123M",
        EndDate:  &end,
    },
})
```

A new code drops the stored `qr` and `end_date` unless it sends its own, so send them together with the code they belong to. Resending the same code keeps both, and `sensitive` stays as you set it either way:

```go
client.PatchActivity(ctx, "locker", pushward.PatchRequest{
    Content: &pushward.ContentPatch{
        Code:    pushward.StringPtr("735 190"),
        QR:      pushward.StringPtr("P|00000000000|735190"),
        EndDate: pushward.Int64Ptr(time.Now().Add(24 * time.Hour).Unix()),
    },
})
```

To take the QR off a code that stays the same, send `qr` as `StringPtr("")`. Its `end_date` can't be removed that way: clearing it needs a null, which this client can't send.

**Queue template:** up to 8 rows that each have their own state, for a download queue or a set of parallel CI jobs. A `QueueRow` has a `label` (1-40 runes), a `status` (`QueueRowActive` when omitted, `Pending`, `Done` or `Failed`), an optional `progress` 0..1 drawn on active and failed rows, and a `value` of at most 16 runes for a speed or a size. Rows are replaced as a whole on every write. `RowProgress` is `bar` (the default, three rows fit) or `ring` (four), and `Order: pushward.QueueOrderStatus` sorts failed rows first, then active, pending and done, keeping your order inside each group. The server fills `progress` (the mean over the rows) and `state` ("3 of 7") and ends the activity a few seconds after the last row is done; a failed row never counts as done, and `AutoEnd: pushward.BoolPtr(false)` keeps a finished queue open, as on a checklist. A patch that changes only rows' `progress` or `value` goes out as a low-priority push. `url_action` and `secondary_url_action` draw as one button row under the rows, which drop a row to fit. `alarm`, `live_progress`, the board, log, checklist and image fields are a 422, and so are `rows`, `row_progress` and `order` on any other template.

```go
client.UpdateActivity(ctx, "downloads", pushward.UpdateRequest{
    State: pushward.StateOngoing,
    Content: pushward.Content{
        Template: pushward.TemplateQueue,
        Rows: []pushward.QueueRow{
            {Label: "ubuntu-24.04.iso", Progress: pushward.Float64Ptr(0.42), Value: "12 MB/s"},
            {Label: "photos.zip", Status: pushward.QueueRowPending},
            {Label: "notes.txt", Status: pushward.QueueRowDone},
        },
    },
})
```

**Gauge thresholds:** `gauge` takes `Thresholds` too, at most 4 (timeline keeps its 5). Exactly one threshold inside `min_value..max_value` is drawn as a target next to the value ("19.5 -> 21"), so don't repeat it in `state`; two or more are drawn as zone marks only. A threshold outside the range is accepted and not drawn. Leaving `Thresholds` out keeps the stored ones, and the null that clears them can't be sent from this client, so to take the target away send a single threshold outside `min_value..max_value`.

**Widget segments and checks:** `Segments` (2-10) cuts a `progress` widget's bar, or a `gauge` widget's ring in place of its four quarters, into that many equal parts. `Checks` is a `status` widget's row of marks: 1-20 `WidgetCheck`s with a `label` (1-32 runes, read by VoiceOver and TalkBack and listed in the app, not drawn) and a required `severity` (`info`, `warning`, `critical` or `success`, lowercase), kept in the order sent. Set `StaleAfter` with checks so a source that goes quiet shows as stale. Either field on another template is a 422. On a PATCH that moves a widget holding one of them to another template the server wants an explicit null, which this client can't send: `CreateWidget` replaces the whole content instead.

**Heatmap widget:** a calendar grid of daily values, like a GitHub contributions graph. `cells` is `[]*float64` with 7-154 entries (one to 22 weeks), oldest first. A nil entry is a day with no data: it goes out as `null` in its own slot and the apps draw it differently from a zero, so map gaps to nil, not 0. At least one cell must be a number. The last cell is the day of `end_date` when set, otherwise the day of the widget's last update. The server keeps the raw values; the apps band them into five levels between `min_value` (default 0) and `max_value` (default the largest cell). `label`, `value` and `unit` fill the header.

```go
client.CreateWidget(ctx, pushward.CreateWidgetRequest{
    Slug: "commits",
    Name: "Commits",
    Content: pushward.WidgetContent{
        Template: pushward.WidgetTemplateHeatmap,
        Label:    "Commits",
        Value:    pushward.Float64Ptr(15),
        Cells: []*float64{
            pushward.Float64Ptr(3), pushward.Float64Ptr(0), nil, // nil: no data that day
            pushward.Float64Ptr(5), pushward.Float64Ptr(1), pushward.Float64Ptr(2), pushward.Float64Ptr(4),
        },
    },
})
```

### Poster images (`poster`)

`ValidImageURL(raw)` applies the server's syntactic `image_url` rules and nothing else - no IP filtering, because dropping a LAN URL here would also drop the thumbhash the card could still show.

`Source` resolves a URL to a thumbhash. `Disabled{}` always returns `""`, so a provider holds a `Source` unconditionally and never branches on whether the feature is on; `Static(hash)` is the canned Source for tests. `NewResolver(Config{})` builds the real one: it fetches in the background under a 2-slot semaphore, waits at most `InlineWait` (default 600ms) before answering, and caches results in a relay-wide 512-entry LRU - positives forever, failures for 15 minutes, and timeouts not at all (a deadline is a statement about load, not about the URL, and the cache is keyed by URL alone, so a poisoned CDN entry would take every tenant with it). A miss returns `""` now and lands for the next frame, which on a stream of Live Activity pushes is invisible; a webhook that blocked for the full fetch would not be. Nothing here returns an error or panics: every failure is an empty hash. `Config.OnResult` is the optional hook that reports each fetch as `ok` / `refused` / `timeout` / `error`, which is how the relay counts them without this package importing a metrics library.

Fetches are bounded on every axis a webhook payload could otherwise choose: at most 2 MiB on the wire, 8M pixels, and roughly 24 MiB of decoded frame buffer - estimated from the image header, because a 64 KB 16-bit PNG that passes a pixel cap still asks for over 100 MB, which is more than a relay pod is allowed. URLs longer than `MaxImageURLRunes` are refused before they can become cache keys, and userinfo is refused outright (Go forwards `user:pass@` as an `Authorization` header).

`AllowPrivateHosts` is **off by default**. The hosted relay is multi-tenant and its webhook payloads are attacker-controlled, so with it off the resolver fetches `https` only, and the dialer refuses loopback, RFC 1918, CGNAT/Tailscale, link-local, multicast and the other special-purpose ranges - including every IPv6 spelling of a v4 address (v4-mapped, v4-compatible, NAT64, 6to4), checked on the *resolved* address per dial, which is what makes it DNS-rebinding safe and what catches a public host redirecting to a private one. A self-hosted relay that should reach a LAN media server turns it on, which also re-allows cleartext `http`.

`Apply(ctx, src, &content, url, shape)` sets all three fields at once, writing the shape only when a URL or hash survived. A `Disabled` source writes none of them: off has to mean the card carries no image fields, since `image_url` alone would still publish the media server's hostname. `ApplyFetchURL` is the variant for a provider whose fetch URL differs from what the device should render (Jellyfin asks for a small transcoded JPEG).

The encoder is a vendored, encode-only port of [ThumbHash](https://github.com/evanw/thumbhash) (MIT), decoding through the standard library only - `image/jpeg`, `image/png`, `image/gif`. **WebP and AVIF do not decode and yield no hash**, deliberately: no new module dependency is worth a placeholder, and a new `require` in `shared/go.mod` ripples `go.sum` churn into all seven modules.

### End-to-end encryption (`e2e`)

The user creates the key in the PushWard app and copies it out as 64 hex characters. `ParseKey` reads it (whitespace and case do not matter; an `hlk_` or `hla_` key there is `ErrIntegrationKey`) and keeps only what it derives, so parse once at startup and hold on to the `*e2e.Key`:

```go
key, err := e2e.ParseKey(cfg.E2EKey)
if err != nil {
    return err // never contains the key
}
req := pushward.SendNotificationRequest{Title: "Disk full", Body: "/var is at 97% on db01"}
if err := e2e.SealRequest(key, &req); err != nil {
    return err // req is left as it was
}
err = client.SendNotification(ctx, req)
```

`key.KID()` is the 8-character Key ID the app shows next to the key; put it on a settings page so the user can check both sides hold the same one. fmt and slog print a key as `e2e key <kid>`, never the key.

An organization's integration key works the same way with the organization's key in place of a personal one. An admin creates it outside the app (`pushward e2e generate`, or `openssl rand -hex 32`; **Create Key** in the app would make it their own key) and hands it out, and members add it in PushWard 1.18 or later under Settings > End-to-End Encryption > Organization Keys. A member without it sees a locked notification on 1.17 or later, and the server's placeholder text on older builds.

An envelope is at most 3072 characters, about 2266 bytes of JSON. `SealRequest` shortens instead of refusing: title and subtitle are cut to 256 code points and the body to 4096 (the apps show no more), then the body loses characters from its end and, only once it is down to one, the title. Length is measured in JSON bytes, so CJK text keeps about a third as many characters as ASCII, and escaped characters count at their escaped size. It returns `ErrTooLong` only when the subtitle and url alone overfill the envelope; `Seal` is the strict form that refuses anything over. The url has to pass the server's rule (`javascript:`, `data:`, `file:` and `vbscript:` are refused), because the server cannot check it once sealed.

The server checks only the envelope's shape. It answers 422 `notification.encrypted_too_large` (`ErrCodeNotificationEncryptedTooLarge`) when the push, actions and media included, would pass the 4 KB APNs payload. An organization key gets 422 `notification.encryption_unavailable` (`ErrCodeNotificationEncryptionUnavailable`) only if PushWard turns encryption for organizations off again; it has been on since 2026-10-13. `testdata/vectors-v1.json` is the vector file every implementation (server, apps, CLI, MCP, Home Assistant) is tested against; a test pins its hash.

### Resilience

Every call goes through one retry/backoff path (`doWithRetry`):

- **Up to 5 attempts.** Integer exponential backoff with equal jitter, capped at 30s, on `5xx` / network errors.
- **`429`** honors the `Retry-After` header or `problem.retry_after_ms`, clamped to a 2-minute maximum so a hostile/buggy value can't park the goroutine.
- **Non-`409` `4xx`** fails fast (no retry).
- **`409`** is handled per call - `activity.limit_exceeded` / `widget.limit_exceeded` surface as typed errors.

**Error model:** failures return `*HTTPError` carrying `StatusCode` plus RFC 9457 Problem fields (`Type` / `Title` / `Detail` / `Code` / `RetryAfterMs`). Two codes come wrapped in their own type, which unwraps to the `*HTTPError`: `quota.exceeded` as `*QuotaExceededError` (with the quota's kind, usage and reset date) and `activity.limit_exceeded` as `*ActivityLimitError`. Branch on the stable `Code` via `errors.As`:

```go
var he *pushward.HTTPError
if errors.As(err, &he) && he.Code == pushward.ErrCodeActivityLimitExceeded {
    // back off creating new activities for this app
}
```

**Circuit breaker (optional):** `NewCircuitBreaker(threshold, cooldown)` opens after N consecutive backend faults and half-opens for a single probe after the cooldown. Only genuine `5xx`/network exhaustion trips it; `4xx`/`409`/`429` prove the backend is reachable and never open it. Attach with `WithCircuitBreaker`; calls return `ErrCircuitOpen` while open. `WithBreaker` takes any `Breaker` (the five methods `*CircuitBreaker` has): the relay gives each tenant's client its own breaker in front of a server-wide one. For a gauge use `Blocking()`, true only while `Allow` would refuse; `IsOpen()` stays true past the cooldown until the next call.

### Widget poller (`widgets`)

A generic background poller that publishes numeric values to the widget API - a primitive separate from Live Activities. `New(client, []Spec, logger)` validates specs; `Manager.Start` spawns one goroutine per scalar widget and one supervisor per multi-source / `stat_list` spec. The first poll is synchronous so the initial `CreateWidget` carries a real value; `gauge`/`progress` defer creation until the first numeric value. Implement `ValueSource` (single scalar), `MultiValueSource` (label-keyed fan-out), `StatListSource` (rows) or `ChecksSource` (a status widget's marks), or use the `...Func` adapters. Return `ErrNoData` to skip a tick. A `ChecksSource` spec is a status widget: the manager draws the first 20 checks, PATCHes when they change (heartbeat as for stat_list) and sets the widget's severity and label from all of them with `pushward.SummarizeChecks`; a tick with no checks leaves the stored ones, so give it a `StaleAfter`.

Defaults: `DefaultInterval` 60s, `DefaultMaxSeries` 20, `DefaultMaxStatRows` 6 (server cap), `DefaultMissGrace` 2; ticker jitter is 25% of the interval. `UpdateMode` is `UpdateOnChange` (default, within `MinChange` tolerance) or `UpdateAlways`. `Spec.PushThrottle` and `Spec.StaleAfter` are passed through at create time only - the manager's PATCHes carry content, never config, so changing either needs the widget recreated. Currently consumed by the `grafana` bridge.

`Spec.Content.Style` (`pushward.WidgetStyleStandard` / `Bold` / `Classic`, any template), `StyleBySize` (the same per size: keys `small`, `medium`, `large`, `lock_screen`), and on stat_list `Density` / `DensityBySize` (`auto`, `compact`, `comfortable`) go out on the create and on every PATCH, heartbeats included: a create replaces the whole content, so a restart that sent them without the looks would drop them. A value sent through the API overrides what the user picked for the widget in the app; leave it empty and their pick applies (Standard and auto without one). `pushward.ValidateWidgetLooks` checks all four, and `Segments` (2-10, progress and gauge only), with the server's 422 message; `New` runs it on every spec. A PATCH leaves out an empty value (omitempty), so name the key in `UpdateWidgetRequest.ClearContent` (for example `"subtitle"` or `"checks"`) to send it as JSON null, which clears it on the server.

The manager drives the five scalar-shaped templates. `trend` also defers creation until a value exists, but its `points` array has no source behind it: seed `Spec.Content.Points` yourself or the create is rejected. `battery`, `schedule`, `flow` and `heatmap` need whole objects per tick rather than a number, so they are modelled in `pushward` (`BatteryDevice`, `SchedulePeriod`, `FlowNode` / `WidgetFlow`, `WidgetContent.Cells` with a nil cell for a day without data, plus `TimerValue` for `subtitle_timer` and `stat_rows[].timer`) and posted directly through the client.

### Auth (`auth`)

`RequireHeader(header, expected)` middleware and `CheckHeader(r, header, expected)` inline check, both constant-time (`crypto/subtle`) and **fail-closed**: an empty `expected` rejects/returns false for every request, so an unconfigured secret never authenticates.

### Concurrency primitives (`syncx`)

| Type | Purpose |
|---|---|
| `DropCounter` | Counts drops; logs on the 1st and every Nth drop |
| `Periodic` | Runs a function on an interval in a background goroutine (`Start` / `Stop`) |
| `TimerGroup` | Single re-armable `AfterFunc` timer with `Reset` / `Stop` / `Close` / `Wait` - drives the relay's two-phase end |

All are zero-value-or-constructor ready and concurrency-safe.

### Text helpers (`text`)

`FormatBytes(int64)` -> human-readable size; `Truncate` / `TruncateHard` (rune-safe); `Slug(prefix, input)` URL-safe slug with a SHA-256 fallback for non-alphanumeric input; `SlugHash` / `HashHex`; `SanitizeURL` (returns the input only if it is `http`/`https` with a host); the exported `NonAlphanumeric` regexp.

### Test utilities (`testutil`)

`MockPushWardServer(t)` starts an `httptest` server that records calls **and validates them against the public API contract** (slug pattern, name/field length caps, per-template required fields, color/URL rules, the generic/steps/media-only activity-image trio, the media-only player fields and their control slots), returning proper `201`/`200`/`400`/`404` with RFC 9457 Problem bodies - not a blind `200 OK`. Also `MockPushWardServerFailingPatches` (drives update-failure paths), `GetCalls`, `CountPath`, `UnmarshalBody`, `RequireValueMap`, and the `APICall` struct.

Acknowledged sends become receipts the way the server keeps them: notification ids count up from 1, a newer acknowledged send from the same key with the same `collapse_id` supersedes the older receipt, and the 26th active one is a `409 notification_receipt.limit_exceeded`. `GET /notifications/receipts/{id}`, `POST /notifications/receipts/{id}/cancel` and `POST /notifications/receipts/cancel` read and cancel them (no long-poll; receipts expire on time but never repeat). They are scoped to the exact `Authorization` header, which is how the server scopes an `hlk_` key; an `hla_` app token there reaches every receipt on the account. Out-of-range `repeat_seconds`, `expire_seconds` or `action_title` and more than 10 tags get the server's schema answer, a 422 with no code; the other acknowledge rules (push false, level passive, the `pw_ack` id, a tag off the pattern, tags without acknowledge) get its `400 notification.invalid`. `MockPushWardServerWith(t, MockOptions{...})` picks the failures: `NotifyStatus` / `ActivityStatus` (what `MockPushWardServerRejecting` sets; an `ActivityStatus` of 409 answers with the server's `activity.limit_exceeded` body), `AckStatus` + `AckCode` for acknowledged sends only (the same as `MockPushWardServerRejectingAck(t, status, code)`), `CancelStatus` for both cancels, and `RetractStatus` / `RetractDevices` for `POST /notifications/retract` (it answers 1 device by default and cancels every active receipt under the collapse id, whichever key sent it), and `WidgetStatus` for `POST /widgets` and `PATCH /widgets/{slug}` (a PATCH answers it before the widget lookup), which checks the slug, name, template, severity, `segments` and `checks` the way the server does (403 is a key without the widgets scope). The mock holds widgets: a POST upserts, a PATCH merges onto the stored widget (`404 widget.not_found` before the create), a GET reads it back, and `StoredWidget(t, srv, slug)` returns what it holds. `CallsTo` picks the recorded calls to one method and path, in order.

## Development

Run from the `shared/` directory:

```bash
go build ./...
go vet ./...
go test ./... -count=1
```

Or from the repo root (the Go workspace):

```bash
go test ./shared/... -v -count=1
```

Lint the module the way CI does, from inside it (`golangci-lint run` at the workspace root lints nothing):

```bash
cd shared && golangci-lint run ./...
```

Every bridge CI runs its tests with the race detector (`-race -count=1 -v`); add `-race` locally when touching shared code those bridges exercise.

## CI/CD

`shared/` produces **no image and no binary** - it has no release of its own. Because every bridge imports it, a change under `shared/**` triggers each bridge's CI workflow (via path filters) plus the workspace-wide `golangci-lint` workflow, and ships only when a consuming bridge is tagged `<bridge>/v<X.Y.Z>`. Be conservative about churn here: one shared edit re-tests and can re-release every bridge. Release mechanics live in the [root README](../README.md).

## Server compatibility

The `pushward.Client` is **hand-written, not generated** - keep it in sync with the contract owner, [pushward-server](https://pushward.app)'s `openapi.yaml` (endpoints, request/response JSON keys & casing, auth headers, RFC 9457 Problem codes). Note the casing split that is the historical #1 bug source: REST bodies are snake_case, while the activity content model mirrors the iOS APNs `ContentState`. Released App Store iOS clients **cannot be hot-fixed**, so never remove/rename a route, change key casing, or tighten a required field without confirming backward compatibility first.

## Troubleshooting

This module logs via the standard library `log/slog`; the consuming bridge configures the handler and level. Enable debug output in the bridge (e.g. set its log level to `debug`) to see retry/backoff and rate-limit warnings.

| Symptom | Cause / fix |
|---|---|
| `pushward.url is required` / `pushward.api_key is required` at startup | `Validate()` failed - set `url` and `api_key` (or `PUSHWARD_URL` / `PUSHWARD_API_KEY`). Remember env vars override YAML. |
| `pushward.priority must be 0-10` | Priority out of range; or `PUSHWARD_PRIORITY` had trailing garbage (parsed strictly). |
| Repeated `retrying PushWard request` warnings | Backend returning `5xx` / network errors; the client retries up to 5x with capped backoff. Check server health and the `url`. |
| `rate limited by PushWard` warnings | `429` responses; the client honors `Retry-After` (clamped to 2 min). Reduce send rate. |
| `*HTTPError` with `Code == activity.limit_exceeded` / `widget.limit_exceeded` | The app hit its activity/widget cap on the server - stop creating new ones, or raise the plan limit. |
| `ErrCircuitOpen` | The attached circuit breaker is open after sustained backend faults; it half-opens after the cooldown. |
| `401 unauthorized` from a bridge's own webhook route | `auth` is fail-closed - an empty expected secret rejects every request. Configure the webhook token. |
| `widgets` widget never created | A `gauge`/`progress` source returned no numeric value yet, or the source returns `ErrNoData` every tick. |

## Requirements

- **Go 1.27.2** (see `go.mod`); part of the repo-root `go.work` workspace.
- A running [pushward-server](https://pushward.app) and an app API key (the consuming bridge supplies these).

## License

Part of the public [`pushward-integrations`](https://github.com/mac-lucky/pushward-integrations) repository. See the repository for license terms.
