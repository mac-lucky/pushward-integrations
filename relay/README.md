[![Website](https://img.shields.io/badge/pushward.app-5B4FE5?style=for-the-badge&logo=safari&logoColor=white)](https://pushward.app)
[![App Store](https://img.shields.io/badge/App_Store-Download-0D96F6?style=for-the-badge&logo=apple&logoColor=white)](https://apps.apple.com/app/id6759689999)
[![Docs](https://img.shields.io/badge/Docs-API_Reference-5B4FE5?style=for-the-badge&logo=readthedocs&logoColor=white)](https://pushward.app)

[![CI](https://github.com/mac-lucky/pushward-integrations/actions/workflows/ci.yml/badge.svg)](https://github.com/mac-lucky/pushward-integrations/actions/workflows/ci.yml)
[![Image](https://img.shields.io/badge/ghcr.io-pushward--relay-2496ED?logo=docker&logoColor=white)](https://github.com/mac-lucky/pushward-integrations/pkgs/container/pushward-relay)

# PushWard Relay

Self-hostable, multi-tenant webhook gateway that turns webhooks from your homelab and infrastructure tools - Grafana, ArgoCD, the \*arr suite, Proxmox, Jellyfin, and more - into **PushWard Live Activities and push notifications** on iPhone (Dynamic Island + Lock Screen). One binary serves many tenants: each request is authenticated by its own `hlk_` integration key, so there is **no per-service API key in config**.

> **New to PushWard?** PushWard delivers real-time Live Activities to your iPhone's Dynamic Island and Lock Screen. Learn more at [pushward.app](https://pushward.app) and download the app from the [App Store](https://apps.apple.com/app/id6759689999).

## Contents

- [How it works](#how-it-works)
- [Features](#features)
- [Prerequisites](#prerequisites)
- [Quickstart (Docker)](#quickstart-docker)
- [Configuration](#configuration)
- [Build & run from source](#build--run-from-source)
- [Endpoints](#endpoints)
- [Providers](#providers)
- [Development](#development)
- [CI/CD & Releases](#cicd--releases)
- [Server compatibility](#server-compatibility)
- [Troubleshooting](#troubleshooting)
- [Requirements & License](#requirements--license)

## How it works

```
external service --POST /<provider>--> pushward-relay --REST API--> pushward-server --APNs--> iOS
   (hlk_ key in Authorization)        (auth + rate limit)        (api.pushward.app)        (Live Activity / push)
```

A service POSTs its native webhook to a per-provider route (e.g. `POST /grafana`). The relay extracts the tenant's `hlk_` key from the `Authorization` header, decodes the payload, maps the event to the PushWard activity lifecycle (create / update / two-phase end) or a one-shot push notification, and calls the [pushward-server](https://pushward.app) REST API. The server delivers via APNs to the PushWard iOS app. Per-tenant state (alert grouping, ArgoCD sync tracking, download dedup) is persisted in PostgreSQL with TTL cleanup.

Relay notifications are not end-to-end encrypted. The relay never holds a user's encryption key, so the text it builds from a webhook reaches the server readable, like any other notification sent without one.

## Features

- **Multi-tenant by design** - tenants are identified by their `hlk_` integration key, extracted from every request by shared auth middleware. No per-service key configuration; one relay serves many users.
- **22 webhook routes** across **16 configurable provider blocks** (the `starr` block serves Radarr, Sonarr, and Prowlarr; the `gitea` block serves Gitea and Forgejo). See [Providers](#providers).
- **Universal webhook** - `POST /` routes a payload it recognises to its provider, and anything else to the universal route: 67 presets map documented payloads (Alertmanager, PagerDuty, GitHub, GitLab, Sentry and more) to alert or progress cards, and any other JSON becomes one plain notification. Off by default. See [Root route](#root-route-post-).
- **Two-phase end lifecycle** - completion events send a final `ONGOING` update (so the result shows on the Dynamic Island), then `ENDED` after a short display delay. Used by ArgoCD, Radarr, Sonarr, Jellyfin, Paperless, Unmanic, Proxmox, Overseerr, Uptime Kuma, Gatus, Backrest, Gitea, Forgejo, Komodo, and TrueNAS. Grafana, Prowlarr, Bazarr, and Changedetection are fire-and-forget.
- **Push notifications** - one-shot APNs alerts for events that don't fit a Live Activity (Grafana alerts, Bazarr subtitle downloads, Prowlarr grabs).
- **Acknowledged alerts** - `?ack=1` makes an alert's push repeat until someone acknowledges it, and the resolve stops it. See [Acknowledged alerts](#acknowledged-alerts-ack1).
- **Retracted alerts** - `?retract=1` takes an alert's push back off the devices when it resolves, instead of leaving a "Resolved" in its place. See [Retracted alerts](#retracted-alerts-retract1).
- **Cross-provider notification threads** - Radarr/Sonarr/Overseerr/Jellyfin notifications about the same movie (TMDB id) or show (TVDB id) collapse into one iOS notification thread.
- **PostgreSQL state store** - persistent alert grouping, sync tracking, and download dedup with a background TTL sweep every 30s.
- **Per-tenant client pool** - LRU pool of PushWard API clients keyed by `hlk_` hash (up to 1,000 concurrent tenants). Each tenant has its own circuit breaker, so one tenant's failing calls don't stop the others; a server-wide breaker opens only for a run of failures, with no success in between and no gap longer than the cooldown, that spans at least 3 tenants (server down, connections refused, 503s for everyone).
- **Dual-layer rate limiting** - per-IP (5 req/s, burst 20; an IPv6 client's whole /64 shares one bucket) and per-key (1 req/s, burst 10) token buckets.
- **Live credential rotation** - optional DB `password_file` watched via fsnotify; the connection pool resets automatically when the file changes.
- **Built-in observability** - auto-generated OpenAPI 3.1 spec (`/openapi.json`) + interactive docs (`/docs`), Prometheus `/metrics` on a separate internal listener, and optional OpenTelemetry OTLP/gRPC tracing.
- **Graceful shutdown** - flushes pending two-phase ENDED timers and waits for in-flight callbacks on SIGINT/SIGTERM.

## Prerequisites

- A running **PushWard server** (`https://api.pushward.app`, or your own deployment)
- A **PostgreSQL** database for the relay state store
- The **PushWard app** ([App Store](https://apps.apple.com/app/id6759689999)) subscribed to the slugs you push to
- One **PushWard integration key** (`hlk_` prefix) per tenant - created in the PushWard app

## Quickstart (Docker)

The Docker build context **must be the repo root** so the Dockerfile can `COPY shared/` and `relay/`.

```bash
# Build (context = repo root, not the relay/ dir)
docker build -f relay/Dockerfile -t pushward-relay .

# Run (exposes the webhook server :8090 and the metrics server :9090)
docker run -p 8090:8090 -p 9090:9090 \
  -v "$(pwd)/config.yml:/config/config.yml:ro" \
  -e PUSHWARD_URL=https://api.pushward.app \
  -e PUSHWARD_DATABASE_DSN='postgres://user:pass@db:5432/pushward_relay?sslmode=disable' \
  pushward-relay
```

### Docker Compose

```yaml
services:
  pushward-relay:
    image: ghcr.io/mac-lucky/pushward-relay:latest
    ports:
      - "8090:8090"   # webhook server
      - "9090:9090"   # internal Prometheus metrics
    volumes:
      - ./config.yml:/config/config.yml:ro
    environment:
      - PUSHWARD_URL=https://api.pushward.app
      - PUSHWARD_DATABASE_DSN=postgres://user:pass@db:5432/pushward_relay?sslmode=disable
```

The image `ENTRYPOINT` is `/pushward-relay` with default `CMD ["-config", "/config/config.yml"]`, runs as non-root UID 1000, and exposes ports 8090 and 9090.

## Configuration

Settings come from a YAML config file (`-config` flag, default `config.yml`) **or** environment variables. **Environment variables override YAML.** The standardized env prefix is `PUSHWARD_*`. See [`config.example.yml`](./config.example.yml) for the full annotated example.

### Required

| Env Variable | Config Key | Description | Required |
|---|---|---|---|
| `PUSHWARD_URL` | _(none)_ - also `-pushward-url` flag | PushWard server base URL the relay calls to create/update/end activities and send notifications. The `-pushward-url` flag wins over the env var. | Yes |
| `PUSHWARD_DATABASE_DSN` | `database.dsn` | PostgreSQL connection string (pgx DSN). Config load fails if empty. | Yes |

### Server & runtime

| Env Variable | Config Key | Description | Default |
|---|---|---|---|
| `PUSHWARD_SERVER_ADDRESS` | `server.address` | Listen address for the main webhook HTTP server. | `:8090` |
| `PUSHWARD_LOG_LEVEL` | _(env only)_ | `debug`, `info`, `warn` or `error`. Read before the config file, so it works even when config loading is what failed. An unrecognised value warns and stays at `info`. | `info` |
| `PUSHWARD_SERVER_METRICS_ADDRESS` | `server.metrics_address` | Listen address for the internal-only Prometheus metrics server (`GET /metrics`). Must differ from `server.address` or config load fails. Set empty to disable. | `:9090` |
| `PUSHWARD_DATABASE_PASSWORD_FILE` | `database.password_file` | Path to a file holding the DB password; overrides the password in the DSN and is watched via fsnotify for live rotation (pool resets on change). | _(empty)_ |
| `PUSHWARD_TRUSTED_PROXY_CIDRS` | `trusted_proxy_cidrs` | CIDRs of trusted reverse proxies. Only when `RemoteAddr` falls in one of these are `CF-Connecting-IP` / `X-Real-IP` / `X-Forwarded-For` honored for per-IP rate limiting. Comma-separated as env; a YAML list in the file. | _(empty)_ |
| _(none)_ | `circuit_breaker.threshold` | Consecutive outbound-API failures before a tenant's breaker opens, and before the server-wide one does (which also needs 3 tenants among them). Must be `>= 1`. | `5` |
| _(none)_ | `circuit_breaker.cooldown` | How long a breaker stays open before allowing a probe. Must be `>= 1s`. | `30s` |

### State keys

Up to 0.14 the relay stored the raw `hlk_` key in the `user_key` column of `relay_state`, so anyone who could read the table could send as any tenant. 0.15 added a mode that stores the key's SHA-256 instead, and since 0.16 that is the only form written or read. A row still keyed by a raw `hlk_` key is never read or deleted; the periodic cleanup drops it once it expires.

So the way from 0.14 or earlier to 0.16 goes through a 0.15.x release. On 0.15.x already, start at step 2, or at step 3 if it runs `hashed`:

1. Deploy 0.15.x. It defaults to `compat` and keeps writing raw keys, so 0.14 pods still running next to it during the rolling update find every row.
2. Once no 0.14 pod is left, set `PUSHWARD_STATE_KEY_MODE=hashed` on 0.15.x.
3. Deploy 0.16 at least 24 h after step 2. With the default `stale_timeout` values no row lives longer than that (check yours if you raised one). It is also safe as soon as `SELECT count(*) FROM relay_state WHERE starts_with(user_key, 'hlk_')` returns 0, which can happen sooner.

Skip the wait and 0.16 starts without whatever the raw rows held: a card or alert group that was in flight at the upgrade is handled as if the relay had never seen it.

Rolling back from 0.16 to 0.15.x needs `PUSHWARD_STATE_KEY_MODE=hashed` on the 0.15.x pods. Without it they fall back to `compat` and write raw keys again, which 0.16 will not read when you roll forward. Never roll back to 0.14: it reads raw keys only, so every row 0.16 wrote is invisible to it.

0.16 no longer reads `state.key_mode` or `PUSHWARD_STATE_KEY_MODE`. A leftover value in the config file or the environment is ignored, and you can drop it whenever.

### Telemetry (OpenTelemetry, optional)

Tracing is fully disabled when `telemetry.endpoint` is empty.

| Env Variable | Config Key | Description | Default |
|---|---|---|---|
| `PUSHWARD_OTEL_ENDPOINT` | `telemetry.endpoint` | OTLP gRPC endpoint. Empty disables tracing entirely. | _(empty)_ |
| `PUSHWARD_OTEL_TLS_CERT_PATH` | `telemetry.tls_cert_path` | Client certificate PEM for mTLS (cert and key both required for mTLS). | _(empty)_ |
| `PUSHWARD_OTEL_TLS_KEY_PATH` | `telemetry.tls_key_path` | Client private key PEM for mTLS. | _(empty)_ |
| `PUSHWARD_OTEL_SAMPLE_RATE` | `telemetry.sample_rate` | Trace sampling rate `0.0`-`1.0`. A value outside that range falls back to `1.0`; an explicit `0` means sample nothing. | `1.0` |

### Provider toggles

All 16 provider blocks default to `enabled: true`. Env toggles exist **only** for `grafana`, `argocd`, `starr`, and `gitea`; every other provider can be disabled via YAML (`enabled: false`).

| Env Variable | Config Key | Description | Default |
|---|---|---|---|
| `PUSHWARD_GRAFANA_ENABLED` | `providers.grafana.enabled` | Enable/disable the Grafana provider. | `true` |
| `PUSHWARD_ARGOCD_ENABLED` | `providers.argocd.enabled` | Enable/disable the ArgoCD provider. | `true` |
| `PUSHWARD_STARR_ENABLED` | `providers.starr.enabled` | Enable/disable Radarr/Sonarr/Prowlarr. | `true` |
| `PUSHWARD_GITEA_ENABLED` | `providers.gitea.enabled` | Enable/disable the Gitea/Forgejo provider. | `true` |
| `PUSHWARD_STARR_MODE` | `providers.starr.mode` | Radarr/Sonarr routing: `activity` (default), `notify`, or `smart`. | `activity` |
| `PUSHWARD_ARGOCD_URL` | `providers.argocd.url` | ArgoCD UI base URL used to build deep links in activities. | _(empty)_ |
| `PUSHWARD_ARGOCD_SYNC_GRACE_PERIOD` | `providers.argocd.sync_grace_period` | Defers activity creation for fast syncs that complete within this window. `PUSHWARD_SYNC_GRACE_PERIOD` is a legacy fallback. | `10s` |

### Universal webhook

The universal route is the only provider that starts disabled. See [Root route](#root-route-post-) for what it does.

| Env Variable | Config Key | Description | Default |
|---|---|---|---|
| `PUSHWARD_UNIVERSAL_ENABLED` | `providers.universal.enabled` | Turn on the universal route. | `false` |
| `PUSHWARD_UNIVERSAL_PRESETS` | `providers.universal.presets` | Map payloads from the services listed under [Presets](#presets) the way their preset says. Off, every payload the route gets is sent as a plain notification. | `true` |
| `PUSHWARD_UNIVERSAL_RANKER` | `providers.universal.ranker` | Let the built-in ranker pick the title, body and link of a plain notification ahead of the heuristic. It only takes over when the weights shipped with the build passed their evaluation gate; otherwise the relay logs that at startup and keeps the heuristic. | `false` |

### Per-provider tuning (YAML only)

Each provider block accepts these keys (defaults vary per provider - see [`config.example.yml`](./config.example.yml)):

| Config Key | Description | Typical default |
|---|---|---|
| `priority` | PushWard activity priority `0`-`10`. | varies (grafana `10` compiled-in but `5` in `config.example.yml`, uptimekuma/gatus `5`, proxmox `4`, argocd `3`, changedetection/backrest `2`, most `1`) |
| `cleanup_delay` | Maps to the activity's ended TTL (how long an ended activity lingers). | `15m` |
| `stale_timeout` | State-store stale TTL. Must be `> 0` for any enabled provider - a non-positive TTL writes rows that are never cleaned up (config load fails). | varies (`24h` / `1h` / `30m`) |
| `end_delay` | Delay before the final `ONGOING` (phase-1) update; `ENDED` then follows `end_display_time` later. Unused by grafana/changedetection. | `5s` |
| `end_display_time` | How long the final completion content shows before `ENDED`. Unused by grafana/changedetection. | `4s` |
| `dismissal_delay` | Maps to `dismissal_ttl`: how long an ended card stays on the Lock Screen, which `cleanup_delay` (deletion) otherwise decides. `0` removes it the moment it ends; `null` drops a shipped default and takes the server's. Rejected outside `0`-`4h`. | `2m` on starr/paperless/unmanic/overseerr. Read by those four only; the rest accept the key and ignore it |

Provider-specific extras: `argocd.url`, `argocd.sync_grace_period`, `starr.mode`, `jellyfin.progress_debounce` (default `10s`), `jellyfin.pause_timeout` (default `5m`).

## Build & run from source

`pushward-relay` lives in a Go workspace (`go.work`) with a shared module. The build path differs depending on where you run it:

```bash
# From the pushward-integrations workspace root (uses go.work)
go build ./relay/cmd/pushward-relay

# From inside the relay/ directory
go build -o pushward-relay ./cmd/pushward-relay

# Run with a config file (from the workspace root)
./pushward-relay -config relay/config.example.yml

# Minimum run with env vars (no config file needed)
PUSHWARD_URL=https://api.pushward.app \
PUSHWARD_DATABASE_DSN='postgres://user:pass@localhost:5432/pushward_relay?sslmode=disable' \
./pushward-relay
```

Flags: `-config` (default `config.yml`) and `-pushward-url` (overrides `PUSHWARD_URL`).

## Endpoints

All webhook routes require an `hlk_` key (Bearer, HTTP Basic password, or the OpsGenie `GenieKey` scheme), enforce a 1 MB body limit, and return `200` with `{"status":"ok"}` on success - `401` if the key is missing, `429` when rate-limited. Requests with a missing or `text/plain` `Content-Type` are normalized to `application/json` so misconfigured senders are still accepted.

The key itself is only checked when the relay calls PushWard on your behalf, so a webhook that carries a bad key answers `401` on the first request that has something to deliver. A `200` whose `status` is not `"ok"` means the payload arrived but could not be acted on in full; the `detail` field says why.

| Method | Path | Description |
|---|---|---|
| POST | `/grafana` | Grafana alert webhooks |
| POST | `/argocd` | ArgoCD sync webhooks |
| POST | `/radarr` | Radarr download/library/health webhooks |
| POST | `/sonarr` | Sonarr download/library/health webhooks |
| POST | `/prowlarr` | Prowlarr indexer grab/health/application-update webhooks |
| POST | `/bazarr` | Bazarr subtitle Apprise notifications (push) |
| POST | `/jellyfin` | Jellyfin webhook-plugin notifications |
| POST | `/paperless` | Paperless-ngx workflow webhooks |
| POST | `/changedetection` | Changedetection.io notifications |
| POST | `/unmanic` | Unmanic Apprise notifications |
| POST | `/proxmox` | Proxmox VE notification webhooks |
| POST | `/overseerr` | Overseerr/Jellyseerr request webhooks |
| POST | `/uptimekuma` | Uptime Kuma monitor webhooks |
| POST | `/gatus` | Gatus health-check alert webhooks |
| POST | `/backrest` | Backrest backup/prune/check/forget webhooks |
| POST | `/gitea` | Gitea Actions workflow_run/workflow_job webhooks |
| POST | `/forgejo` | Forgejo Actions action_run_* webhooks |
| POST | `/komodo` | Komodo Custom-alerter webhooks |
| POST | `/truenas/v2/alerts` | TrueNAS OpsGenie create-alert calls |
| DELETE | `/truenas/v2/alerts/{id}` | TrueNAS OpsGenie close-alert calls |
| POST | `/truenas/ack/v2/alerts` | The same, with `ack=1` turned on by the path (see [TrueNAS](#truenas)) |
| DELETE | `/truenas/ack/v2/alerts/{id}` | The same, and stops the alert's repeats first |
| POST | `/truenas/retract/v2/alerts` | The same as `/truenas/v2/alerts`, with `retract=1` turned on by the path |
| DELETE | `/truenas/retract/v2/alerts/{id}` | The same, and takes the alert's push back instead of sending "Resolved" |
| POST | `/` | Any webhook: handed to the provider that sent it, else to the universal route (see [Root route](#root-route-post-)) |
| GET | `/health` | Liveness - returns `ok` |
| GET | `/ready` | Readiness - `ready`, or `503` once the DB ping has kept failing for 30s |
| GET | `/openapi.json` | Auto-generated OpenAPI 3.1 spec |
| GET | `/docs` | Interactive API docs |
| GET | `/metrics` | Prometheus metrics - served on the **separate** internal listener (`:9090`), not on `:8090` |

## Providers

| Service | Route | Auth | Output | Two-phase end |
|---|---|---|---|---|
| Grafana | `POST /grafana` | Bearer | Push notification | No (fire-and-forget) |
| ArgoCD | `POST /argocd` | Bearer | Live Activity (steps) | Yes |
| Radarr | `POST /radarr` | Basic | Live Activity (steps) + push (health) | Yes |
| Sonarr | `POST /sonarr` | Basic | Live Activity (steps) + push (health) | Yes |
| Prowlarr | `POST /prowlarr` | Basic | Push notification | No (fire-and-forget) |
| Bazarr | `POST /bazarr` | Basic | Push notification | No (fire-and-forget) |
| Jellyfin | `POST /jellyfin` | Bearer | Live Activity + push | Yes |
| Paperless-ngx | `POST /paperless` | Bearer | Live Activity | Yes |
| Changedetection.io | `POST /changedetection` | Bearer | Live Activity (alert) | No (fire-and-forget) |
| Unmanic | `POST /unmanic` | Bearer | Live Activity | Yes |
| Proxmox VE | `POST /proxmox` | Bearer | Live Activity | Yes |
| Overseerr / Jellyseerr | `POST /overseerr` | Bearer | Live Activity (steps) | Yes |
| Uptime Kuma | `POST /uptimekuma` | Bearer | Live Activity (alert) | Yes |
| Gatus | `POST /gatus` | Bearer | Live Activity (alert) | Yes |
| Backrest | `POST /backrest` | Bearer | Live Activity (steps) + push on failure | Yes |
| Gitea | `POST /gitea` | Bearer | Live Activity (steps) | Yes |
| Forgejo | `POST /forgejo` | Bearer | Live Activity (generic) | Yes |
| Komodo | `POST /komodo` | Basic | Live Activity (alert) + push | Yes |
| TrueNAS | `POST /truenas/v2/alerts` · `DELETE /truenas/v2/alerts/{id}` | GenieKey | Live Activity (alert) + push | Yes |

### Authentication

Every route requires the `hlk_` integration key. The relay accepts it two ways (scheme match is case-insensitive):

- **Bearer** (default) - `Authorization: Bearer hlk_...`. Used by Grafana, ArgoCD, Jellyfin, Paperless, Changedetection, Unmanic, Proxmox, Overseerr, Uptime Kuma, Gatus, Backrest, Gitea, Forgejo.
- **HTTP Basic** - the `hlk_` key is the password (username ignored), because the sender only offers Basic Auth or a URL with userinfo. Used by **Radarr, Sonarr, Prowlarr, Bazarr, and Komodo**.
- **GenieKey** - the OpsGenie scheme (`Authorization: GenieKey hlk_...`). Used by **TrueNAS** (its OpsGenie alert service sends the key this way).

### Query parameters

Append query parameters to a webhook URL to override how the relay handles that one request. The relay reads them on every route, and an explicit parameter always wins over the provider's computed value and the static config. Leave them off and behavior is byte-for-byte unchanged. TrueNAS can't send any: it appends `/v2/alerts` to the API URL it is given, so a query string there never arrives as one. It gets `ack=1` and `retract=1` from paths of its own instead (see [TrueNAS](#truenas)).

| Parameter | Values | Effect |
|---|---|---|
| `channels` | comma-separated subset of `activity`, `notification` | Restricts delivery to the listed surfaces. `channels=notification` never creates or updates a Live Activity (each event is delivered as a one-shot notification where the provider has one); `channels=activity` drops every push notification the handler would send (new and resolved) but keeps the Live Activity flow. |
| `priority` | integer `0`-`10` | Overrides the provider's `priority` config for the activity it creates. |
| `level` | `passive` or `0`, `active` or `1`, `time-sensitive` or `2`, `critical` or `3` | Overrides the interruption level of every notification the handler sends. |
| `ack` | `1` or `0` | `1` makes an alert's push repeat until someone taps **Acknowledge** on it, or until `ack_expire` runs out; the resolve stops it. Grafana, Uptime Kuma, Gatus, Komodo and universal-route alerts. See [Acknowledged alerts](#acknowledged-alerts-ack1). |
| `ack_repeat` | seconds, `30`-`3600` (default `300`) | How often the alert repeats. Needs `ack=1`. |
| `ack_expire` | seconds, `60`-`10800` (default `3600`) | How long it keeps repeating if nobody acknowledges it. Needs `ack=1`. |
| `retract` | `1` or `0` | `1` takes a resolved alert's push back off the devices instead of sending "Resolved" over it. See [Retracted alerts](#retracted-alerts-retract1). |
| `template` | `queue` | Draws the card as a queue, one row per job or guest: [Gitea](#gitea) and Proxmox [backups](#proxmox-ve). Other routes ignore it. Needs PushWard 1.34.0 on iOS or 1.8.0 on Android. |
| `widget` | a widget slug: 1-128 letters, digits, `_` or `-`, starting with a letter or digit | Also keeps a status widget with one mark per monitor, endpoint or app: Uptime Kuma, Gatus and ArgoCD. See [Health widget](#health-widget-widgetslug). |

An unknown `channels` value, an out-of-range or non-integer `priority`, an invalid `level`, an `ack` or `retract` that is not `1`/`0`, an `ack_repeat` or `ack_expire` out of range or without `ack=1`, `ack=1` with `level=passive` (a passive push doesn't alert, so there is nothing to repeat), a `template` other than `queue` and a `widget` that is not a valid slug return `400` before the handler runs.

Example: deliver Komodo as notifications only, at priority 8, with a passive interruption level:

```
https://relay.pushward.app/komodo?channels=notification&priority=8&level=passive
```

Note the asymmetry: Live-Activity-only providers (ArgoCD, Proxmox, Gitea/Forgejo, Jellyfin playback) have no one-shot notification to fall back to, so `channels=notification` suppresses their output entirely; notification-only providers (Grafana, Prowlarr, Bazarr) have no Live Activity, so `channels=activity` suppresses theirs.

#### Acknowledged alerts (`ack=1`)

```
https://relay.pushward.app/uptimekuma?ack=1&ack_repeat=60
```

The push for a new alert (Grafana firing, Uptime Kuma DOWN, Gatus TRIGGERED, a Komodo condition, a TrueNAS alert, a universal-route alert card) repeats until someone taps **Acknowledge** on it or `ack_expire` runs out. Repeats don't count against the notification quota, and the server stops after 50 of them. Only that push repeats: resolved notifications, passive ones (a Komodo `OK` event) and every other provider's notifications go out as before, and so does everything with `channels=activity`, which sends no push at all.

Each repeating alert is tagged `relay.<collapse id>`, the collapse id the provider already gives that alert: one per Grafana alert name, Uptime Kuma monitor, Gatus endpoint, Komodo condition or TrueNAS alias, and the card's slug on the universal route. When the alert resolves (nothing left firing in the Grafana group, Uptime Kuma UP, Gatus RESOLVED, Komodo `resolved`, the TrueNAS clear, a universal card ending), the relay cancels that tag first and sends the resolved notification after it, so a late repeat can't land on top of "Resolved". The Grafana tag follows the existing per-alertname collapse: with a contact point that groups by instance or folder, one subgroup resolving cancels the repeats of another that still fires under the same alert name. A Grafana group that changes while it still fires starts repeats again only for an alert that wasn't firing before, so one of its alerts resolving doesn't restart what someone already acknowledged. The tag is rebuilt from the resolve webhook alone, so a relay restart between the two changes nothing; the resolve has to carry `ack=1` as well, which it does when the service posts both to the same URL. The cancel waits at most 5 seconds and a failure is only logged: the resolved notification still goes out. Komodo one-shot events (build failed, container stopped, ...) never resolve, so they repeat until acknowledged or expired. With `ack=1` they are keyed on their condition (target and alert type, and a Custom alert's source) rather than on each event, so a crash loop's next event replaces the receipt of the one before instead of taking another of the 25.

The server allows 25 repeating alerts per account at a time, shared with everything else that sends acknowledged notifications with your keys (the CLI, MCP server, Home Assistant integration, Grafana plugin). When it refuses the acknowledge for that or any other reason of its own (acknowledged alerts switched off on the server, an acknowledge field it rejects), the relay sends the same notification once more without it, so the alert still arrives, only without repeats; `pushward_relay_ack_fallback_total{provider,reason}` counts these. A `401`, `403`, `429` or server error is not retried this way. Two known gaps: a repeat already on its way when the cancel runs can still arrive once, and a key only cancels what it sent itself, so after moving a service to a new `hlk_` key the alerts still repeating from the old one run until they are acknowledged, expire, or the old key is revoked.

#### Retracted alerts (`retract=1`)

```
https://relay.pushward.app/gatus?retract=1
```

A resolve normally sends a passive "Resolved" push under the alert's collapse id. It replaces the alert on the lock screen and then sits there until someone clears it. With `retract=1` the relay asks the server to take the alert's push back off the devices instead (`POST /notifications/retract`) and sends no "Resolved". It does that only where the alert's push may still be up: an alert the relay still tracks, a push it recorded sending, or an event that only follows one (a restored health check, a resolved issue):

| Provider | Taken back | On |
|---|---|---|
| Grafana | the alert name's push | nothing left firing under the alert name |
| Uptime Kuma, Gatus, Komodo | the monitor's, endpoint's or condition's push | UP, RESOLVED, `resolved` |
| TrueNAS | the alert's push | the clear, on `/truenas/retract` |
| universal route | an alert card's push, when the preset keys it on a correlation value | the card ending |
| Radarr, Sonarr, Prowlarr | that health check's push | `HealthRestored` |
| Overseerr | the issue report or reopen | `ISSUE_RESOLVED` |
| Radarr, Sonarr | a download's manual-interaction push | the `Download` (import) of the same download |
| Backrest | a failure push | the next success of the same plan, repo and operation |

It is best effort. The retract reaches the iPhone, iPad and Mac apps from 1.20 and the Android app, but never an Apple Watch or an app that was force-quit, and the server allows 10 a minute per key and per account. When it fails, times out (5 seconds) or reaches no device, the relay sends the "Resolved" as it would without `retract=1`, so the alert is still replaced. Otherwise it sends only the retract, which is a delayed silent push and would take a "Resolved" sent after it down with the alert. The one case where both go out is a retract the server took but whose answer did not arrive within the 5 seconds: the relay can't tell that from a failure, sends the "Resolved", and the retract may land after it and take it down too, which is what `retract=1` asked for anyway. A retry after a dropped connection can also send the same retract twice; that is harmless.

For the same reason a retract can take down a new alert. A locked iPhone or a dozing Android phone can hold a silent push back for a while, so when an alert resolves and fires again before the retract has landed, as a flapping monitor does, or another Grafana group of the alert name starts firing just then, the new alert's push goes with the old one and its inbox entry is marked read. Leave `retract` off for checks that flap.

A retract reaches the whole account (with an organization key scoped by groups or tags, every device of its audience), not only the key that sent the alert: every notification under that collapse id goes, whichever key or app sent it. So collapse ids need to be unique per account, and several are built from names or numbers that two instances of one service can share: Grafana's alert name, Uptime Kuma's monitor id, Gatus's endpoint group and name, the health check type for Radarr, Sonarr and Prowlarr, and Backrest's plan and repo. Two Grafana instances that both have a `DiskFull` alert, two Uptime Kuma servers that both have monitor 1, or a `radarr` and a `radarr-4k` posting to one account share those ids, and a resolve on one takes back the other's alert too. Give each such instance its own account, or leave `retract` off for them.

Grafana has one collapse id per alert name, and a notification policy that groups by more than the alert name (by instance, or the default `grafana_folder, alertname` with two rules of one name in two folders) splits a name into groups whose pushes replace each other on the device. With `retract=1` the relay records what each group (Grafana's `groupKey`) reported firing, and a group takes the push back only when it resolves and no other group of the name is recorded firing. Whenever that is not sure, the group sends its "Resolved", as it would without `retract=1`: when another group still fires, when two groups resolve at the same moment (each still sees the other), and for a name the relay also tracked without `retract=1` or before 0.19.1, until that older record expires 24 hours after its last change. A group's record also lasts 24 hours from its last webhook, so keep the policy's repeat interval below that (Grafana's default is 4 hours). To have each alert name's push taken back as soon as it clears, group its policy by `alertname` alone.

Backrest sends no push for a success under the default channels, so a failure push stays up after the next good run. With `retract=1` on the hook that delivers failures, the relay records the failure push for 7 days. Snapshot, prune, check and forget on one plan and repo push under one collapse id, so one operation's failure replaces another's on the device, and the record keeps the operation whose failure is showing. The next success of that operation takes it back, whatever URL the success arrives on; a success of another operation leaves it up. The plan and repo's any-error alert has an id of its own, and a success of any operation takes it back, so a check that passes also clears an any-error alert raised by a failed snapshot. Under `channels=notification` a success push goes out under the plan and repo's id and replaces whichever operation's failure shows there, which is then not retracted and no longer recorded; the any-error alert still is retracted. A retract that fails or reaches no device keeps the record, and the next success tries again. Once a retract has reached a device, the plan and repo's later pushes move to a new collapse id (`backrest-<hash>-1`, then `-2`, and the same for the any-error alert), so a failure right after the success, such as a forget that runs after the backup, can't be taken down by the retract still on its way. A retract the server took but whose answer did not arrive within the 5 seconds counts as one that failed, as on the other providers: the id stays, and a failure right after it can still be taken down. The activity keeps its slug. On a device the retract did not reach (an Apple Watch, an app before 1.20) the old push stays next to the new one.

Grafana pushes sent with `retract=1` leave `alertname` out of their metadata, and none of the notifications without a push described under [Grafana](#grafana) go out. The apps keep a retracted push in their history with its firing text, and no resolved push follows it, so with the name in it they would count that alert as firing for good. Without it they list the Grafana source as plain notifications in its `grafana` thread, newest first and titled with the alert name, with no Firing or Resolved marks and no Firing count. Notifications that carried the name before stay as they are: the source shows alerts again only while its newest notification names one, from a contact point without `retract=1` or the Grafana plugin with **Retract on resolve** off, and then the pushes taken back under `retract=1` count as firing until they are deleted in the app.

A Radarr or Sonarr manual-interaction push sent with `retract=1` is recorded the same way, and the import of that download takes it back. There is only one try: when that retract fails or reaches no device the push stays up, the record is dropped, and the relay logs a warning.

With `ack=1` as well, the resolve still cancels the repeats first.

#### Health widget (`widget=<slug>`)

```
https://relay.pushward.app/uptimekuma?widget=health
```

The relay also keeps a `status` widget under that slug, with one mark per monitor, endpoint or app at the severity of its last event. Cards and notifications go out as before, and `channels` doesn't hold the widget back. Marks are listed worst first (alphabetical within a severity) and only the first 20 are drawn, the server's cap, so down checks always get a mark before healthy ones do. With more than 20 down, the rest have no mark but still count in the label and severity. The widget's label counts the healthy ones ("7 of 9 OK", info counts as healthy), its severity is the worst mark's, and its subtitle names the checks that are down.

| Provider | critical | warning | info | success |
|---|---|---|---|---|
| Uptime Kuma | DOWN | PENDING | | UP |
| Gatus | TRIGGERED | | | RESOLVED |
| ArgoCD | `sync-failed` | `health-degraded` | `sync-running` | `sync-succeeded`, `deployed` |

Point several services at one slug and they share the widget, which is then named "Health"; fed by one service it carries that service's name. They must all post with the same integration key: the relay keeps the marks per key, but the widget is one per account, so a service on another key overwrites the widget with only its own checks, and a monitor that is down under the first key loses its mark until that key posts again. Rolling the key starts the marks over the same way: the first webhook under the new key leaves only its own check, and the rest come back with their next event (as after deleting the widget, below). Two Uptime Kuma instances need a slug each: monitor ids repeat across instances, so monitor 1 of one would overwrite monitor 1 of the other. The marks need PushWard 1.34.0 on iOS or 1.8.0 on Android. Older apps draw a plain status widget: label, severity and subtitle, no marks.

A check appears after its first webhook. These services post on a change, so the widget fills in over time, and Gatus posts an endpoint only when it alerts, so one that never failed isn't there. A check drops off 30 days after its last webhook, and one widget keeps at most 100; past that the healthy one heard from longest ago goes. The widget has no `stale_after` on purpose: a healthy fleet sends nothing for days and would read as stale.

A monitor deleted while it was down (or an endpoint renamed while it alerted) never sends the event that clears its mark. Delete the widget in the app to start over: the next webhook creates it again with that check and any others heard in the minute before it, and the rest come back with their next event.

The key needs the `widgets` scope, which integration keys don't have by default. Without it the server answers `403`; the relay logs that and carries on, the webhook still succeeds and the cards are unaffected. A widget write that fails for any other reason is logged and dropped the same way, after at most 5 seconds. Neither counts against the key's circuit breaker: a refusal is a `4xx`, and a server error is retried until those 5 seconds run out, which the breaker doesn't count as a fault.

### Root route: `POST /`

Any of the services below can also post to the relay's root, `https://relay.pushward.app/`, instead of its own path. The relay looks at the headers and the top level of the JSON body, and a payload it recognises is handled exactly as if it had been posted to that provider's route: same auth, rate limits, query parameters, response, and the provider's `enabled` flag. When a service lets you set the path, use its own route anyway; detection is deliberately conservative.

| Route | Recognised by |
|---|---|
| `/radarr`, `/sonarr`, `/prowlarr` | a `User-Agent` starting `Radarr/`, `Sonarr/` or `Prowlarr/`, and a string `eventType` |
| `/gitea` | an `X-Gitea-Event` or `X-Forgejo-Event` header, and a `workflow_run` or `workflow_job` object |
| `/forgejo` | an `X-Forgejo-Event` header and a `run` object |
| `/grafana` | an `alerts` array and a `groupKey`, plus `"version": "1"` or a numeric `orgId` (Alertmanager's own `"version": "4"` is not Grafana) |
| `/argocd` | a non-empty `app`, and `event` one of `sync-running`, `sync-succeeded`, `deployed`, `sync-failed`, `health-degraded` |
| `/backrest` | an `event` like `CONDITION_SNAPSHOT_START` |
| `/changedetection` | `diff_url`, plus `url` or `preview_url` |
| `/gatus` | `endpoint_name`, and `status` `TRIGGERED` or `RESOLVED` |
| `/jellyfin` | `NotificationType`, plus `ServerId`, `ServerName` or `ServerVersion` |
| `/komodo` | a numeric `ts`, a boolean `resolved`, `level` `OK`/`WARNING`/`CRITICAL`, a `target` object, and a `data` object with a `type` |
| `/overseerr` | `notification_type` `MEDIA_*`, `ISSUE_*` or `TEST_NOTIFICATION`, plus `subject` |
| `/paperless` | `event` `added` or `updated` with a numeric `doc_id`, or `consumption_started` with a `filename` |
| `/proxmox` | `type`, `title`, `message`, `severity` and `hostname`, with a Proxmox severity and notification type |
| `/uptimekuma` | `msg`, with `heartbeat` (numeric `status`) and `monitor` objects, or both `null` (the test notification) |
| `/bazarr`, `/unmanic` | Apprise's JSON (`version`, `title`, `message`, `type`) with a title starting `Bazarr` or `Unmanic` |

TrueNAS is never detected: the OpsGenie protocol it speaks isn't TrueNAS's alone, so keep its API URL at `/truenas`. Gitea and Forgejo events other than Actions runs are not either, and neither are Lidarr, Readarr or Whisparr. A request with `X-GitHub-Event` (and no Gitea headers), `X-Gitlab-Event`, `X-Event-Key` (Bitbucket) or `Sentry-Hook-Resource` skips the body checks altogether.

Anything the relay doesn't recognise goes to the universal route, and so does a recognised payload whose provider is disabled. A payload from a service with a preset (see [Presets](#presets)) is mapped the way the preset says, which can open and end a Live Activity. Any other JSON is sent as one notification: the relay picks the fields that read most like a title, a body and a link. When the payload has no title of its own the source is the title, and when it has no body the body lists up to four of its most readable fields, with ids, times and links left out and anything that looks secret masked. No mapping is stored and nothing asks you to confirm anything; only a preset's open card keeps state until it ends. The universal route is off by default (`providers.universal.enabled`, `PUSHWARD_UNIVERSAL_ENABLED`), and while it is off those requests get the `404` that `POST /` has always returned. Add `?source=` (lowercase letters, digits and `-`, up to 32) to name the sender: its notifications get their own thread, it titles a payload that has none, and a few presets only apply when it names their service:

```
https://relay.pushward.app/?source=alertmanager
```

`channels`, `priority`, `level`, `ack`, `ack_repeat`, `ack_expire` and `retract` pass through to whichever route handles the request.

The relay reads the body for detection only when the request carries an `hlk_` key and a JSON `Content-Type`, declares no `Content-Length` of 1 MB or more, and comes from an IP that is still under its rate limit. A missing or `text/plain` `Content-Type` counts as JSON, because it is rewritten to `application/json` before this check. A chunked body declares no length, so it is read up to 1 MB and passed on undetected if it gets that far. A request that fails any of these goes to the universal route, which answers `401` for a missing key, `413` for a body over the limit and `429` over the rate limit; with the universal route off, it gets `404`. `pushward_relay_root_dispatch_total{route,via}` counts where requests to `/` went and why: `header` or `body` for a detected sender, `disabled`, `veto`, `none`, or `skipped` for one whose body was not inspected.

#### Presets

A preset is a fixed mapping for one documented payload of a service: which field is the title, the body and the link, which value keys one alert or run, and what each status and severity value means. The relay picks one by the fields a payload has, never by its values, so every event of a kind arrives the same way. An alert preset opens an alert card that resolves when the alert clears; a progress preset opens a card for a CI run or deploy that ends as "Done", or in red when the run failed. The presets live in `internal/universal/presets/data/`, each with a link to the vendor page it was written from.

A request whose headers name a sender with no route here (the Lidarr, Readarr and Whisparr `User-Agent`, `X-GitHub-Event`, `X-Gitlab-Event`, `X-Event-Key`, `Sentry-Hook-Resource`, and Gitea and Forgejo events other than Actions runs) gets that name as its `?source=` unless it set one, so the presets that need a source apply to it too.

| Service | Presets | Live Activity |
|---|---|---|
| Amazon SNS | `aws-sns` | - |
| Atlassian Statuspage | `statuspage-component`, `statuspage-incident` | `statuspage-component` alert, `statuspage-incident` alert |
| Azure Monitor | `azure-monitor` | `azure-monitor` alert |
| Better Stack | `betterstack-incident` (needs `?source=betterstack`) | - |
| Bitbucket Cloud | `bitbucket-commit-status`, `bitbucket-pullrequest`, `bitbucket-push` | - |
| Buildkite | `buildkite-build` | `buildkite-build` progress |
| CircleCI | `circleci-job`, `circleci-workflow` | - |
| Docker Hub | `dockerhub-push` | - |
| Drone | `drone-build` | `drone-build` progress |
| Flux | `flux-event` | - |
| GitHub | `github-check-run`, `github-issues`, `github-pull-request`, `github-push`, `github-release`, `github-workflow-run` | `github-check-run` progress, `github-workflow-run` progress |
| GitLab | `gitlab-deployment`, `gitlab-issue`, `gitlab-merge-request`, `gitlab-pipeline`, `gitlab-push` | `gitlab-deployment` progress, `gitlab-pipeline` progress |
| Google Cloud Monitoring | `gcp-monitoring` | `gcp-monitoring` alert |
| Grafana OnCall | `grafana-oncall` | `grafana-oncall` alert |
| Graylog | `graylog` | - |
| Harbor | `harbor-artifact`, `harbor-cloudevents` | - |
| Honeybadger | `honeybadger-check-in`, `honeybadger-fault`, `honeybadger-uptime` | `honeybadger-check-in` alert, `honeybadger-fault` alert, `honeybadger-uptime` alert |
| Jenkins Notification plugin | `jenkins-notification` | `jenkins-notification` progress |
| Jira | `jira-issue` | - |
| Jira Service Management alerts | `opsgenie` | `opsgenie` alert |
| Lidarr | `lidarr-download-failure`, `lidarr-download`, `lidarr-grab`, `lidarr-health` (needs `?source=lidarr`), `lidarr-import-failure` | `lidarr-health` alert |
| Netdata | `netdata-alert`, `netdata-reachability` (needs `?source=netdata`) | - |
| Netlify | `netlify-deploy` | `netlify-deploy` progress |
| New Relic | `newrelic-classic` (needs `?source=newrelic`) | `newrelic-classic` alert |
| Nextcloud | `nextcloud-form`, `nextcloud-mail`, `nextcloud-node-pair`, `nextcloud-node` | - |
| Opsgenie | `opsgenie` | `opsgenie` alert |
| PagerDuty | `pagerduty-incident` | `pagerduty-incident` alert |
| Pingdom | `pingdom` | `pingdom` alert |
| Prometheus Alertmanager | `alertmanager` | `alertmanager` alert |
| Readarr | `readarr-download`, `readarr-grab`, `readarr-health` (needs `?source=readarr`) | - |
| Rollbar | `rollbar-item` | `rollbar-item` alert |
| Semaphore | `semaphore-pipeline` | - |
| Sentry | `sentry-event-alert`, `sentry-issue`, `sentry-legacy-webhook`, `sentry-metric-alert` | `sentry-issue` alert, `sentry-metric-alert` alert |
| updown.io | `updown` | - |
| Watchtower | `watchtower` (needs `?source=watchtower`) | - |
| Whisparr | `whisparr-download` (needs `?source=whisparr`), `whisparr-grab` (needs `?source=whisparr`), `whisparr-health` (needs `?source=whisparr`), `whisparr-v3-download`, `whisparr-v3-grab` | `whisparr-health` alert |

For GitHub, subscribe to workflow runs rather than check runs: a check run opens one card per job. Jenkins's default "all" events end a build twice (COMPLETED and FINALIZED); the second is dropped while the card is ending. A preset table can mark a value as `update`: it changes an open card (an Opsgenie note, a Honeybadger comment) and never opens one.

Jira Service Management alerts arrive in the Opsgenie format. Add a Webhook integration under Operations (Premium or Enterprise only), set the URL to `https://relay.pushward.app/?source=jsm`, add the header `Authorization: Bearer hlk_...`, and **Turn on integration**. Post the created, acknowledged, closed and deleted actions: a card ends only on Close or Delete. Leave escalations and custom actions out, because an escalation carries none of the alert's fields and arrives as a separate notification, and a custom action can reopen a closed card. **Add alert description to payload** only covers Create, so the description shows when the alert opens and later events show the action name.

Tickets need a Jira Automation rule, since a Jira admin webhook can't set an `Authorization` header and the relay would answer `401`. Use a **Send web request** action: POST to `https://relay.pushward.app/?source=jira`, body **Work item data (Jira format)**, and the `Authorization` header marked Hidden. Every run of the rule is one notification with the ticket's summary and status, so trigger it on created and transitioned rather than every edit. No link on it: the only URL at a fixed path is a REST API one.

Set `PUSHWARD_UNIVERSAL_PRESETS=false` to send every payload as a plain notification instead.

---

### Grafana

Receives Grafana alert webhooks. Groups alerts by `alertname` into one push notification per group.

| | |
|---|---|
| Route | `POST /grafana` · Auth Bearer |
| CollapseID | `grafana-<sha256(alertname)[:12]>` (first 6 bytes = 12 hex chars) |

**Events:** `firing` -> active push, `resolved` -> passive push (notification `Level`). Fire-and-forget (no two-phase end). Severity is recorded only in the notification metadata - no color or icon mapping is applied.

A push about one alert carries its `alertname`, `severity`, `instance`, `job`, `job_name`, `namespace`, `cluster`, `pod`, `container` and `service` labels, its fingerprint, annotations, start time, silence and rule links and values as metadata (no `alertname` under `retract=1`, see [Retracted alerts](#retracted-alerts-retract1)). The PushWard apps list a Grafana source by alert name: for each instance of an alert they keep its newest notification and show it as Firing, or Resolved when the body starts with `Resolved · `, and the Firing count adds up the ones still firing. The instance is the first of `instance`, `pod`, `job`, `job_name`, `container`, `service` and `namespace` that is set, else the fingerprint. A push about one alert names its own instance, so its resolved push replaces it in the apps.

A push about several alerts of one name (a group) names one of them: a firing one while any fires, else a resolved one, and of those, where it can, one the apps already show as Firing, so the push replaces it. Any other instance the apps show as Firing that resolves inside the group gets a resolved notification of its own, sent without a push: it lands in the app's list, but no device alerts. While an alert fires on several instances the apps count it once or a few times, not once per instance, and once every instance has resolved they count none.

A notification policy that groups by a label other than the instance splits an alert name into groups that fire on the same instance: alerts on `instance=nas-01` for `mountpoint=/` and `mountpoint=/data`, grouped by `mountpoint`, are two groups, and the apps file both under `nas-01`. The relay keeps a record per group (Grafana's `groupKey`) of the alerts it lists firing and of the notifications it filed, by instance, and reads every group's record. An instance gets its resolved notification only once nothing fires there in any group, a resolved push names an instance where nothing fires elsewhere when the group has one, and when a group's resolved push lands on an instance where another group still fires, it is followed by a notification without a push that shows the instance as Firing again (the alert name as title, the alert name and instance as body). A group that fires on an instance copies into its own record the notification the apps show there as Firing, whichever group filed it, so its repeats keep that notification known after the group that filed it has gone quiet and its record expired. An alert a policy change moved into another group is known there by its fingerprint, so its resolve in the new group clears it.

These notifications without a push, at most 32 per alert name and webhook, each count against your notification quota like any other notification. They go out after every push of the webhook, and only for an alert name whose push went through, so when your quota runs out the pushes are sent ahead of them. Once one is refused or fails, the webhook sends none of the rest, which would fail the same way, and none goes out later than 20 seconds after the webhook arrived, so Grafana gets its answer within the relay's 30-second write timeout even when one runs into retries.

A group's record lasts until 24 hours (`stale_timeout`) after that group's last webhook, Grafana's repeats included, so keep the policy's repeat interval below that (Grafana's default is 4 hours). Once nothing fires in a group its record is dropped, or keeps only what another group's record still needs. A record holds up to 256 instances, 256 firing alerts and 256 resolved ones that an older record of another group still lists: the instances the apps show as Firing first, then those where the group lists alerts firing. There is a record for each group of the alert name that has alerts firing or holds what another group's record needs, up to 64 per alert name, and every webhook reads them, up to three times when it resolves something, so a policy that puts each alert in a group of its own (grouped by `...` or by instance) has each webhook read one record per firing alert of its name, 64 at most. A group that posts while its alert name already has 64 records gets none. Its pushes still go out as usual, but it sends no notifications without a push and leaves the other groups nothing to read. A group of one alert, which is what policies with that many groups mostly make, still has its resolved push replace its firing one in the apps. Otherwise the count can be off both ways: an instance that resolves inside a group of several alerts past the 64 stays counted as firing when the group's push named another instance, and an instance where one group still fires shows as Resolved after another group's resolved push or notification lands there, when either group is past the 64, until the firing group's next push. The relay logs a warning, once per webhook, when an alert name's records are full; groups that post their first webhook at the same moment can leave a name a few records over, and a webhook then reads 64 of them and logs the same warning. An instance can still be counted as firing after it resolved when no record knows of its notification any more (no group firing there posted for 24 hours) or the record was full, when more than 32 notifications without a push would go out for one alert name in one webhook, when one is refused (over the quota), fails or comes after one that did, since Grafana lists a resolved alert only once and nothing sends it again, or when the relay never gets the resolve (as when a policy change routes the alert to another contact point). The reverse, an instance shown as Resolved while an alert of another group still fires there, happens when that group's record was full or the notification that shows it as Firing again is refused, fails, comes after one that did or would be past the 32, and lasts until that group's next push. Groups that post at the same moment each write their own record, so neither overwrites the other. A group that changes an instance while another group changes it reads the other's record again after its push and after its notifications without a push, and sends one correction when they no longer match; three changes to one instance within that moment can still leave it counted wrong until its next notification. The relay logs a warning when a record is full, when it skips notifications past the 32 (saying whether that leaves instances counted as firing or as resolved) and when one fails, followed by how many it then left unsent and how many of those leave instances counted as firing or as resolved.

A group's push sent before the relay named an instance in it is filed in the apps under the `job`, `job_name` or `namespace` all its alerts shared, and the next change Grafana posts for that group sends a resolved notification under that key, unless another group of the alert name posted a change first. When they shared none of the three, when another group came first, or when the group had gone more than 24 hours (`stale_timeout`) without a change by the time the updated relay got its next webhook (Grafana's repeats do not extend what the relay keeps of that push), that push counts as firing until it is deleted in the app. Grafana does not list again the alerts that push reported resolved, so the key comes from the alerts it still lists, and if those had another `job` than the resolved ones, the old push stays counted the same way.

**Setup:** In Grafana, go to **Alerts & IRM > Alerting > Notification configuration** and open the **Contact points** tab. Add a contact point with integration type **Webhook**. Set the URL to `https://relay.pushward.app/grafana`. Under *Optional settings*, set the Authorization header scheme to `Bearer` and credentials to your `hlk_` key. Adding a `severity` label (`critical`/`warning`/`info`) to alert rules records the severity in the notification metadata.

### ArgoCD

Receives ArgoCD sync webhooks via argocd-notifications. Maps sync progress to a 3-step pipeline.

| | |
|---|---|
| Route | `POST /argocd` · Template `steps` · Auth Bearer |
| Slug | `argocd-<sanitized-app-name>` |

**Events:** `sync-running` -> Step 1/3 Syncing, `sync-succeeded` -> Step 2/3 Rolling out, `deployed` -> Step 3/3 Deployed, `sync-failed` -> Sync Failed, `health-degraded` -> Degraded (transient warning during rollout).

`?widget=<slug>` keeps a mark per app on a [health widget](#health-widget-widgetslug), even for a sync the grace period hides.

**Grace period:** `sync_grace_period` (default `10s`) defers activity creation for fast syncs that complete before the window expires, suppressing no-op notifications. The timer lives in the pod that got `sync-running`. If that pod goes away, the replica that gets the next event creates the activity right away when the window ended more than 5 s ago, and otherwise keeps a timer of its own.

**Setup:** Configure `argocd-notifications-cm` with a webhook service pointing to `POST /argocd`, Go-templated bodies per event, and trigger expressions. Store the `hlk_` key in `argocd-notifications-secret` and reference it as `$KEY_NAME` in the `Authorization: Bearer` header. Use `oncePer: app.status.operationState.startedAt` so every sync fires all events. See the [ArgoCD webhook docs](https://argo-cd.readthedocs.io/en/stable/operator-manual/notifications/services/webhook/). The webhook body needs only: `{"app":"...","event":"...","revision":"...","repo_url":"..."}`. Set `providers.argocd.url` to build deep links.

### Radarr / Sonarr

Receives Radarr and Sonarr webhooks. Tracks the download lifecycle from grab to import.

| | |
|---|---|
| Route | `POST /radarr` / `POST /sonarr` · Template `steps` (downloads) · Auth Basic |
| Slug | `radarr-movie-<tmdbId>` / `sonarr-series-<tvdbId>[-e-<episodeIds>]` (falls back to `<provider>-<downloadId>` when no TMDB/TVDB id is present, which lets retries of the same media collapse into one activity) |
| Thread (push) | `media-movie-<tmdbId>` / `media-tv-<tvdbId>` for every push about a movie or series, with `media_title` / `series_title` metadata and the poster (`radarr` / `sonarr` when the id is missing); `<app>-health` for health; `radarr` / `sonarr` for application updates |

Live Activity events (downloads):

| Event | State | Icon | Color |
|---|---|---|---|
| `Grab` | Grabbed | `arrow.down.circle` | blue |
| `ManualInteractionRequired` | Needs attention | `exclamationmark.triangle.fill` | orange |
| `Download` | Imported / Upgraded | `checkmark.circle.fill` | green |
| `Test` | provider-specific test activity | varies | varies |

Push notification events (no Live Activity, no template):

| Event | Notification |
|---|---|
| `Health` | Warning / Critical · (health message) |
| `HealthRestored` | Resolved · (health message) |

`ManualInteractionRequired` also sends a push, card or no card. When the payload names the movie or series with its TMDB / TVDB id it goes on that media's thread with its title metadata and poster, next to the download's `Grab` and `Download`: subtitle `Inception (2010)` or `Breaking Bad - S02E05 · HDTV-1080p`, body `Import needs attention · <reason>` (the reason from `downloadStatusMessages`), and the release name on the next line unless the reason already contains it. The push cuts the reason to 500 characters and the release name to 200. An unmatched download, or media without that id, gets the release name as subtitle and the reason as body, on the `radarr` / `sonarr` thread. A tracked card turns to `Needs attention` with the reason as its subtitle, cut to 100 characters. Without a reason the push reads `Import requires manual interaction` and the card keeps the movie or episode line.

Each health check type gets its own collapse id, `<app>-health-<type>` (`radarr-health-indexerstatuscheck`), so a fix of one issue no longer hides another one that is still live, and `HealthRestored` goes out under the same id and replaces that issue's alert. A `ManualInteractionRequired` push gets one id per download (`<app>-manual-interaction-<hash of downloadId>`), so a second title no longer replaces the first. With `?retract=1` a restored check and an imported download take the push back instead (see [Retracted alerts](#retracted-alerts-retract1)).

In the default `activity` mode, `Grab` and `Download` also write a notification record (not pushed) alongside the Live Activity; in `notify`/`smart` mode they are delivered as standalone push notifications instead.

When the account is at its Live Activity limit, `Grab` and `Download` still write that notification and answer `200` with `{"status":"ignored_activity","detail":"activity limit reached"}`, so a large import does not show up as failed webhooks. With `?channels=activity` the card is the only delivery, and the limit answers `409`.

Routing is governed by `starr.mode`: `activity` (default, all events -> Live Activity), `notify` (all -> push), or `smart` (handler decides per event).

**Setup:** In Radarr/Sonarr, go to **Settings > Connect > + > Webhook**. Set the URL to `https://relay.pushward.app/radarr` (or `/sonarr`). Leave Username as any value, set Password to your `hlk_` key (Basic Auth). Enable triggers: On Grab, On Import, On Health Issue, On Health Restored. Click Test, then Save.

### Prowlarr

Receives Prowlarr webhooks. All events are **push notifications**: indexer grabs are grouped into a thread derived from the parsed release base title (Prowlarr payloads carry no TMDB/TVDB id), and health and application-update events are sent as standalone pushes.

| | |
|---|---|
| Route | `POST /prowlarr` · Auth Basic |
| Thread | `prowlarr-<release-base-title>` (grabs) |

**Events:** `Grab` -> push notification with indexer, size, and categories · `Health` / `HealthRestored` · `ApplicationUpdate` · `Test`.

Health pushes use the same per-type collapse ids as Radarr and Sonarr, `prowlarr-health-<type>`, and `HealthRestored` replaces its own type's alert (or takes it back with `?retract=1`).

**Setup:** In Prowlarr, go to **Settings > Connect > + > Webhook**. Set the URL to `https://relay.pushward.app/prowlarr`, leave Username as any value, set Password to your `hlk_` key (Basic Auth). Enable the triggers you want (On Grab, On Health Issue, etc.), then Test and Save.

### Bazarr

Receives Bazarr subtitle download notifications via Apprise. Sends a **push notification** (not a Live Activity) with the media title, language, and match score.

| | |
|---|---|
| Route | `POST /bazarr` · Auth Basic |
| CollapseID | `bazarr-<sha256(media)[:8]>` |
| Thread | `bazarr-<media title>`, with the media title as `media_title` metadata so the apps head the group with it |

| Action | Title | Subtitle | Body |
|---|---|---|---|
| `downloaded` | Downloaded · language | media title | media title · Downloaded · language · score% |
| `upgraded` | Upgraded · language | media title | media title · Upgraded · language · score% |
| `manually downloaded` | Downloaded · language | media title | media title · Downloaded · language · score% |

**Setup:** In Bazarr, go to **Settings > Notifications**. Add a provider with this URL (the `hlk_` key is the Basic Auth password; the username can be anything):

```
jsons://user:hlk_YOUR_KEY@relay.pushward.app/bazarr
```

Enable subtitle download events, then Test and Save.

### Jellyfin

Receives Jellyfin webhook-plugin notifications. Tracks playback, library additions, scheduled tasks, and auth failures.

| | |
|---|---|
| Route | `POST /jellyfin` · Template `generic` (playback) · Auth Bearer |
| Slug (Live Activity) | `jellyfin-<hash>` (playback) |
| CollapseID (push) | `jellyfin-item-<itemId>`, `jellyfin-task-<taskName>`, `jellyfin-auth` |

Live Activity events (playback, `generic` template):

| Event | State | Icon | Color |
|---|---|---|---|
| `PlaybackStart` | Playing on (device) | `play.circle.fill` | blue |
| `PlaybackProgress` | Playing / Paused on (device) | `play.circle.fill` / `pause.circle.fill` | blue |
| `PlaybackStop` | Watched on (device) | `checkmark.circle.fill` | green |

Push notification events (no Live Activity, no template):

| Event | Notification |
|---|---|
| `ItemAdded` | Added · (media) |
| `ScheduledTaskStarted` | Started · (task) |
| `ScheduledTaskCompleted` | Complete · (task) / Failed · (task) |
| `AuthenticationFailure` | Failed login: (user) from (IP) |

`GenericUpdateNotification` triggers a provider-specific test activity.

**Debounce:** `PlaybackProgress` updates within `progress_debounce` (default `10s`) are skipped; play/pause state changes bypass the debounce. After `pause_timeout` (default `5m`) of being paused with no progress change, the activity auto-ends.

**Setup:** Install the [Webhook plugin](https://github.com/jellyfin/jellyfin-plugin-webhook). Go to **Dashboard > Plugins > Webhook**, add a Generic destination with URL `https://relay.pushward.app/jellyfin`. Under *Add Request Header*, set Key `Authorization` and Value `Bearer hlk_...`. Select notification types: Playback Start/Progress/Stop, Item Added, Task Started/Completed, Authentication Failure.

### Paperless-ngx

Receives document consumption webhooks. The JSON body is built from a Jinja2 template in the Paperless Workflows UI.

| | |
|---|---|
| Route | `POST /paperless` · Template `generic` · Auth Bearer |
| Slug | `paperless-<doc_id>` (added/updated), `paperless-<sha256(filename)[:8]>` (consumption_started) |

| Event | State | Icon | Color |
|---|---|---|---|
| `added` | Processed | `doc.text.fill` | green |
| `updated` | Updated | `doc.text.fill` | green |
| `consumption_started` | Processing... | `arrow.triangle.2.circlepath` | blue |

**Setup:** In Paperless-ngx, go to **Settings > Workflows** and create a workflow per event type. Action **Webhook**, URL `https://relay.pushward.app/paperless`, encoding JSON, body type Text, header `Authorization: Bearer hlk_...`.

Body template for **Document Added** (reuse for Updated with `"event":"updated"`):

```
{"event":"added","doc_id":{{doc_id}},"title":{{doc_title|tojson}},"correspondent":{{correspondent|tojson}},"document_type":{{document_type|tojson}},"doc_url":{{doc_url|tojson}},"filename":{{original_filename|tojson}}}
```

Body template for **Consumption Started** (only `original_filename` is available at this stage):

```
{"event":"consumption_started","filename":{{original_filename|tojson}}}
```

### Changedetection.io

Receives page-change notifications. The JSON body is a custom Jinja2 template in Changedetection's notification settings.

| | |
|---|---|
| Route | `POST /changedetection` · Template `alert` · Auth Bearer |
| Slug | `cd-<sha256(url)[:8]>` |

**Events:** single event - page changed. Creates a fire-and-forget alert (ONGOING + immediate ENDED). Icon `eye.fill`, color `#FF9500`, links `diff_url` and `preview_url`.

**Setup:** Set the notification URL to:

```
posts://relay.pushward.app/changedetection?+Authorization=Bearer+hlk_YOUR_KEY
```

Set `notification_format` to `custom` with this body:

```
{"url":{{watch_url|tojson}},"title":{{watch_title|tojson}},"tag":{{watch_tag|tojson}},"diff_url":{{diff_url|tojson}},"preview_url":{{preview_url|tojson}},"triggered_text":{{triggered_text|tojson}},"timestamp":{{notification_timestamp|tojson}}}
```

### Unmanic

Receives Apprise `json://` notifications from Unmanic on transcode completion or failure.

| | |
|---|---|
| Route | `POST /unmanic` · Template `generic` · Auth Bearer |
| Slug | `unmanic-<sha256(filename)[:8]>` |

| Type | State | Icon | Color |
|---|---|---|---|
| `success` | Complete | `checkmark.circle.fill` | green |
| `failure` | Failed | `xmark.circle.fill` | red |
| `info` | provider-specific test activity | varies | varies |

**Setup:** In Unmanic, go to **Settings > Notifications** and add:

```
jsons://relay.pushward.app/unmanic?+Authorization=Bearer+hlk_YOUR_KEY
```

### Proxmox VE

Receives Proxmox VE notification webhooks for backup, replication, fencing, package-update, and general system (`system-mail`) events. The Datacenter test button is supported too.

| | |
|---|---|
| Route | `POST /proxmox` · Template `steps` (backup/replication), `alert` (fencing/package-updates/system-mail) · Auth Bearer |
| Slug | `proxmox-backup-<hash>`, `proxmox-repl-<hash>`, `proxmox-fence-<hash>`, `proxmox-updates-<hash>`, `proxmox-system-<hash>` |

| Event | State | Icon | Color |
|---|---|---|---|
| `vzdump`, backup successful | Backup Complete | `checkmark.circle.fill` | green |
| `vzdump`, backup failed | Backup Failed | `xmark.circle.fill` | red |
| `replication`, job failed | Replication Failed | `xmark.circle.fill` | red |
| `vzdump` / `replication` with "start" in the title | Backing up... / Replicating... | `externaldrive.fill.badge.timemachine` / `arrow.triangle.2.circlepath` | blue |
| `fencing` | (title) | `exclamationmark.octagon.fill` | red |
| `package-updates` | (title) | `arrow.down.circle` | blue |
| `system-mail` | (title) | `bell.fill` / `exclamationmark.triangle.fill` | by severity (blue/orange/red) |
| test button (empty `type`) | test notification | varies | varies |

Proxmox sends a backup notification once, when the job ends, and a replication notification only when a job fails; neither has a start event. Each one opens a card that already shows the outcome and ends it after `end_delay` plus `end_display_time` (9s with the defaults). The outcome comes from the severity (the title only when a body sends none), never the message: a backup's message carries the job log, which always says "Starting Backup of VM". One card covers a whole backup job, however many guests it backed up: it is keyed on the node and `job_id`, and a manual backup, which has no job ID, on the node alone. A title with "start" in it, which Proxmox itself never sends (a hook script might), opens a running card that an outcome for the same node and `job_id` then ends. A hook script has no job ID to send, so its start card is ended only by an outcome from a body without `job_id`.

**Queue card:** with `https://relay.pushward.app/proxmox?template=queue` a backup job of 2 to 8 guests ends as one row per guest instead, read from the Details table in the message: `100 web01`, done with its size or failed with its run time, failed rows first. Title, icon and the red or green color stay. One guest, more than 8, or a message without that table keeps the steps card, and replication is unchanged. Needs PushWard 1.34.0 on iOS or 1.8.0 on Android; an older app shows a generic card reading "2 of 3" where the steps card says "Backup Failed".

**Setup:** In Proxmox VE, go to **Datacenter > Notifications** and add a webhook target:

- **URL:** `https://relay.pushward.app/proxmox`
- **Method:** POST
- **Headers:** `Content-Type: application/json` and `Authorization: Bearer {{ secrets.token }}`
- **Secrets:** add key `token` with your `hlk_` integration key
- **Body:**

```
{"type":"{{ fields.type }}","title":"{{ escape title }}","message":"{{ escape message }}","severity":"{{ severity }}","hostname":"{{ fields.hostname }}","job_id":"{{ fields.job-id }}"}
```

`job_id` is optional. A target whose body lacks it keeps working, but then every backup on a node shares one card.

A target on its own does nothing: Proxmox only calls it when a **matcher** selects a notification and lists that target. Add `PushWard` as a target on a matcher, either the built-in `default-matcher` or a dedicated one. In the UI go to **Datacenter > Notifications**, edit a matcher, and add `PushWard` under the targets to notify (a matcher can list several, so mail and PushWard both fire). Or from the shell:

```
pvesh set /cluster/notifications/matchers/default-matcher --target mail-to-root --target PushWard
```

`--target` replaces the whole list, so pass the existing targets too or you'll drop them. Skip this step and the webhook is never called: the target exists but no event reaches it.

The test button on the same screen sends a webhook with an empty `type`, which the relay handles as a self-test so you can confirm delivery without waiting for a real event.

### Overseerr / Jellyseerr / Seerr

Receives media request webhooks. Tracks the request lifecycle from pending to available. Overseerr
and Jellyseerr merged into [Seerr](https://github.com/seerr-team/seerr) in February 2026; all three
speak the same webhook format and use the same route.

| | |
|---|---|
| Route | `POST /overseerr` · Template `steps` · Auth Bearer |
| Slug | `overseerr-<mediaType>-<tmdbId>` |

| Event | State | Step | Color |
|---|---|---|---|
| `MEDIA_PENDING` | Requested | 1/4 | orange |
| `MEDIA_APPROVED` / `MEDIA_AUTO_APPROVED` | Approved | 2/4 | blue |
| `MEDIA_AVAILABLE` | Available | 4/4 | green |
| `MEDIA_DECLINED` | Declined | - | red |
| `MEDIA_FAILED` | Failed | - | red |
| `TEST_NOTIFICATION` | test notification | - | varies |

These arrive as a push notification only, with no Live Activity:

| Event | Notification body |
|---|---|
| `MEDIA_AUTO_REQUESTED` | Auto-requested |
| `ISSUE_CREATED` | Issue reported |
| `ISSUE_COMMENT` | New comment |
| `ISSUE_RESOLVED` | Issue resolved |
| `ISSUE_REOPENED` | Issue reopened |

`ISSUE_RESOLVED` and `ISSUE_REOPENED` go out under the same collapse id as their issue's `ISSUE_CREATED` (keyed by `issue_id`, or by the title when the payload has none), so the latest of them replaces the others and another issue on the same title stays up. With `?retract=1` a resolve takes the report or the reopen back instead (see [Retracted alerts](#retracted-alerts-retract1)).

**Setup:** Go to **Settings > Notifications > Webhook**. Set the Webhook URL to
`https://relay.pushward.app/overseerr` and the Authorization Header to `Bearer hlk_...`. The stock
JSON Payload works as-is; if yours has been edited, reset it or paste this:

```json
{
  "notification_type": "{{notification_type}}",
  "event": "{{event}}",
  "subject": "{{subject}}",
  "message": "{{message}}",
  "image": "{{image}}",
  "{{media}}": {
    "media_type": "{{media_type}}",
    "tmdbId": "{{media_tmdbid}}",
    "tvdbId": "{{media_tvdbid}}",
    "status": "{{media_status}}",
    "status4k": "{{media_status4k}}"
  },
  "{{request}}": {
    "request_id": "{{request_id}}",
    "requestedBy_username": "{{requestedBy_username}}"
  },
  "{{issue}}": {
    "issue_id": "{{issue_id}}",
    "issue_type": "{{issue_type}}",
    "issue_status": "{{issue_status}}",
    "reportedBy_username": "{{reportedBy_username}}"
  },
  "{{comment}}": {
    "comment_message": "{{comment_message}}",
    "commentedBy_username": "{{commentedBy_username}}"
  },
  "{{extra}}": []
}
```

The `{{media}}` block has to list those fields. Whatever object you put under that key is what gets
sent verbatim, so an empty `"{{media}}": {}` delivers `"media": {}` and the relay has no TMDB ID to
key the Live Activity on. It falls back to a push notification and answers
`{"status":"ignored_activity","detail":"..."}` saying which field was missing.

Enable: Request Pending, Approved, Available, Declined, Failed, plus any of the issue types you want as notifications.

### Uptime Kuma

Receives monitor status webhooks. Maps monitor heartbeat status to alert notifications.

| | |
|---|---|
| Route | `POST /uptimekuma` · Template `alert` · Auth Bearer |
| Slug | `uptime-<monitorId>` |

| Status | State | Icon | Color |
|---|---|---|---|
| `0` (DOWN) | (heartbeat message or "Monitor Down") | `exclamationmark.triangle.fill` | red |
| `1` (UP) | Resolved | `checkmark.circle.fill` | green |
| `2` (PENDING) | Checking... | `hourglass` | orange |
| `3` (MAINTENANCE) | test notification | varies | varies |

**Setup:** In Uptime Kuma, go to **Settings > Notifications > Setup Notification**. Type **Webhook**, Post URL `https://relay.pushward.app/uptimekuma`, Request Body JSON. In *Additional Headers*: `{"Authorization": "Bearer hlk_..."}`. Check *Default Enabled* to apply to all monitors.

Add `?widget=<slug>` to the URL for a mark per monitor on a [health widget](#health-widget-widgetslug).

### Gatus

Receives health-check alert webhooks. Maps endpoint TRIGGERED/RESOLVED states to alert notifications.

| | |
|---|---|
| Route | `POST /gatus` · Template `alert` · Auth Bearer |
| Slug | `gatus-<sha256(group/endpoint_name)[:12]>` |

| Status | State | Icon | Color |
|---|---|---|---|
| `TRIGGERED` | (error details) | `exclamationmark.triangle.fill` | red |
| `RESOLVED` | Resolved | `checkmark.circle.fill` | green |

**Setup:** In your `gatus.yaml`, configure `alerting.custom`:

```yaml
alerting:
  custom:
    url: "https://relay.pushward.app/gatus"
    method: "POST"
    headers:
      Content-Type: "application/json"
      Authorization: "Bearer hlk_..."
    body: |
      {
        "endpoint_name": "[ENDPOINT_NAME]",
        "endpoint_group": "[ENDPOINT_GROUP]",
        "endpoint_url": "[ENDPOINT_URL]",
        "alert_description": "[ALERT_DESCRIPTION]",
        "status": "[ALERT_TRIGGERED_OR_RESOLVED]",
        "result_errors": "[RESULT_ERRORS]"
      }
```

Reference `type: custom` in your endpoint alerts with `send-on-resolved: true`.

Add `?widget=<slug>` to the URL for a mark per endpoint on a [health widget](#health-widget-widgetslug). Only endpoints that alerted at least once show up there.

### Backrest

Receives backup operation webhooks for snapshot, prune, check, and forget operations.

| | |
|---|---|
| Route | `POST /backrest` · Template `steps` (operations), `alert` (errors/skipped) · Auth Bearer |
| Slug | `backrest-<sha256(plan+repo)[:8]>` |

| Condition | State | Icon | Color |
|---|---|---|---|
| `CONDITION_SNAPSHOT_START` | Backing up... | `arrow.triangle.2.circlepath` | blue |
| `CONDITION_SNAPSHOT_SUCCESS` | Complete (+ data added, files, duration) | `checkmark.circle.fill` | green |
| `CONDITION_SNAPSHOT_WARNING` | Complete (warnings) (+ error) | `exclamationmark.triangle.fill` | orange |
| `CONDITION_SNAPSHOT_ERROR` | Failed (+ error) | `xmark.circle.fill` | red |
| `CONDITION_SNAPSHOT_END` | resolved from `error`: success or failure frame | | |
| `CONDITION_PRUNE_START` | Pruning... | `arrow.triangle.2.circlepath` | blue |
| `CONDITION_PRUNE_SUCCESS` | Pruned | `checkmark.circle.fill` | green |
| `CONDITION_PRUNE_ERROR` | Prune Failed (+ error) | `xmark.circle.fill` | red |
| `CONDITION_CHECK_START` | Checking... | `arrow.triangle.2.circlepath` | blue |
| `CONDITION_CHECK_SUCCESS` | Check Passed | `checkmark.circle.fill` | green |
| `CONDITION_CHECK_ERROR` | Check Failed (+ error) | `xmark.circle.fill` | red |
| `CONDITION_FORGET_START` | Applying retention... | `arrow.triangle.2.circlepath` | blue |
| `CONDITION_FORGET_SUCCESS` | Retention applied | `checkmark.circle.fill` | green |
| `CONDITION_FORGET_ERROR` | Retention failed (+ error) | `xmark.circle.fill` | red |
| `CONDITION_ANY_ERROR` | (error message) | `exclamationmark.triangle.fill` | red |
| `CONDITION_SNAPSHOT_SKIPPED` | Snapshot Skipped | `info.circle.fill` | blue |

That is every value of Backrest's `Hook.Condition` enum except `CONDITION_UNKNOWN`, Backrest's
internal "no condition matched" sentinel, which it never delivers. It is accepted and ignored,
so leaving it ticked in the Backrest UI does nothing either way.

Prune, check and forget run against a repo rather than a plan. Backrest still fills the hook's
`.Plan.Id`, with its `_system_` sentinel, and the relay treats that as no plan: those activities
are named "Backup" and their subtitle is just `Backrest · <repo>`.

`CONDITION_SNAPSHOT_END` fires alongside the specific outcome, and Backrest delivers only the
first condition a hook subscribes to, with `END` always last in the list. A hook subscribed to
both `END` and `SNAPSHOT_SUCCESS`/`_ERROR` therefore never receives `END`; it only arrives for
hooks subscribed to `END` on its own, where the outcome is taken from the `error` field.

**Notifications:** failures and warnings also send a push notification (time-sensitive, linked
to the activity). Routine starts and successes stay Live-Activity-only so a nightly backup does
not also push every morning. With `?channels=notification` the activity is suppressed and every
outcome notifies instead, successes included.

**Setup:** In Backrest, on the Plan or Repo, under *Hooks* click **+ Add Hook** and select
**Shoutrrr**. Set *On Error* to "Ignore" so a relay hiccup can never cancel a backup, and tick the
conditions per the split below. Set the **Shoutrrr URL** (the `@authorization` param adds the header):

```
generic+https://relay.pushward.app/backrest?@authorization=Bearer+hlk_YOUR_KEY&contenttype=application/json
```

Shoutrrr's `generic://` transport is the one to use. Backrest also lists a plain "Webhook"
action, but it has no way to set an `Authorization` header, and as of v1.14.1 it has no backend
handler at all, so it never sends anything.

**Which conditions go where.** Hooks live on plans and repos, and Backrest runs a repo's hooks for
that repo's plans too, so a condition ticked in both places arrives twice. Split them:

| Hook on | Conditions |
|---|---|
| each Plan | `CONDITION_SNAPSHOT_START`, `CONDITION_SNAPSHOT_SUCCESS`, `CONDITION_SNAPSHOT_WARNING`, `CONDITION_SNAPSHOT_ERROR` |
| each Repo | `CONDITION_PRUNE_START`, `CONDITION_PRUNE_SUCCESS`, `CONDITION_PRUNE_ERROR`, `CONDITION_CHECK_START`, `CONDITION_CHECK_SUCCESS`, `CONDITION_CHECK_ERROR`, `CONDITION_ANY_ERROR` |

Prune and check never reach a plan hook, since Backrest runs them against the repo under its
`_system_` plan. That leaves the plan hook as a clean start-to-outcome channel for one backup.

Leave `CONDITION_FORGET_*` off both. Unless a repo has a scheduled forget policy, retention runs
right after each backup carrying the real plan id, which hashes to that plan's slug, so
`CONDITION_FORGET_START` would reset the just-finished backup activity to "Applying retention..."
and overwrite its summary. Forget failures still reach you through `CONDITION_ANY_ERROR`, which
the relay puts on its own alert slug.

Keep `CONDITION_ANY_ERROR` on the repo hook only. It is the one path for failures that fire it
alone (index-snapshots, stats, per-plan forget), and on a plan hook it would shadow
`CONDITION_SNAPSHOT_ERROR` on a setup-phase failure, leaving "Backing up..." open until the stale
timeout. The cost is that a failed backup notifies twice, once as the red activity and once as the
alert. `CONDITION_SNAPSHOT_SKIPPED` is left out for the same shadowing reason; give it its own
hook if you enable *skip if unchanged*.

Set the **Template** (a Go template that renders the JSON body):

```
{"event":"{{ .Event }}","task":{{ .JsonMarshal .Task }},"plan":{{ .JsonMarshal .Plan.Id }},"repo":{{ .JsonMarshal .Repo.Id }},"snapshot_id":"{{ .SnapshotId }}","duration_ms":{{ .Duration.Milliseconds }},"error":{{ .JsonMarshal .Error }}{{ if .SnapshotStats }},"data_added":{{ .SnapshotStats.DataAdded }},"files_new":{{ .SnapshotStats.FilesNew }},"files_changed":{{ .SnapshotStats.FilesChanged }},"files_unmodified":{{ .SnapshotStats.FilesUnmodified }},"total_files_processed":{{ .SnapshotStats.TotalFilesProcessed }},"total_bytes_processed":{{ .SnapshotStats.TotalBytesProcessed }},"total_duration":{{ .SnapshotStats.TotalDuration }}{{ end }}}
```

> **If you set this up before, replace your template with the one above.** The previous version
> interpolated the error straight into a JSON string literal instead of through `.JsonMarshal`.
> Backrest renders hook templates with `text/template`, which does no escaping, and its errors
> routinely quote the command they ran, so any such error produced a body the relay could not
> parse. The events you most wanted, the failures, were the only ones that never arrived.

Every field except `event` is optional, so an older template keeps working, it just renders less
detail. Guard anything from `.SnapshotStats` with `{{ if .SnapshotStats }}` as above: it is nil
outside snapshot completion, and an unguarded reference renders `<no value>` and breaks the JSON.

restic's `dirs_*` and `*_blobs` counters are left out on purpose, they are internal bookkeeping
with nothing useful to show on a lock screen. Sending them anyway is harmless, unknown keys are
ignored. On a failure the state line shows the error rather than the summary, since only one of
them fits.

### Gitea

Receives Gitea Actions webhooks and renders a run as a live build-progress Live Activity. Jobs are grouped into steps (matrix jobs fold into one group), and the activity is reused across consecutive runs of the same repo.

| | |
|---|---|
| Route | `POST /gitea` · Template `steps` · Auth Bearer |
| Slug | `gitea-<sha256(repo_full_name)[:8]>` (one activity per repo) |

| Event | Behavior |
|---|---|
| `workflow_run` requested / in_progress | Creates the activity, seeds "Queued"/"Running" |
| `workflow_job` queued / in_progress / completed | Updates per-job step progress |
| `workflow_run` completed | Final frame (Success/Failed/Cancelled/Skipped) then two-phase end |

A newer run supersedes an older one on the same repo; events for an older run, or jobs arriving after a run completed, are dropped. Runs with more than 10 step groups drop the per-step labels to stay inside the APNs payload budget.

**Queue card:** `https://relay.pushward.app/gitea?template=queue` draws the run as one row per job instead of a ladder of steps. Jobs that run side by side are all active at once, and a failed one turns red (with `failure`, `cancelled` or `timed out` next to it) as soon as it fails, not when the run ends; rows are ordered by status, failed first. Above 8 jobs a row stands for a job group, matrix shards folded together, valued `2/3` for two of three finished, and above 8 groups the card stays on the steps ladder. Until the first job event it shows the steps "Queued" placeholder. Icon, links and the outcome color are the same as on the steps card, and the run's completion ends it the same way. Needs PushWard 1.34.0 on iOS or 1.8.0 on Android: older apps show a generic card with "2 of 6" and a bar instead of the labelled steps, so leave it off while anyone on the account runs an older app.

**Setup:** In Gitea, go to the repo (or org) **Settings > Webhooks > Add Webhook > Gitea**. Set the URL to `https://relay.pushward.app/gitea`, set **Authorization Header** to `Bearer hlk_...`, and under **Custom Events** enable **Workflow Run** and **Workflow Job**. Requires Gitea 1.24+ for `workflow_job` and 1.25+ for `workflow_run`; 1.26+ is recommended (earlier versions do not emit run-level `in_progress`).

### Forgejo

Receives Forgejo Actions webhooks. Forgejo emits only terminal run events (`action_run_success` / `action_run_failure` / `action_run_recover`), so it shows a completion result rather than live per-job progress.

| | |
|---|---|
| Route | `POST /forgejo` · Template `generic` · Auth Bearer |
| Slug | `forgejo-<sha256(repo_full_name)[:8]>` (one activity per repo) |

| Action | State | Icon | Color |
|---|---|---|---|
| `success` | Succeeded | `checkmark.circle.fill` | green |
| `recover` | Recovered | `checkmark.circle.fill` | green |
| `failure` | Failed | `xmark.circle.fill` | red |

**Setup:** In Forgejo, add a webhook the same way (repo/org **Settings > Webhooks**), URL `https://relay.pushward.app/forgejo`, **Authorization Header** `Bearer hlk_...`, and enable the **Action Run** events. If a future Forgejo release adds `workflow_run`/`workflow_job` webhooks, point it at `/gitea` instead for live progress. The exact minimum Forgejo version shipping the `action_run_*` events is not pinned here; check your Forgejo release notes.

### Komodo

Receives Komodo Custom-alerter events. Resolvable server conditions become a Live Activity that resolves when Komodo clears them; every other alert is a one-shot push notification.

| | |
|---|---|
| Route | `POST /komodo` · Auth Basic (via URL userinfo) |
| Slug | `komodo-<sha256(target_type/target_id/data_type)[:12]>` |

| Alert kind | Output |
|---|---|
| Resolvable (`ServerUnreachable`, `ServerCpu`, `ServerMem`, `ServerDisk`, `ServerVersionMismatch`, `SwarmUnhealthy`) | Live Activity (alert) that resolves on clear + active/passive push |
| One-shot (container/stack state change, image update, build/procedure/action failed, sync pending, scheduled run, custom, ...) | Push notification (OK -> passive, WARNING -> active, CRITICAL -> time-sensitive) |
| `Test` | Test Live Activity |

The activity is keyed on the alert condition (target + type), not the alert id, so a resolve collapses onto the same activity as its trigger. The resolve frame always renders "Resolved" (the payload's carried error is stale by then).

**Setup:** In Komodo, go to **Settings > Alerters** and add a **Custom** alerter. Store your `hlk_` key as a Komodo Secret and set the alerter URL with the key in userinfo: `https://pushward:[[PUSHWARD_KEY]]@relay.pushward.app/komodo`. Komodo posts via reqwest, which turns the URL userinfo into an HTTP Basic `Authorization` header that the relay reads the key from.

### TrueNAS

Emulates the OpsGenie alert service that TrueNAS ships with. TrueNAS opens an alert with `POST /v2/alerts` and clears it with `DELETE /v2/alerts/{alias}`, so each alert becomes a Live Activity that ends when TrueNAS clears it.

| | |
|---|---|
| Route | `POST /truenas/v2/alerts` · `DELETE /truenas/v2/alerts/{id}` · Auth GenieKey |
| Slug | `truenas-<sha256(alias)[:12]>` |

| Call | Behavior |
|---|---|
| `POST /v2/alerts` | Creates the activity (alert, warning/orange) + active push |
| `DELETE /v2/alerts/{alias}` | Ends the activity (Resolved, green) + passive push; unknown alias is a no-op |

**Setup:** In TrueNAS, go to **System Settings > Alert Services > Add**. Set **Type** to **OpsGenie**, **API Key** to your `hlk_` key, and **API URL** to `https://relay.pushward.app/truenas` (no trailing slash). Pick the alert **Level** to forward, then **Send Test Alert** to verify (a test flows as a real create then clear).

**Acknowledged alerts:** set the **API URL** to `https://relay.pushward.app/truenas/ack` instead. Each alert's push then repeats every 5 minutes, for up to an hour, until someone acknowledges it, and the clear stops it (see [Acknowledged alerts](#acknowledged-alerts-ack1)). This is `ack=1` turned on by the path, at the default `ack_repeat` and `ack_expire`: TrueNAS appends `/v2/alerts` to the API URL, so it can't carry a query string.

**Retracted alerts:** set the **API URL** to `https://relay.pushward.app/truenas/retract` and the clear takes the alert's push back instead of sending "Resolved" (`retract=1` by the path, see [Retracted alerts](#retracted-alerts-retract1)). There is no path that turns on both.

**Limitations:** TrueNAS's OpsGenie payload carries no hostname (multi-NAS setups cannot tell boxes apart in the activity) and no severity level, so alerts render with a fixed warning style; filter what you forward using the per-service **Level** in TrueNAS. The API URL must have no trailing slash and can't take [query parameters](#query-parameters).

## Development

Commands match CI (`go-cicd-reusable.yml`, which builds with `go_module_path: ./relay`, `go_test_args: -race -count=1 -v -tags integration`).

```bash
# Build (workspace root)
go build ./relay/cmd/pushward-relay

# All relay tests
go test ./relay/... -v -count=1

# With the race detector (matches CI)
go test ./relay/... -race -count=1 -v

# Single provider
go test ./relay/internal/grafana/... -run TestGrafana -v -count=1

# Lint (matches CI)
golangci-lint run

# Docker (context is the repo root so the Dockerfile can COPY shared/)
docker build -f relay/Dockerfile -t pushward-relay .
docker build -f relay/Dockerfile --build-arg GO_VERSION=1.27.2 -t pushward-relay .
```

> The Postgres state tests (`relay/internal/state/...`) sit behind the `integration` build tag, use testcontainers-go and need a running Docker daemon: `go test -tags integration ./relay/internal/state/... -race -count=1`.

## CI/CD & Releases

Bridges are versioned **independently**. Tag format: `<bridge>/v<X.Y.Z>` (e.g. `relay/v0.4.1`). Pushing the tag triggers `release.yml`, which builds and publishes images with auto-generated changelog notes (categorized via `.github/release.yml`).

Images publish to **GHCR** (`ghcr.io/mac-lucky/pushward-relay`). The image-tag channels:

| Trigger | Tags published | Purpose |
|---|---|---|
| Pull request | _(none)_ | Tests + analysis only |
| Push to `main` | _(none)_ | Tests + analysis only (the `:main` dev channel was retired 2026-07-31; Talos follows release tags) |
| Git tag `relay/v<X.Y.Z>` | `:X.Y.Z`, `:X.Y`, `:latest` (and `:X` once `X >= 1`) | Stable release |

`:latest` moves only on a tagged release - never on a `main` push.

```bash
# Single-bridge release
git tag relay/v0.4.1
git push origin relay/v0.4.1
```

## Server compatibility

The relay calls the [pushward-server](https://pushward.app) REST API to create/update/end **activities** (`POST /activities`, `PATCH /activities/{slug}`) and to send notifications - the server then delivers via APNs to the iOS app. The API contract (endpoints, JSON shape, auth headers) is owned by pushward-server's `openapi.yaml`. The relay targets that surface at its `MAJOR.MINOR`; patch releases (`relay/v*.*.X`) are bridge-only fixes that need no coordinated server bump.

## Troubleshooting

Logs are structured JSON on stdout (`slog`). View them with `docker logs <container>` or your platform's log viewer; each request log includes a hashed `tenant` field for correlation (the raw `hlk_` key is never logged).

| Symptom | Likely cause | Fix |
|---|---|---|
| `401` on every webhook | No valid `hlk_` key in the `Authorization` header. | Send `Bearer hlk_...`, or for Radarr/Sonarr/Prowlarr/Bazarr put the key in the Basic Auth **password**. |
| `429` responses | Per-IP (5 r/s) or per-key (1 r/s) rate limit. | Slow the sender, or set `trusted_proxy_cidrs` so per-IP limiting uses the real client IP instead of the proxy IP. |
| All traffic shares one IP bucket | Running behind a reverse proxy/Cloudflare without `trusted_proxy_cidrs`. A startup warning is logged. | Set `PUSHWARD_TRUSTED_PROXY_CIDRS` to your proxy's CIDRs. |
| `config load` fails: `metrics_address must differ from address` | `server.metrics_address` equals `server.address`. | Use different ports (defaults `:8090` / `:9090`), or set `metrics_address` empty to disable metrics. |
| `config load` fails: `stale_timeout must be > 0` | A provider has a non-positive `stale_timeout`. | Set a positive duration (a non-positive TTL writes state rows that are never cleaned up). |
| `/ready` returns `503` | The DB ping has been failing for at least 30s (shorter blips only log `database ping failed, staying ready`). | Verify `PUSHWARD_DATABASE_DSN` / `password_file` and that PostgreSQL is reachable. |
| Upstream `401`/`403`/`429` surfaced to the sender | The PushWard server rejected the `hlk_` key or rate-limited. | Check the key is valid and has capacity; the relay forwards these statuses so the source app reports the real cause. |
| `409` with `upstream conflict: <code>` | The account is at a PushWard limit, most often `activity.limit_exceeded` (too many Live Activities open at once). | End some activities or let them expire. Radarr, Sonarr and Overseerr answer `200 ignored_activity` instead when their notification already went out. |
| The provider's `Test` button reports a failure | The self-test could not reach PushWard - most often a refused key. | Read the status: it is the upstream's own. A failed test is no longer answered with `200`, so the button reflects whether the integration actually works. |

## Requirements & License

- **Go** `1.27.x` (toolchain `1.27.2`; Docker builds default to `golang:1.27.2-alpine`, final image `gcr.io/distroless/static-debian13`).
- **PostgreSQL** for the state store.
- A running **PushWard server** and a per-tenant `hlk_` integration key.

Part of the public [`pushward-integrations`](https://github.com/mac-lucky/pushward-integrations) repository - see the repository root for license terms.
