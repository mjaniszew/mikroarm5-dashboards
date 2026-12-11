# Mikroarm5-dashboards Implementation Plan

> **For agentic workers:** REQUIRED: Use superpowers:subagent-driven-development (if subagents available) or superpowers:executing-plans to implement this plan. Steps use checkbox (`- [ ]`) syntax for tracking.
>
> **Resuming after interruption:** read `docs/PROGRESS.md` first. It names the last finished task and the next step. Then run `git log --oneline -15` and `go test ./...` to confirm the state before you continue.

**Goal:** A tiny Go web app (login, home dashboard, network dashboard, settings, left menu) that reads MikroTik RouterOS data and runs as a container on a MikroTik hEX S (E60iUGS, ARM 32-bit / armv5 build target).

**Architecture:** A single static Go binary using only the standard library. A background collector polls the RouterOS REST API (`http://<router>/rest/...`, basic auth) every few seconds. It works out RX/TX rates from byte-counter deltas and keeps state in memory: latest snapshot, rates, 30-day per-interface daily totals and settings. That state is written to `/data/state.json` every 10 minutes, on shutdown, and right after settings are saved. HTML pages and static assets are embedded with `embed`. The browser polls small JSON endpoints and draws gauges and charts with vanilla JS/SVG (no CDN).

**Tech Stack:** Go 1.27 (stdlib only: `net/http`, `html/template`, `embed`, `encoding/json`, `log/slog`), vanilla JS/CSS, Docker buildx (`linux/arm/v5`, `FROM scratch`), RouterOS v7 REST API.

---

## Source spec

- `docs/OVERVIEW.md`: features 1–5
- `docs/tasks/implement-dashboards.md`: Definition of Done 1–8 and the development rules
- `docs/tasks/dashboard.png`: visual style (dark navy background, card panels with thin borders, monospace numbers, cyan for RX / green for TX, arc gauges for CPU/RAM/storage, slim icon sidebar on the left, top bar with logo, clock and router identity)

## Key decisions (confirm in review)

| Topic | Decision |
|---|---|
| Router access | REST API over HTTP (`/rest`). Port 80 is open on 12.0.10.1, while 443/8728/8729 are closed. Scheme is configurable, so HTTPS also works. |
| Router credentials | `ROUTER_USER` and `ROUTER_PASSWORD` are both **required** env vars with no defaults baked into code or image. The user has provided a temporary REST user for development and testing (credentials given in the session; deleted later). They are passed only as env vars on the command line or `docker run -e`, and never committed to the repo or written to `.env` files. |
| App login | `DASHBOARD_USER`, `DASHBOARD_PASSWORD`. Sessions live in memory with a random token in an HttpOnly, SameSite=Strict cookie, compared in constant time. |
| Other env | `ROUTER_ADDRESS` (default `12.0.10.1`), `ROUTER_SCHEME` (`http`), `ROUTER_INSECURE_TLS` (`false`), `LISTEN_ADDR` (`:8080`), `DATA_DIR` (`/data`), `POLL_INTERVAL` (`5s`), `PERSIST_INTERVAL` (`10m`) |
| Rates | Built from `rx-byte`/`tx-byte` deltas between polls, which takes one `/rest/interface` call per poll. A counter reset (new < old) counts the new value as the delta. |
| 30-day totals | Per interface, per day buckets (`YYYY-MM-DD` → rx, tx bytes). Buckets older than 30 days are pruned. |
| "Total RX from all interfaces" | Sum over **physical** interfaces only (`type` = `ether`, `wlan`, `wifi`, `sfp`), so bridge/VLAN/PPPoE traffic isn't counted twice. *Open question.* |
| WAN section | Hidden when the WAN list is empty. Unknown names in the list are ignored and shown as a warning on the Settings page. |
| Persistence | Atomic JSON write (tmp file + rename) to `$DATA_DIR/state.json`. A corrupt or missing file means starting empty and logging a warning. |
| Image | Multi-stage build: `golang:1.27-alpine` on `$BUILDPLATFORM` cross-compiles with `GOARCH=arm GOARM=5 CGO_ENABLED=0 -ldflags="-s -w"`, then the binary goes into `FROM scratch` with `VOLUME /data` and `EXPOSE 8080`. It's exported as a docker-archive `.tar` for RouterOS `/container add file=`. |
| UI scope | The screenshot sets the *style*. Content follows the OVERVIEW features (CPU, RAM, storage, temperature, RX/TX, interface table). Widgets in the screenshot that the spec doesn't ask for (connections, top talkers, WireGuard, latency) are left out. |

