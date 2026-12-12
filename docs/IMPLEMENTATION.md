# Implementation guide

mikroarm5-dashboards is a stdlib-only Go 1.27 web application (no third-party modules) that polls the RouterOS REST API of the router it runs on and renders three dashboards. It is built as a `FROM scratch` linux/arm/v5 image (about 10 MB) for MikroTik devices such as the hEX S (E60iUGS, `architecture-name=arm`).

## Architecture and data flow

```
 RouterOS (host)                       container (this app, one process)
 +-------------------+   HTTP GET    +----------------------------------------------+
 | /rest/system/...  | <------------ | routeros.HTTPClient (Basic auth, 5 s timeout) |
 | /rest/interface   |   every       |        |                                      |
 +-------------------+   POLL_INTERVAL        v                                      |
                                      | stats.Collector --apply()--> stats.State     |
                                      |   (deltas, buckets)        (mutex, in memory)|
                                      |        |  every PERSIST_INTERVAL,            |
                                      |        |  SIGTERM, settings save             |
                                      |        v                         ^           |
                                      | storage.Save --> /data/state.json |          |
                                      |                                  | Snapshot  |
 Browser --HTTP :8080--> web.Server --+-- auth.Manager (cookie sessions)--+           |
   login, pages, /api/*               +----------------------------------------------+
```

Startup (`cmd/mikroarm5-dashboards/main.go`): load config, load `state.json` (corrupt file is logged and ignored, other errors are fatal), start the collector goroutine and the HTTP server, wait for SIGINT/SIGTERM, shut the server down with a 5 s grace, stop the collector (which persists once more on exit). `-version` prints the build version.

## Packages

| Package | Responsibility |
|---|---|
| `cmd/mikroarm5-dashboards` | Wiring, signal handling, JSON slog logging to stdout. Embeds `time/tzdata` so `TZ` works in the scratch image. |
| `cmd/fakerouteros` | Dev-only fake RouterOS REST server (flags `-listen :18080 -user admin -pass admin`). Used by local dev and the smoke test. |
| `internal/config` | Reads and validates environment variables; collects all errors; `String()` redacts passwords. |
| `internal/routeros` | GET-only REST client (`/system/resource`, `/system/health`, `/interface`, `/system/identity`). RouterOS returns all values as strings, parsed here. `ErrUnauthorized` for 401/403. Temperature preference: `cpu-temperature`, then `temperature`, then any name containing `temperature`; absent sensor means no temperature. `fake/` is the in-process fake, `testdata/real` holds scrubbed real responses. |
| `internal/stats` | `State` (mutex-guarded persisted data plus latest `Snapshot`) and `Collector` (poll loop, rate and bucket math, WAN aggregation, persistence triggers). |
| `internal/storage` | Atomic JSON persistence: write `state.json.tmp`, fsync, rename. |
| `internal/auth` | Constant-time credential check against env credentials, in-memory sessions (24 h), middleware (redirect to `/login` for pages, 401 JSON for `/api/*`). |
| `internal/web` | Routes, JSON API, HTML templates and static assets (all `go:embed`), security headers. |

## HTTP surface

| Method and path | Auth | Purpose |
|---|---|---|
| `GET /healthz` | no | Returns `ok`; used by the smoke test. |
| `GET /login`, `POST /login`, `POST /logout`, `GET /static/*` | no | Login form, session handling, embedded assets. |
| `GET /`, `/network`, `/settings` | yes | HTML pages. |
| `GET /api/dashboard` | yes | Dashboard snapshot. |
| `GET /api/interfaces` | yes | Interface table. |
| `GET /api/settings` | yes | WAN list. |
| `POST /api/settings` | yes | Save WAN list; requires `Content-Type: application/json`, body limited. |

All `/api/*` responses use `Cache-Control: no-store`. Unauthenticated `/api/*` requests get `401`.

### API contracts

Real examples captured from a hEX S are in `docs/proof/api/real/`.

`GET /api/dashboard`:

```json
{
  "identity": "hEXer", "board": "hEX S", "version": "7.25.3", "uptime": "2h18m32s",
  "cpu": 0, "cpuCount": 2,
  "memory": {"used": 92655616, "total": 536870912, "pct": 17},
  "disk":   {"used": 25624576, "total": 134217728, "pct": 19},
  "temperatureC": 52,
  "totalRxBps": 4415549.5,
  "totalTxBps": 4398112.3,
  "wan": {"rxBps": 1998016.5, "txBps": 2398259.3, "interfaces": ["wan_eth1"], "unknown": []},
  "stale": false, "lastError": "", "updatedAt": "2026-12-11T20:10:36Z"
}
```

