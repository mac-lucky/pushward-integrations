[![Website](https://img.shields.io/badge/pushward.app-5B4FE5?style=for-the-badge&logo=safari&logoColor=white)](https://pushward.app)
[![App Store](https://img.shields.io/badge/App_Store-Download-0D96F6?style=for-the-badge&logo=apple&logoColor=white)](https://apps.apple.com/app/id6759689999)

# PushWard Integrations

[![CI](https://github.com/mac-lucky/pushward-integrations/actions/workflows/ci.yml/badge.svg)](https://github.com/mac-lucky/pushward-integrations/actions/workflows/ci.yml)

Turn events from the services you already run - GitHub Actions, Forgejo Actions, SABnzbd, a Bambu Lab printer, Grafana, and ~19 self-hosted apps behind the relay - into real-time **PushWard Live Activities, widgets, and push notifications** on your phone, with Live Activities on the iPhone Dynamic Island and Lock Screen. This is a Go [workspace](https://go.dev/ref/mod#workspaces) of small "bridge" programs, each shipped as its own Docker image.

> **New to PushWard?** PushWard is a push-notification platform whose app renders live, updating Live Activities and widgets from any source. Learn more at **[pushward.app](https://pushward.app)** and get the app on the **[App Store](https://apps.apple.com/app/id6759689999)**.

## How it works

Each bridge watches or receives events from one external service and calls the public **pushward-server** REST API. The server pushes to Apple (APNs), which delivers a Live Activity, widget update, or notification to the PushWard iOS app.

```
external service -> bridge -> pushward-server REST API -> APNs -> PushWard iOS app
  (event / webhook)             POST/PATCH /activities          (Live Activity,
                                POST /widgets                    widget, or
                                POST /notifications              notification)
```

Two shapes of bridge live here:

- **Standalone (single-tenant)** - `backrest`, `bambulab`, `forgejo`, `github`, `grafana`, `sabnzbd`. Each container holds **one** PushWard integration key (`hlk_...`) and serves one account.
- **Relay (multi-tenant)** - `relay` is a single binary backed by PostgreSQL that fans out to many providers. It carries **no** key in config; instead it reads a per-request `hlk_` key from each webhook's `Authorization` header, so one deployment serves many tenants.

## Bridges

Each bridge has its own README with full configuration and per-event behavior.

| Bridge | What it pushes | Inbound port | Docker image (GHCR) |
|---|---|---|---|
| [backrest](./backrest/) | Backrest backup progress with transfer rate and live ETA (poller) | - (outbound only) | `ghcr.io/mac-lucky/pushward-backrest` |
| [bambulab](./bambulab/) | Bambu Lab 3D-print progress via local MQTT (TLS) | - (outbound only) | `ghcr.io/mac-lucky/pushward-bambulab` |
| [forgejo](./forgejo/) | Forgejo Actions workflow-run CI/CD progress (poller) | - (outbound only) | `ghcr.io/mac-lucky/pushward-forgejo` |
| [github](./github/) | GitHub Actions workflow-run CI/CD progress (poller) | - (outbound only) | `ghcr.io/mac-lucky/pushward-github` |
| [grafana](./grafana/) | Grafana alert timelines with Prometheus/VictoriaMetrics history + PromQL-polled widgets | 8090 | `ghcr.io/mac-lucky/pushward-grafana` |
| [sabnzbd](./sabnzbd/) | SABnzbd download + post-processing progress | 8090 | `ghcr.io/mac-lucky/pushward-sabnzbd` |
| [relay](./relay/) | Multi-tenant webhook gateway: 22 provider routes, plus a universal route for any other JSON webhook | 8090 (+ 9090 metrics) | `ghcr.io/mac-lucky/pushward-relay` |

Images are published to **GitHub Container Registry only** (`ghcr.io/mac-lucky/pushward-<bridge>`). A Docker Hub name is configured in CI but `push_to_dockerhub` is `false`, so no Docker Hub images are pushed.

### Relay providers

The relay registers 22 provider routes across 16 provider modules (`starr` serves Radarr, Sonarr, and Prowlarr; `gitea` serves Gitea and Forgejo), plus the universal route below. Every route returns `200 {"status":"ok"}` and is wrapped by the middleware chain (per-IP rate limit -> `hlk_` auth -> per-key rate limit). Most providers create Live Activities; the exceptions are noted.

> The relay's `/forgejo` route and the standalone [forgejo](./forgejo/) bridge cover the same service by different
> routes: the relay takes Forgejo's terminal `action_run_*` hooks, the bridge polls the API for live per-job
> progress. Their slug prefixes differ (`forgejo-` vs `fj-`) so they never contend for one activity - but run both
> against one account and each build shows two cards.

| Provider | Route | Notes |
|---|---|---|
| Grafana | `POST /grafana` | Alert firing/resolved lifecycle - sends a grouped **push notification**, not a Live Activity (fire-and-forget) |
| ArgoCD | `POST /argocd` | Sync pipeline with deep links and `sync_grace_period` |
| Radarr | `POST /radarr` | Movie grab/download/health (HTTP Basic auth) |
| Sonarr | `POST /sonarr` | TV episode grab/download/health (HTTP Basic auth) |
| Prowlarr | `POST /prowlarr` | Indexer grab, health, application-update - sends **push notifications**, not Live Activities (HTTP Basic auth) |
| Jellyfin | `POST /jellyfin` | Playback start/progress/stop, library adds, tasks, auth failures |
| Paperless-ngx | `POST /paperless` | Document consumption/processing |
| Changedetection.io | `POST /changedetection` | Page-change alert (fire-and-forget) |
| Unmanic | `POST /unmanic` | Transcode task completion/failure (Apprise `json://`) |
| Bazarr | `POST /bazarr` | Subtitle downloaded/upgraded - sends a **push notification**, not a Live Activity (HTTP Basic auth) |
| Proxmox VE | `POST /proxmox` | Backup, replication, fencing, package-update events; `?template=queue` lists a backup job's guests |
| Overseerr / Jellyseerr / Seerr | `POST /overseerr` | Media request lifecycle (pending -> approved -> available), plus issue events as notifications |
| Uptime Kuma | `POST /uptimekuma` | Monitor up/down/maintenance changes (alert) |
| Gatus | `POST /gatus` | Endpoint health status changes (alert) |
| Backrest | `POST /backrest` | Backup/prune/check/forget operations |
| Gitea | `POST /gitea` | Gitea Actions workflow-run build progress (steps, or one row per job with `?template=queue`) |
| Forgejo | `POST /forgejo` | Forgejo Actions run result (generic) - for live per-job progress use the [forgejo](./forgejo/) poller bridge instead |
| Komodo | `POST /komodo` | Resolvable conditions (server + swarm health) as Live Activities, other alerts as push notifications (HTTP Basic auth via URL userinfo) |
| TrueNAS | `POST /truenas/v2/alerts`, `DELETE /truenas/v2/alerts/{id}` | OpsGenie-compatible alert open/clear (GenieKey auth); the same pair under `/truenas/ack` repeats each alert until acknowledged, and under `/truenas/retract` a cleared alert is taken back off the devices |
| Universal | `POST /` | Off by default. The relay root hands a payload it recognises to that provider's route; anything else is mapped by one of 67 presets (Alertmanager, PagerDuty, GitHub, GitLab, Sentry and more) or sent as one plain notification |

Auth styles differ by what each service's webhook UI allows: most providers accept `Authorization: Bearer hlk_...`; Radarr, Sonarr, Prowlarr, Bazarr, and Komodo use HTTP Basic Auth with the `hlk_` key as the **password** (username ignored); TrueNAS uses the OpsGenie `GenieKey` scheme. See the [relay README](./relay/) for per-provider setup snippets.

## Prerequisites

- A reachable **PushWard server** - the public base is `https://api.pushward.app`.
- A **PushWard integration key** (`hlk_` prefix), created in the PushWard app under Settings -> Integration Keys. Publishing widgets (the `grafana` bridge, or the relay's `?widget=` health widget) needs a key with the `widgets` scope.
- The **PushWard app** installed and subscribed to the activity/widget slugs the bridge produces.
- The **backend each bridge talks to**: a GitHub token (github), a Forgejo instance URL + API token (forgejo), a Backrest instance (backrest), a SABnzbd instance (sabnzbd), a Bambu Lab printer on the LAN (bambulab), a Prometheus/VictoriaMetrics endpoint (grafana), or PostgreSQL plus the external services' webhooks (relay).

## Installation

Run a published image, mounting your config at `/config/config.yml` (the container's default `-config` path). Start from each bridge's `config.example.yml`.

```bash
# Standalone bridge (sabnzbd shown; bambulab/grafana/github/forgejo are analogous)
docker run -p 8090:8090 \
  -v ./config.yml:/config/config.yml:ro \
  ghcr.io/mac-lucky/pushward-sabnzbd:latest
```

All settings can also come from `PUSHWARD_*` environment variables (handy for `docker run -e` or Helm), which override the YAML file:

```bash
docker run \
  -e PUSHWARD_URL=https://api.pushward.app \
  -e PUSHWARD_API_KEY=YOUR_API_KEY \
  -e PUSHWARD_GITHUB_TOKEN=YOUR_GH_TOKEN \
  -e PUSHWARD_GITHUB_OWNER=your-username \
  ghcr.io/mac-lucky/pushward-github:latest
```

The relay also needs a PostgreSQL DSN and exposes a second (internal-only) metrics port:

```bash
docker run -p 8090:8090 -p 9090:9090 \
  -v ./config.yml:/config/config.yml:ro \
  -e PUSHWARD_URL=https://api.pushward.app \
  -e PUSHWARD_DATABASE_DSN='postgres://USER:PASS@HOST:5432/DB?sslmode=disable' \
  ghcr.io/mac-lucky/pushward-relay:latest
```

## Configuration

Configuration is layered: a YAML file (optional - a missing file is tolerated and the bridge runs from defaults + env) overlaid by `PUSHWARD_*` environment variables. **Environment variables always win.** Every bridge shares the `pushward.*` block below; bridge-specific keys (`github.*`, `forgejo.*`, `sabnzbd.*`, `bambulab.*`, `metrics.*`, `providers.*`, ...) live in each bridge's README and `config.example.yml`.

### Shared `pushward.*` (standalone bridges)

| Env variable | Config key | Description | Required |
|---|---|---|---|
| `PUSHWARD_URL` | `pushward.url` | PushWard server base URL, e.g. `https://api.pushward.app` | Yes |
| `PUSHWARD_API_KEY` | `pushward.api_key` | Integration key (`hlk_` prefix). Standalone bridges only - the relay uses per-request keys instead | Yes (standalone) |
| `PUSHWARD_PRIORITY` | `pushward.priority` | Activity priority, validated `0-10` | No (varies per bridge) |
| `PUSHWARD_CLEANUP_DELAY` | `pushward.cleanup_delay` | Server `ended_ttl`: how long an ended activity lingers before cleanup | No (`15m`) |
| `PUSHWARD_STALE_TIMEOUT` | `pushward.stale_timeout` | Server `stale_ttl`: auto-end an un-updated activity | No (varies) |
| `PUSHWARD_END_DELAY` | `pushward.end_delay` | Two-phase end: delay before the final ONGOING frame | No (`5s`) |
| `PUSHWARD_END_DISPLAY_TIME` | `pushward.end_display_time` | Two-phase end: how long the final frame shows before ENDED | No (`4s`) |
| `PUSHWARD_SERVER_ADDRESS` | `server.address` | HTTP listen address (webhook bridges + relay) | No (`:8090`) |
| `PUSHWARD_LOG_LEVEL` | _(env only)_ | `debug`, `info`, `warn` or `error`. Read before the config file, so it works even when config loading is what failed. An unrecognised value warns and stays at `info` rather than refusing to start | No (`info`) |

### Relay-only essentials

The relay has **no** `pushward.api_key` (it extracts a `hlk_` key per request). It requires a database and runs a separate internal metrics server.

| Env variable | Config key | Description | Required |
|---|---|---|---|
| `PUSHWARD_URL` | - (or `-pushward-url` flag) | PushWard server base URL | Yes |
| `PUSHWARD_DATABASE_DSN` | `database.dsn` | PostgreSQL DSN for the state store. Startup fails if empty | Yes |
| `PUSHWARD_DATABASE_PASSWORD_FILE` | `database.password_file` | File holding the DB password (overrides the DSN password; live-rotated via fsnotify) | No |
| `PUSHWARD_SERVER_METRICS_ADDRESS` | `server.metrics_address` | Internal Prometheus metrics listener; must differ from `server.address` | No (`:9090`) |
| `PUSHWARD_TRUSTED_PROXY_CIDRS` | `trusted_proxy_cidrs` | CIDRs of trusted reverse proxies so `CF-Connecting-IP`/`X-Forwarded-For` is honored for per-IP rate limiting | No |
| `PUSHWARD_STARR_MODE` | `providers.starr.mode` | Radarr/Sonarr routing: `activity` (default), `notify`, or `smart` | No |
| `PUSHWARD_POSTER_ENABLED` | `poster.enabled` | Poster images on Radarr/Sonarr, Jellyfin and Overseerr cards | No (`true`) |
| `PUSHWARD_POSTER_ALLOW_PRIVATE_HOSTS` | `poster.allow_private_hosts` | Let poster fetches reach LAN addresses. **Keep this off on any relay that accepts webhooks from someone else** - the payload carries the URL, so an unguarded fetcher becomes an SSRF probe. Turn it on only when self-hosting and pulling artwork off a LAN media server | No (`false`) |

Per-provider knobs (`providers.<name>.enabled`, `priority`, `cleanup_delay`, `stale_timeout`, `end_delay`, `end_display_time`) plus the circuit-breaker, poster and OpenTelemetry blocks are documented in the [relay README](./relay/) and [`relay/config.example.yml`](./relay/config.example.yml). All providers default to `enabled: true`.

## Endpoints

| Bridge | Endpoints |
|---|---|
| `backrest` | None - outbound poller, no HTTP server |
| `forgejo` | None - outbound poller, no HTTP server |
| `github` | None - outbound poller, no HTTP server |
| `bambulab` | None - connects **out** to the printer over MQTT (TLS `:8883`) |
| `sabnzbd` | `POST /webhook` (optional `X-Webhook-Secret`), `GET /health`, `GET /ready` |
| `grafana` | `POST /webhook` (optional `Authorization: Bearer <webhook_token>`), `GET /health`, `GET /ready` |
| `relay` | 19 `POST` provider routes plus the TrueNAS `DELETE` (above) and the TrueNAS pair again under `/truenas/ack` and `/truenas/retract`, `GET /health`, `GET /ready`, `GET /openapi.json`, `GET /docs`; `GET /metrics` on the separate `:9090` listener |

The relay's OpenAPI 3.1 spec and interactive docs are auto-generated by [huma](https://huma.rocks/) at `/openapi.json` and `/docs`. Webhook receivers with an unset secret/token are **unauthenticated** and log a warning at startup.

## The `shared` library

[`shared/`](./shared/) is a library-only module (no `cmd/`, no Dockerfile) that every bridge imports so each one only writes its provider-specific logic. It provides:

| Package | Responsibility |
|---|---|
| `pushward` | Hand-written pushward-server REST client (activities, notifications, widgets) with retry, RFC 9457 problem parsing, and a circuit breaker |
| `config` | YAML + `PUSHWARD_*` env loading; tolerates a missing file; validates `url`/`api_key`/`priority` |
| `server` | HTTP scaffolding - `NewMux` registers `/health` and `/ready` (method-agnostic; callers use `GET`), plus graceful shutdown |
| `ci` | The CI steps ladder shared by the `github` and `forgejo` pollers and the relay's `gitea` provider: job to step-group folding, step colors, prior-run duration weights, live-progress anchors |
| `cipoll` | The forge-polling orchestration the `github` and `forgejo` bridges both run on: one activity per repo, the total-steps clamp, redundant-tick suppression, live-progress anchoring, the two-phase end. Each bridge supplies only a `Forge` adapter |
| `widgets` | Generic background widget poller publishing numeric values to the widget API (used by the `grafana` bridge today) |
| `auth` | Constant-time, fail-closed webhook header checks |
| `syncx` | Small concurrency primitives (drop counter, periodic runner, re-armable timer group) |
| `text` | Byte/size formatting, rune-safe truncation, slug + URL helpers |
| `testutil` | Mock pushward-server that validates requests against the public API contract |

The `pushward.Client` retries up to 5 attempts with exponential backoff + jitter (capped 30s) on 5xx/network errors, honors `Retry-After` on `429` (clamped to 2 minutes), and fails fast on other 4xx (except `409` limit-exceeded, surfaced as typed errors). See the [shared README](./shared/) for the full API.

## Project structure

This is a Go workspace (`go.work`, Go 1.27.2) with one shared module plus seven independently-versioned bridge modules under `github.com/mac-lucky/pushward-integrations/<module>`:

```
pushward-integrations/
  go.work          # Go workspace: use ./shared ./github ./forgejo ./sabnzbd ./bambulab ./relay ./grafana ./backrest
  shared/          # Common library (pushward client, config, server, ci ladder, forge poller, widgets, auth, syncx, text, testutil)
  backrest/        # Backrest backup poller - standalone bridge
  bambulab/        # Bambu Lab MQTT client - standalone bridge
  forgejo/         # Forgejo Actions poller - standalone bridge
  github/          # GitHub Actions poller - standalone bridge
  grafana/         # Grafana alert timelines + widgets - standalone bridge
  sabnzbd/         # SABnzbd webhook + download tracker - standalone bridge
  relay/           # Multi-tenant webhook gateway (PostgreSQL) - 16 provider modules, 22 routes, universal route
  .github/workflows/   # Per-bridge CI/CD + shared lint + release orchestrator
```

> Note: a few stale compiled binaries (`pushward-github`, `pushward-sabnzbd`, `pushward-bambulab`, `pushward-grafana`, `pushward-mqtt`) are gitignored build artifacts that can show up at the repo root after a local build; they are not committed. They are artifacts, **not** modules - there is no `mqtt/` source module and no `mqtt` entry in `go.work`. MQTT support is the `bambulab` bridge.

## Development

Run all commands from the workspace root (where `go.work` lives).

```bash
# Build a bridge (pattern: go build ./<bridge>/cmd/pushward-<bridge>)
go build ./relay/cmd/pushward-relay
go build ./grafana/cmd/pushward-grafana

# Run a standalone bridge with a config file
./pushward-grafana -config grafana/config.example.yml

# Run the relay (PUSHWARD_URL + a Postgres DSN are required)
PUSHWARD_URL=https://api.pushward.app \
PUSHWARD_DATABASE_DSN='postgres://USER:PASS@HOST:5432/DB?sslmode=disable' \
  ./pushward-relay -config relay/config.example.yml

# Tests (CI runs Go tests with -race -count=1 -v)
go test ./shared/... ./github/... ./forgejo/... ./sabnzbd/... ./bambulab/... ./grafana/... ./backrest/... ./relay/... -race -count=1 -v

# Lint, one module at a time (matches CI)
for m in shared github forgejo sabnzbd bambulab grafana backrest relay; do
  (cd "$m" && golangci-lint run ./...)
done
```

> Relay state tests under `relay/internal/state/...` use [testcontainers-go](https://golang.testcontainers.org/) and need a running Docker daemon.

> **Lint per module, never from the repo root.** On a `go.work` repo a bare `golangci-lint run` prints `0 issues` and exits 0 while linting nothing at all - the reason is one line above the summary, as `level=error ... "directory prefix . does not contain modules listed in go.work"`. CI is not affected: the reusable lint workflow discovers the `use` entries in `go.work` and runs one job per module. A root-level run is not evidence a change is clean.

### Docker builds

The build context is the **repo root** (not the bridge directory) so the Dockerfile can `COPY shared/`. Always pass `-f <bridge>/Dockerfile .`:

```bash
docker build -f relay/Dockerfile -t pushward-relay .
docker build -f grafana/Dockerfile -t pushward-grafana .

# Pin the Go toolchain (Dockerfile ARG default is 1.27.2)
docker build --build-arg GO_VERSION=1.27.2 -f github/Dockerfile -t pushward-github .
```

Each image builds from a `golang:<ver>-alpine` builder into a `gcr.io/distroless/static-debian13` runtime (no shell or package manager), statically (`CGO_ENABLED=0`), and runs as non-root UID 1000.

## CI/CD & Releases

CI and the release workflow both build bridges with the reusable `mac-lucky/actions-shared-workflows/.github/workflows/go-cicd-reusable.yml@master`; lint uses `golangci-lint-reusable.yml@master`.

- **CI** (`ci.yml`) runs on every pull request and every push to `main`. It diffs the change and builds only the bridges whose directory changed; a change to `shared/`, `go.work` or `ci.yml` itself builds all seven and runs the shared module's tests. Its last job, `All checks passed`, is the required check on `main` and counts skipped legs as passing.
- **Lint** (the `lint` job in `ci.yml`) reads the `use` entries out of `go.work` and fans out to one `golangci-lint` job per module, so every module is linted on its own and one failure does not mask the rest.
- **Release** (`release.yml`) fires on per-bridge tags `<bridge>/v*`, parses the bridge + version, builds that one bridge, and creates a per-bridge GitHub Release with auto-generated, categorized notes (`.github/release.yml`).

Bridges are versioned **independently**.

### Image tag channels (GHCR)

| Trigger | Tags published | Purpose |
|---|---|---|
| Pull request | _(none)_ | Tests + analysis only |
| Push to `main` | `:main`, `:main-<short-sha>` | Rolling unstable + immutable per-commit pin |
| Git tag `<bridge>/v<X.Y.Z>` | `:X.Y.Z`, `:X.Y`, `:latest` (and `:X` once `X >= 1`) | Stable release |

`:latest` moves only on a tagged release - never on a `main` push.

### Cutting a release

```bash
# Single bridge (typical bug-fix path)
git tag relay/v0.4.1
git push origin relay/v0.4.1

# Coordinated baseline across all bridges
for b in backrest bambulab forgejo github grafana relay sabnzbd; do git tag "$b/v0.4.0"; done
git push origin backrest/v0.4.0 bambulab/v0.4.0 forgejo/v0.4.0 github/v0.4.0 grafana/v0.4.0 relay/v0.4.0 sabnzbd/v0.4.0
```

## Server compatibility

Bridges call the public pushward-server REST surface - `POST`/`PATCH /activities`, `POST /notifications`, `POST /widgets` (with snake_case JSON bodies). The contract (paths, request/response keys, auth headers, RFC 9457 problem codes) is owned by pushward-server's `openapi.yaml`; the `shared/pushward` client is hand-written, so keep it in sync when the server contract changes. Bridges target the server API at their `MAJOR.MINOR`; a patch release (`*.*.X`) is a bridge-only fix that needs no coordinated server bump.

## Adding a new bridge

1. **Scaffold the module.** Create `<bridge>/` with `go.mod` (`module github.com/mac-lucky/pushward-integrations/<bridge>`, `replace github.com/mac-lucky/pushward-integrations/shared => ../shared`) and `cmd/pushward-<bridge>/main.go`.
2. **Register it in the workspace.** Add `use ./<bridge>` to `go.work`.
3. **Reuse `shared`.** Load config with `shared/config`, talk to the server with `shared/pushward`, and (for webhook bridges) serve `/health` + `/ready` via `shared/server.NewMux`.
4. **Add a `config.example.yml`** with the `pushward.*` block and your bridge-specific keys, and a `<bridge>/README.md`.
5. **Add a `Dockerfile`** that builds from the repo root and `COPY`s `shared/` (copy an existing bridge's Dockerfile).
6. **Wire CI/CD.** Add the bridge to the loop in the `changes` job of `.github/workflows/ci.yml`, and a `<bridge>` job + tag pattern `<bridge>/v*` in `release.yml`.

## Adding a provider to the relay

1. **Write the handler.** `relay/internal/<provider>/handler.go` exposes `RegisterRoutes(api huma.API, ...)` with one `humautil.RegisterWebhook` call per route. Return a `*Handler` when it implements `lifecycle.EnderProvider` (activities that end in two phases).
2. **Add its config.** In `relay/internal/config/config.go`, a struct that embeds `BaseProviderConfig`, which carries `Enabled`.
3. **Register it.** In `relay/cmd/pushward-relay/providers.go`, check `cfg.Providers.<Provider>.Enabled`, call `RegisterRoutes` with the store `registerProviders` was given (it hashes tenant keys, so never open another one), then `collectEnder(h)`.
4. **Add fixtures.** Sample payloads for the handler tests go in `relay/testdata/<provider>/`.
5. **Document it** in the provider table of the [relay README](./relay/README.md). CI needs no change.

## Troubleshooting

Bridges log structured JSON to stdout - `docker logs -f <container>` (or `kubectl logs`) is your first stop.

| Symptom | Likely cause / fix |
|---|---|
| `401`/`403` from the server | Wrong or scope-limited `hlk_` key. Publishing widgets needs a key with the `widgets` scope |
| Nothing appears on the phone | Wrong `PUSHWARD_URL`, or the app isn't subscribed to the activity/widget slug the bridge produces |
| "webhook is unauthenticated" warning | `sabnzbd.webhook_secret` / grafana `webhook_token` is unset - set one and configure the matching header on the sender |
| Relay won't start | `PUSHWARD_DATABASE_DSN` missing, or `server.metrics_address` equals `server.address` (they must differ) |
| Relay rate-limits real traffic to one bucket | Set `trusted_proxy_cidrs` so the relay trusts your proxy's forwarded-IP headers |
| bambulab can't connect | Printer powered off (the bridge retries every 30s), wrong access code, or a cert-fingerprint mismatch after the printer regenerated its cert |
| `docker build` fails on `COPY shared/` | Build context must be the repo root: `docker build -f <bridge>/Dockerfile .` |

## Requirements

- Go 1.27.2 (workspace toolchain) and Docker for builds.
- A running PushWard server, an `hlk_` integration key, the PushWard app, and the backend each bridge integrates with (see [Prerequisites](#prerequisites)).

## License

AGPL-3.0-only, see [LICENSE](LICENSE). Running a bridge or the relay for yourself needs nothing from you; if you run a modified copy as a service for other people, the license asks you to publish your changes.