## File structure

```
go.mod
cmd/mikroarm5-dashboards/main.go        # wiring: config → client → collector → web server; graceful shutdown
cmd/fakerouteros/main.go                # dev-only fake RouterOS REST server (Docker tests/screenshots without real creds)
internal/config/config.go(+_test)       # env parsing + validation
internal/routeros/client.go(+_test)     # REST client: Resource(), Health(), Interfaces()
internal/routeros/types.go              # parsed structs (numbers parsed from RouterOS strings)
internal/routeros/fake/fake.go          # fake REST handler shared by tests and cmd/fakerouteros
internal/routeros/testdata/*.json       # fixtures (later replaced/augmented by real captures)
internal/stats/state.go(+_test)         # in-memory state: snapshot, rates, daily buckets, settings; mutex
internal/stats/collector.go(+_test)     # poll loop, delta/rate math, WAN aggregation, 30-day pruning
internal/storage/storage.go(+_test)     # atomic JSON load/save
internal/auth/auth.go(+_test)           # session store, login/logout handlers, middleware
internal/web/server.go(+_test)          # routes, page handlers, JSON API
internal/web/templates/*.html           # layout (sidebar+topbar), login, home, network, settings
internal/web/static/{app.css,app.js,icons.svg}
Dockerfile, .dockerignore
scripts/build-image.sh                  # buildx → dist/mikroarm5-dashboards-armv5.tar
scripts/docker-smoke.sh                 # run image (arm/v5 emulated) + fake router, curl API, log responses
docs/IMPLEMENTATION.md, docs/DEPLOYMENT.md, docs/PROGRESS.md
docs/proof/                              # screenshots + logged API responses
```

## Progress & save points

- Every task ends with a commit to `main` and **no push**. The task's checkboxes in this file and the one-line entry in `docs/PROGRESS.md` are updated in that same commit.
- Long tasks (6, 7, 8) have extra mid-task commits, marked 💾.
- `docs/PROGRESS.md` format: `## Current` (task N, step M, blockers) and `## Log` (date – task – commit sha – notes).

---

## Chunk 1: Foundations

### Task 1: Scaffolding + progress file

**Files:** Create `go.mod`, `cmd/mikroarm5-dashboards/main.go` (prints version, exits), `docs/PROGRESS.md`, `.dockerignore`. Modify `.gitignore` (add `dist/`, `data/`).

- [ ] `go mod init github.com/mjaniszew/mikroarm5-dashboards`, with `go 1.27` in go.mod
- [ ] Add a minimal `main.go`. Check that `go build ./...` and `GOOS=linux GOARCH=arm GOARM=5 CGO_ENABLED=0 go build ./...` both succeed.
- [ ] Create `docs/PROGRESS.md` with the Current/Log sections
- [ ] 💾 Commit `chore: scaffold go module and progress tracking`

### Task 2: Config (TDD)

**Files:** `internal/config/config.go`, `internal/config/config_test.go`

Tests first (table-driven, using `t.Setenv`):
- defaults apply when only the required vars are set (`DASHBOARD_USER`, `DASHBOARD_PASSWORD`, `ROUTER_USER`, `ROUTER_PASSWORD`)
- a missing `DASHBOARD_USER`, `DASHBOARD_PASSWORD`, `ROUTER_USER` or `ROUTER_PASSWORD` returns an error that names the variable
- `POLL_INTERVAL=abc` returns an error, and `POLL_INTERVAL=2s` parses
- `ROUTER_SCHEME=ftp` returns an error
- `BaseURL()` returns `http://12.0.10.1/rest`

API: `func Load() (Config, error)`, plus `func (c Config) BaseURL() string`. Passwords are never logged: `Config.String()` redacts them, and a test covers this.