`temperatureC` is `null` when the router reports no sensor. `wan` is `null` (section hidden) when the WAN list is empty. `unknown` lists configured names that do not exist on the router. `stale` is true when the last poll failed (data shown is the previous snapshot) and `lastError` carries the reason; the UI shows a stale pill. Rates are bits per second.

`GET /api/interfaces` (sorted by name):

```json
[{"name": "ether3_ap", "type": "ether", "running": true, "physical": true,
  "rxBps": 49371.2, "txBps": 1967019.3, "rx30d": 575907, "tx30d": 33037420}]
```

`rx30d`/`tx30d` are bytes.

`GET /api/settings` and `POST /api/settings` (body `{"wanInterfaces": "wan_eth1, ether2"}`):

```json
{"wanInterfaces": "wan_eth1", "unknown": []}
```

Names are split on commas, trimmed and de-duplicated. Unknown names are kept and reported, not rejected.

## Persistence format

`/data/state.json`, version 1:

```json
{
  "version": 1,
  "settings": {"wanInterfaces": ["wan_eth1"]},
  "daily": {"ether3_ap": {"2026-12-10": {"rx": 123, "tx": 456}, "2026-12-11": {"rx": 1, "tx": 2}}},
  "lastCounters": {"ether3_ap": {"rx": 987654321, "tx": 123456789}},
  "lastUptimeSeconds": 6418,
  "countersAt": "2026-12-11T12:00:00Z"
}
```

Written atomically every `PERSIST_INTERVAL` (default 10 min), on SIGTERM/SIGINT, and immediately after a settings save. Between writes up to one interval of bucket data can be lost on a hard power loss (a router reboot normally stops the container gracefully). Everything else (rates, snapshot, sessions) lives only in memory. `lastUptimeSeconds` and `countersAt` are optional (older files load fine) and are used for reboot detection.

Saving writes a unique temp file (`state-*.tmp`, created in the data dir), fsyncs it, renames it over `state.json` and fsyncs the directory. Saves are serialised by a mutex in storage and in the collector (`PersistNow` is called from the collector goroutine and from `POST /api/settings`). If `state.json` is corrupt at startup it is renamed to `state.json.corrupt-<unix>` and the app starts with fresh state.

## Rate math and 30-day buckets

- Poll every `POLL_INTERVAL`. For each interface, `delta = current - lastCounter`. If `current < lastCounter` the counter was reset (router reboot, interface recreated) and the new value itself is counted as the delta.
- Rate in bits per second = `delta * 8 / seconds since previous poll`. The first poll after start reports a rate of 0 because there is no previous tick.
- An interface with no stored last counter is only a baseline: no rate, no bytes.
- After an app restart, persisted counters are used, so traffic that flowed while the app was down is added to the day of the first poll.
- Deltas are added to the daily bucket keyed `YYYY-MM-DD` in the process-local timezone (`TZ`). The day rolls over at local midnight, so set `TZ` (for example `Europe/Warsaw`); the default is UTC in the scratch image.
- Buckets older than 30 days (today plus the 29 previous days) are pruned on each poll. `rx30d`/`tx30d` are sums of the remaining buckets. History of an interface that disappeared stays until it ages out.
- `totalRxBps` / `totalTxBps` sum the rx / tx rates of physical interfaces only (types `ether`, `wlan`, `wifi`, `lte`), so VLANs, bridges, tunnels and veths do not double count. Rates are from the router's point of view: RX total is everything entering the router on any physical port (WAN downloads, LAN uploads, inter-LAN traffic) and TX total everything leaving it. WAN rx/tx sums the interfaces named in the WAN list (any type).
- Reboot detection: if the router uptime drops below the previous poll's uptime, or, on the first poll after an app restart, is shorter than the time since the persisted counters were recorded (`countersAt`, 5s tolerance), the router rebooted and counters restarted, so the raw current values are the deltas (even if they already exceed the old counters).
- Counters of interfaces absent from a poll are dropped from `lastCounters`; if the interface returns it is baseline-only. Its daily history stays until it ages out.
- `/system/health` and `/system/identity` failures are non-fatal: the poll still succeeds (temperature is nil, identity keeps its last value). Unparseable health entries are skipped. Identity is fetched on the first poll and then every 12th poll; `/interface` is requested with `.proplist` to reduce router load.
- A failed poll (resource or interfaces) keeps the previous snapshot, sets `stale` and `lastError`, and does not touch counters or buckets.

## Configuration