- [ ] Write the tests, then run `go test ./internal/config/` and confirm FAIL (undefined: Load)
- [ ] Implement, then run the tests and confirm PASS
- [ ] 💾 Commit `feat(config): env-based configuration`

### Task 3: RouterOS REST client (TDD)

**Files:** `internal/routeros/{client.go,types.go,client_test.go}`, `internal/routeros/fake/fake.go`, `internal/routeros/testdata/{resource.json,health.json,interface.json}`

Fixtures follow the RouterOS v7 REST shape, where every value is a string, e.g.
`{"cpu-load":"13","free-memory":"536870912","total-memory":"1073741824","free-hdd-space":"...","total-hdd-space":"...","uptime":"2d3h4m5s","version":"7.20 (stable)","board-name":"hEX S","architecture-name":"arm"}`.
`/system/health` is a list of `{"name":"temperature","value":"48","type":"C"}`. On some devices it's `cpu-temperature` or missing entirely.

Types:
```go
type Resource struct { CPULoad int; FreeMem, TotalMem, FreeHDD, TotalHDD uint64; Uptime time.Duration; Version, Board, Arch string }
type Health struct { TemperatureC *float64 } // nil when the device has no sensor
type Interface struct { Name, Type string; Running, Disabled bool; RxBytes, TxBytes uint64 }
type Client interface { Resource(ctx) (Resource, error); Health(ctx) (Health, error); Interfaces(ctx) ([]Interface, error) }
```

Tests against an `httptest.Server` wrapping `fake.Handler`:
- each endpoint parses its fixture correctly, including uptime `1w2d3h4m5s` → duration
- basic auth is sent, and a wrong password returns an error that wraps `ErrUnauthorized`
- a temperature of either `temperature` or `cpu-temperature` is picked up, and an empty list gives nil
- a non-JSON or 500 response returns an error, and a timeout is honoured through ctx
- `routeros.New` uses an `http.Client` with a 5s timeout

- [ ] Write the tests and fixtures, then confirm FAIL
- [ ] Implement the client and fake, then confirm PASS
- [ ] 💾 Commit `feat(routeros): REST client with fake server`

### Task 4: Storage (TDD)

**Files:** `internal/storage/{storage.go,storage_test.go}`

Tests: a save/load round trip in `t.TempDir()`; loading a missing file returns zero state and no error; loading a corrupt file returns `ErrCorrupt` and zero state; a save writes `state.json.tmp` and then renames it, so the original survives a simulated failure (temp dir made read-only).

API: `Save(dir string, v any) error`, `Load(dir string, v any) error`.

- [ ] Write the tests and confirm FAIL, then implement and confirm PASS. 💾 Commit `feat(storage): atomic JSON persistence`

## Chunk 2: Core logic

### Task 5: Stats state + collector (TDD)

**Files:** `internal/stats/{state.go,collector.go,state_test.go,collector_test.go}`

State (guarded by a mutex, JSON-serialisable, `Version int` field for future migration):
```go
type Persisted struct { Version int; Settings Settings; Daily map[string]map[string]Bytes /*iface→day→rx/tx*/; LastCounters map[string]Bytes }
type Settings struct { WANInterfaces []string }
```

Collector uses an injected `Client` and `now func() time.Time`. `Tick(ctx)` does one poll; `Run(ctx)` loops and also persists every `PERSIST_INTERVAL`.

Tests (fake client + fake clock):
- the first tick sets a baseline only: rates are 0 and no bytes are added to daily totals
- a second tick 5s later with +5,000,000 rx bytes gives a rate of 8 Mbps (1,000,000 B/s) and adds 5,000,000 to today's bucket
- a counter reset (new < last) adds the new value as the delta and never produces a negative or huge number
- a day rollover splits the bytes into the bucket of the tick's date
- buckets older than 30 days are pruned, and `Last30Days(iface)` sums the rest
- `TotalRx` sums physical interfaces only (bridge/VLAN excluded)
- `WAN()` returns `nil` when the settings list is empty; with `ether1,pppoe-out1` it sums rx/tx for those two, and unknown names are reported
- `SetSettings` trims, dedups and drops empty items from `" ether1, ,ether1,sfp1 "` → `[ether1 sfp1]`
- a router error keeps the last good snapshot, marks `Stale=true` and records `LastError`
- `Run` calls the persist function after `PERSIST_INTERVAL` (fake ticker/short interval) and once more on ctx cancel