| Variable | Required | Default | Notes |
|---|---|---|---|
| `DASHBOARD_USER`, `DASHBOARD_PASSWORD` | yes | - | Dashboard login. |
| `ROUTER_USER`, `ROUTER_PASSWORD` | yes | - | RouterOS REST account (read-only group). |
| `ROUTER_ADDRESS` | no | `192.168.88.1` | Host (and optional port) of the router as seen from the container, for example the veth gateway/bridge IP. |
| `ROUTER_SCHEME` | no | `http` | `http` or `https`. |
| `LISTEN_ADDR` | no | `:8080` | |
| `DATA_DIR` | no | `/data` | Holds `state.json`. |
| `POLL_INTERVAL` | no | `5s` | Go duration, must be > 0. |
| `PERSIST_INTERVAL` | no | `10m` | Go duration, must be > 0. |
| `TZ` | no | UTC | IANA name; tzdata is embedded. Decides daily bucket rollover. |

Invalid configuration prints all errors and exits with code 1.

## UI notes

- Server-rendered Go templates plus one `app.css` (about 12 KB) and one `app.js` (about 14 KB), all embedded in the binary. No external fonts, CDNs or frameworks; gauges, chart and bars are inline SVG built by `app.js`.
- Pages poll `/api/dashboard` or `/api/interfaces` periodically with `fetch` and update in place. A 401 sends the browser to `/login`.
- Security headers on every response: `Content-Security-Policy: default-src 'self'; img-src 'self' data:`, `X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`. There is no inline script or style, which the CSP requires.
- Session cookie `session`: random token, `HttpOnly`, `SameSite=Strict`, 24 h, kept in memory (all users must log in again after a restart). No `Secure` flag because the app speaks plain HTTP on the LAN.
- Screenshots: `docs/proof/screenshots/` (fake router) and `docs/proof/screenshots/real/` (real hEX S).

## Testing strategy

- `go test ./... -race` and `go vet ./...`: unit tests for config, client (against real scrubbed fixtures and a fake server), storage, collector math (resets, baselines, restarts, day rollover, pruning, physical-only total, WAN), auth and the HTTP layer.
- `./scripts/docker-smoke.sh`: builds the image, runs it under QEMU `linux/arm/v5` against `cmd/fakerouteros`, and asserts healthz, login, non-zero rates, settings save, `state.json` written and surviving a restart. Output goes to `docs/proof/api/`.
- Real-router verification (task 10): the armv5 image run against a real RouterOS 7.25.3 hEX S; evidence in `docs/proof/api/real/` and `docs/proof/screenshots/real/`.
- `./scripts/build-image.sh` produces `dist/mikroarm5-dashboards-armv5.tar` (classic `docker save` layout via `scripts/to-classic-archive.py`, because RouterOS handles the hybrid OCI/docker archive from modern buildx inconsistently) and `dist/mikroarm5-dashboards-armv5-oci.tar` (raw buildx output, fallback).

## Known limitations and future work

- Login throttling: after 5 failed logins within 15 minutes a client IP gets `429` until the window expires; each failed attempt also costs ~300ms. State is in memory (max 1024 IPs) and keyed by the connection's remote address, so behind a reverse proxy all clients share one IP. One shared dashboard account; expose only on the LAN.
- No guard against router clock jumps: the hEX S has no RTC, so a large forward jump (e.g. a bad NTP answer) would prune every daily bucket older than the new "today − 29 days", and a clock in the past puts bytes into a bogus day.
- Uptime is shown in Go duration format (`123h4m5s`) rather than RouterOS style (`5d3h4m5s`).
- The session cookie has no `Secure` flag. That's correct for plain HTTP on the LAN; add it if the app is ever served behind HTTPS.
- Sessions are in memory and lost on restart.
- REST traffic to the router is plain HTTP by default (inside the router, but unencrypted). Use `www-ssl` with `ROUTER_SCHEME=https` for a stronger setup. The router certificate is not checked against any certificate authority (RouterOS uses self-signed certificates), so HTTPS gives encryption but not protection against an active man-in-the-middle; the connection is only refused if the router presents no certificate.
- Rates are averages between polls; the dashboard traffic chart is built in the browser from polled values and is not persisted.
- Up to `PERSIST_INTERVAL` of bucket data is lost on abrupt power loss.
- 30-day totals count only traffic seen while the app runs, plus the delta since last persisted counters after a restart.
- Possible future work: IPv6/VRF specifics, per-interface history graphs, `Secure` cookie when behind TLS, optional read-only mode without persisted settings.