- [ ] Write the state tests and confirm FAIL, then implement and confirm PASS. 💾 Commit `feat(stats): in-memory state and settings`
- [ ] Write the collector tests and confirm FAIL, then implement and confirm PASS. 💾 Commit `feat(stats): collector with rates, WAN aggregation, 30-day totals`

### Task 6: Auth (TDD)

**Files:** `internal/auth/{auth.go,auth_test.go}`

Tests: correct credentials on POST `/login` return 303 to `/` and set the `session` cookie (HttpOnly, SameSite=Strict, Path=/); wrong credentials return 401, re-render the form with an error and set no cookie; the middleware sends a page request without a cookie to 303 `/login` and an `/api/*` request to 401 JSON; POST `/logout` invalidates the session; sessions expire after 24h (fake clock); tokens are 32 random bytes, base64url.

- [ ] Write the tests and confirm FAIL, then implement and confirm PASS. 💾 Commit `feat(auth): session login with env credentials`

## Chunk 3: Web

### Task 7: HTTP server, API and pages (TDD)

**Files:** `internal/web/{server.go,server_test.go}`, `internal/web/templates/{layout,login,home,network,settings}.html`, `internal/web/static/*` (plain at first)

Routes: `GET /login`, `POST /login`, `POST /logout`, `GET /`, `GET /network`, `GET /settings`, `GET /static/*`, `GET /api/dashboard`, `GET /api/interfaces`, `GET|POST /api/settings`, `GET /healthz` (no auth).

JSON contracts (tests assert exact keys):
- `/api/dashboard` → `{"cpu":13,"memory":{"used":..,"total":..,"pct":50},"disk":{...},"temperatureC":48|null,"uptime":"2d3h","version":"7.20","board":"hEX S","totalRxBps":..,"wan":null|{"rxBps":..,"txBps":..,"interfaces":["ether1"]},"stale":false,"updatedAt":"RFC3339"}`
- `/api/interfaces` → `[{"name","type","running","rxBps","txBps","rx30d","tx30d"}]`, sorted by name
- `POST /api/settings` with `{"wanInterfaces":"ether1, sfp1"}` → 200 with the normalised settings plus `unknown` names, and persists right away; a body over 4KB or invalid JSON → 400

Tests (httptest with a fake collector state): every authenticated route returns 200 with the expected content-type; unauthenticated requests are redirected or get 401; each page renders its nav with the right active item; the home page leaves the WAN section out of the template data when wan is nil; settings POST round-trips. Security headers are set: `Content-Security-Policy: default-src 'self'`, `X-Frame-Options: DENY`.

Wire it all in `main.go` with signal handling (SIGTERM → persist → exit).

- [ ] API tests: confirm FAIL, implement, confirm PASS. 💾 Commit `feat(web): JSON API`
- [ ] Page/auth-routing tests: confirm FAIL, implement, confirm PASS. 💾 Commit `feat(web): pages and navigation`
- [ ] Wire `main.go` and run locally against `go run ./cmd/fakerouteros`. Manual curl check. 💾 Commit `feat: wire main`

### Task 8: UI styling to match dashboard.png

**Files:** `internal/web/static/{app.css,app.js,icons.svg}`, templates

- Layout: fixed 64px icon sidebar (Dashboard, Network, Settings; logout at the bottom), top bar with "MikroDash"-style wordmark (project name), page title, live clock, router board/identity pill with a status dot (green when fresh, amber when stale)
- Home: a "System" card with three arc gauges (CPU cyan, RAM green, storage orange, as in the screenshot) and a temperature tile; uptime, version and board line; a "Traffic" card with total RX and a rolling ~2-minute SVG line chart (client-side ring buffer); a WAN card with download/upload bars, shown only when WAN is set
- Network: dark table styled like "Top talkers", with monospace numbers, a status dot and human-readable units (Kbps/Mbps, MB/GB)
- Settings: input + save button + toast + unknown-interface warning
- Login: centred card in the same theme
- JS polls `/api/dashboard` or `/api/interfaces` every 5s. No external fonts or CDN; system monospace stack.
- Check: `go test ./...` still passes. Run the app against the fake router, take headless-Chrome screenshots of all 4 pages at 1440×900 into `docs/proof/screenshots/`, and compare them side by side with `dashboard.png`.

- [ ] Layout + login styling. 💾 Commit
- [ ] Home dashboard gauges + traffic chart. 💾 Commit
- [ ] Network + settings styling, screenshots. 💾 Commit `feat(ui): dashboard styling + screenshots`

## Chunk 4: Container, real router, docs

### Task 9: Dockerfile + Docker tests

**Files:** `Dockerfile`, `cmd/fakerouteros/main.go`, `scripts/build-image.sh`, `scripts/docker-smoke.sh`

- [ ] Write `scripts/docker-smoke.sh` first. It builds the image, starts fakerouteros on a docker network, and runs the app image with `--platform linux/arm/v5`, `-v` for a temp data dir and short `PERSIST_INTERVAL=20s`. It asserts: `/healthz` returns 200; login works; `/api/dashboard` has non-zero rates after 2 polls; `POST /api/settings` works; `state.json` shows up in the volume within 20s and survives a container restart (settings still there). Responses are logged to `docs/proof/api/*.json`. Run it and confirm FAIL (no Dockerfile).
- [ ] Write the `Dockerfile` (as in Key decisions) and `build-image.sh` (`docker buildx build --platform linux/arm/v5 --output type=docker,dest=dist/mikroarm5-dashboards-armv5.tar .`). Check the image size is under 15MB.
- [ ] Run the smoke test and confirm PASS. 💾 Commit `build: armv5 docker image + smoke test`

### Task 10: Real-router verification (temporary REST user from the session, passed via `ROUTER_USER`/`ROUTER_PASSWORD`)

- [x] Check the device facts via `/rest/system/resource` (done 2026-12-11: `architecture-name=arm`, `cpu-count=2`, board `hEX S`, RouterOS `7.25.3`, 512 MB RAM, 128 MB disk)
- [ ] Capture real responses into `internal/routeros/testdata/real/*.json` (scrubbed of serials/MACs) and add tests that parse them. Fix any parsing differences test-first.
- [ ] Run the armv5 image locally (emulated) against 12.0.10.1, take screenshots with real data and log API responses to `docs/proof/`. 💾 Commit
- [ ] Deploy on the hEX S (container package, veth, mount `/data`, envs). The user does this by following `docs/DEPLOYMENT.md`, or I do it if given admin access. Afterwards, confirm the UI is reachable and `state.json` is written to the router disk after 10 min. 💾 Commit the proof.

### Task 11: Documentation

**Files:** `docs/IMPLEMENTATION.md` (architecture, packages, data flow, API contracts, persistence, rate math, config table), `docs/DEPLOYMENT.md` (RouterOS v7 container setup: enable container mode, veth/bridge/NAT, mounts, envs, `/container add file=...tar`, creating the read-only `mikroarm5` user with `api,read,rest-api` policy and enabling the `www` service restricted to the container subnet, upgrades), `README.md` (quick start). Update `docs/PROGRESS.md` to "done".

- [ ] Check every documented RouterOS command against the current (2026) MikroTik docs
- [ ] 💾 Commit `docs: implementation and deployment guides`
- [ ] Final: run `go test ./... -race`, `go vet ./...` and the smoke test; request a code review (superpowers:requesting-code-review); hand off without pushing.

## Open questions for review

1. **Total RX:** use physical interfaces only (recommended, avoids double counting) or literally every interface?
2. **Screenshot widgets** outside the spec (connections, top talkers, WireGuard, latency): leave them out (recommended) or add some?
3. **Deployment:** the REST credentials are resolved (temporary user). Will you deploy onto the hEX S yourself using `docs/DEPLOYMENT.md`, or give me admin access?
4. ~~Architecture~~ resolved: the router reports `architecture-name=arm`, so the `GOARM=5` build is compatible.
