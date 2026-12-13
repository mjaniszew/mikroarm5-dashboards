# Implementation guide

mikroarm5-dashboards is a stdlib-only Go 1.27 web application (no third-party modules) that polls the RouterOS REST API of the router it runs on and renders five pages (dashboard, network, clients, system, settings). It is built as a `FROM scratch` linux/arm/v5 image (about 10 MB) for MikroTik devices such as the hEX S (E60iUGS, `architecture-name=arm`).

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
| `cmd/seedhistory` | Dev-only tool: writes a `state.json` with 30 days of synthetic resource history (flags `-dir` (required), `-days 30`, `-step 5s`) for screenshots and manual UI checks. Not in the Docker image. |
| `internal/config` | Reads and validates environment variables; collects all errors; `String()` redacts passwords. |
| `internal/routeros` | GET-only REST client (`/system/resource`, `/system/health`, `/interface`, `/system/identity`, plus the seven client tables listed under "Connected clients"). RouterOS returns all values as strings, parsed here. `ErrUnauthorized` for 401/403. Temperature preference: `cpu-temperature`, then `temperature`, then any name containing `temperature`; absent sensor means no temperature. `fake/` is the in-process fake (`Advance()` also varies CPU, free memory and free disk), `testdata/` holds scrubbed real responses. |
| `internal/stats` | `State` (mutex-guarded persisted data plus latest `Snapshot`) and `Collector` (poll loop, rate and bucket math, WAN aggregation, persistence triggers). `clients.go` holds the pure client merge (`mergeClients`) and the connection-tracking accounting (`attribute`). `history.go` holds the resource history series (`History`, `Series`, `Point`). |
| `internal/storage` | Atomic JSON persistence: write a unique `state-*.tmp`, fsync, rename over `state.json`, fsync the directory. |
| `internal/auth` | Constant-time credential check against env credentials, in-memory sessions (24 h), middleware (redirect to `/login` for pages, 401 JSON for `/api/*`). |
| `internal/web` | Routes, JSON API, HTML templates and static assets (all `go:embed`), security headers, login throttling (`limiter.go`). |

## HTTP surface

| Method and path | Auth | Purpose |
|---|---|---|
| `GET /healthz` | no | Returns `ok`; used by the smoke test. |
| `GET /login`, `POST /login`, `POST /logout`, `GET /static/*` | no | Login form, session handling, embedded assets. |
| `GET /`, `/network`, `/clients`, `/system`, `/settings` | yes | HTML pages. |
| `GET /api/dashboard` | yes | Dashboard snapshot. |
| `GET /api/interfaces` | yes | Interface table. |
| `GET /api/clients` | yes | Connected clients, split into wired and wireless. |
| `GET /api/system/history` | yes | CPU, memory and disk history (daily, weekly, monthly averages). |
| `GET /api/settings` | yes | WAN and wireless AP lists. |
| `POST /api/settings` | yes | Save WAN and/or wireless AP list; requires `Content-Type: application/json`, body limited. |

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
  "clients": {"wired": 7, "wireless": 7},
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

`clients` holds the lengths of the two lists in `/api/clients` and drives the home "Connected clients" tile.

`GET /api/clients`:

```json
{
  "wired": [{"mac": "02:00:00:00:00:02", "name": "client-2", "ip": "12.0.10.250",
             "interface": "ether4_sw_biuro", "vlan": 10, "ssid": "",
             "rxBps": 50124.8, "txBps": 16719.5, "rx30d": 227362, "tx30d": 953298}],
  "wireless": [{"mac": "02:00:00:00:00:08", "name": "client-5", "ip": "12.0.1.248",
                "interface": "ether3_ap", "vlan": null, "ssid": "",
                "rxBps": 5345285.1, "txBps": 53329.0, "rx30d": 22410669, "tx30d": 465740}],
  "stale": false, "error": "", "updatedAt": "2026-12-12T20:12:06Z"
}
```

`vlan` is `null` when the client is not on a VLAN interface. `name` and `ssid` are empty strings when unknown (the UI shows `-`). Rates are bits per second and `rx30d`/`tx30d` are bytes, all from the client's point of view (`rx` = IN = download to the client). Each list is sorted by name (case-insensitive, named clients first), then by IP. `stale` is true when the last client poll failed; the lists are then the previous ones and `error` carries the reason, and the page shows a banner. The MAC is used as the row key; it is not shown as a column.

`GET /api/system/history`:

```json
{
  "daily":   {"step": 300,  "window": 86400,   "points": [{"t": 1797159300, "cpu": 3.4, "mem": 92655616, "disk": 25624576}]},
  "weekly":  {"step": 1800, "window": 604800,  "points": [{"t": 1797157800, "cpu": 2.9, "mem": 92401664, "disk": 25624576}]},
  "monthly": {"step": 7200, "window": 2592000, "points": [{"t": 1797156000, "cpu": 3.1, "mem": 92303360, "disk": 25620480}]},
  "memTotal": 536870912, "diskTotal": 134217728,
  "stale": false, "updatedAt": "2026-12-13T10:55:12Z"
}
```

`t` is the bucket start (unix seconds, UTC-aligned), `cpu` the average load in % (one decimal), `mem`/`disk` the average used bytes. Points are sorted by `t`; `points` is `[]` (never `null`) when there is no data yet. `memTotal`/`diskTotal` are the totals from the last sample (0 before the first). `stale`/`updatedAt` mirror `/api/dashboard` (`updatedAt` is `""` before the first successful poll). The System page reloads it every 60 s.

`GET /api/settings` and `POST /api/settings` (body `{"wanInterfaces": "wan_eth1, ether2", "wirelessInterfaces": "ether3_ap"}`):

```json
{"wanInterfaces": "wan_eth1", "unknown": [], "wirelessInterfaces": "ether3_ap", "unknownWireless": []}
```

Both body fields are optional; an omitted field keeps its current value. Names are split on commas, trimmed and de-duplicated. Unknown names are kept and reported (`unknown` for WAN, `unknownWireless` for wireless), not rejected.

## Persistence format

`/data/state.json`, version 1:

```json
{
  "version": 1,
  "settings": {"wanInterfaces": ["wan_eth1"], "wirelessInterfaces": ["ether3_ap"]},
  "daily": {"ether3_ap": {"2026-12-10": {"rx": 123, "tx": 456}, "2026-12-11": {"rx": 1, "tx": 2}}},
  "clientDaily": {"02:00:00:00:00:08": {"2026-12-12": {"rx": 22410669, "tx": 465740}}},
  "clientPorts": {"02:00:00:00:00:08": {"port": "ether3_ap", "day": "2026-12-12"}},
  "lastCounters": {"ether3_ap": {"rx": 987654321, "tx": 123456789}},
  "lastUptimeSeconds": 6418,
  "countersAt": "2026-12-11T12:00:00Z",
  "resourceHistory": {
    "daily":   {"step": 300,  "window": 86400,   "points": [{"t": 1797159300, "n": 60, "c": 204, "m": 5559336960, "d": 1537474560}]},
    "weekly":  {"step": 1800, "window": 604800,  "points": [{"t": 1797157800, "n": 360, "c": 1044, "m": 33264599040, "d": 9224847360}]},
    "monthly": {"step": 7200, "window": 2592000, "points": [{"t": 1797156000, "n": 660, "c": 2046, "m": 60920217600, "d": 16909516800}]},
    "memTotal": 536870912, "diskTotal": 134217728
  }
}
```

Written atomically every `PERSIST_INTERVAL` (default 10 min), on SIGTERM/SIGINT, and immediately after a settings save. Between writes up to one interval of bucket data can be lost on a hard power loss (a router reboot normally stops the container gracefully). Everything else (rates, snapshot, sessions) lives only in memory. `lastUptimeSeconds` and `countersAt` are optional (older files load fine) and are used for reboot detection. `clientDaily` (per-client daily buckets keyed by MAC, client point of view) `clientPorts` (last bridge port per MAC and the day it was seen) and `settings.wirelessInterfaces` are optional too and omitted when empty, so files from before the clients feature still load and `version` stays 1. Connection-tracking counters are not persisted. `resourceHistory` is optional as well: files without it load with an empty history, so `version` stays 1. Its points store the sample count `n` and the sums `c` (CPU %), `m` (used memory bytes) and `d` (used disk bytes) of each bucket (see "Resource history").

Saving writes a unique temp file (`state-*.tmp`, created in the data dir), fsyncs it, renames it over `state.json` and fsyncs the directory. Saves are serialised by a mutex in storage and in the collector (`PersistNow` is called from the collector goroutine and from `POST /api/settings`). If `state.json` is corrupt at startup it is renamed to `state.json.corrupt-<unix>` and the app starts with fresh state.

## Rate math and 30-day buckets

- Poll every `POLL_INTERVAL`. For each interface, `delta = current - lastCounter`. If `current < lastCounter` the counter was reset (router reboot, interface recreated) and the new value itself is counted as the delta.
- Rate in bits per second = `delta * 8 / seconds since previous poll`. The first poll after start reports a rate of 0 because there is no previous tick.
- An interface with no stored last counter is only a baseline: no rate, no bytes.
- After an app restart, persisted counters are used, so traffic that flowed while the app was down is added to the day of the first poll.
- Deltas are added to the daily bucket keyed `YYYY-MM-DD` in the process-local timezone (`TZ`). The day rolls over at local midnight, so set `TZ` (for example `Europe/Warsaw`); the default is UTC in the scratch image.
- Buckets older than 30 days (today plus the 29 previous days) are pruned on each poll. `rx30d`/`tx30d` are sums of the remaining buckets. History of an interface that disappeared stays until it ages out.
- `totalRxBps` / `totalTxBps` sum the rx / tx rates of physical interfaces only (types `ether`, `wlan`, `wifi`, `lte`), so VLANs, bridges, tunnels and veths do not double count. Rates are from the router's point of view: IN total (`totalRxBps`) is everything entering the router on any physical port (WAN downloads, LAN uploads, inter-LAN traffic) and OUT total (`totalTxBps`) everything leaving it. WAN IN/OUT (`rx`/`tx`) sums the interfaces named in the WAN list (any type).
- Reboot detection: if the router uptime drops below the previous poll's uptime, or, on the first poll after an app restart, is shorter than the time since the persisted counters were recorded (`countersAt`, 5s tolerance), the router rebooted and counters restarted, so the raw current values are the deltas (even if they already exceed the old counters).
- Counters of interfaces absent from a poll are dropped from `lastCounters`; if the interface returns it is baseline-only. Its daily history stays until it ages out.
- `/system/health` and `/system/identity` failures are non-fatal: the poll still succeeds (temperature is nil, identity keeps its last value). Unparseable health entries are skipped. Identity is fetched on the first poll and then every 12th poll; `/interface` is requested with `.proplist` to reduce router load.
- A failed poll (resource or interfaces) keeps the previous snapshot, sets `stale` and `lastError`, and does not touch counters or buckets.

## Connected clients

Each poll also calls `Client.Clients()`, which makes seven GETs (all with `.proplist`):

| REST path | Used fields | Notes |
|---|---|---|
| `/ip/dhcp-server/lease` | `mac-address`, `active-mac-address`, `address`, `active-address`, `host-name`, `comment`, `status`, `server`, `active-server`, `disabled` | Name, IP and DHCP server. Leases have no bridge-port property (WinBox derives its "Bridge Port" column from the bridge host table). |
| `/ip/dhcp-server` | `name`, `interface` | Maps a lease's server to the interface it serves (`lan_bridge`, `vlan10`, ...), used for the VLAN. |
| `/ip/arp` | `address`, `mac-address`, `interface`, `status`, `complete`, `invalid`, `disabled` | `interface` is the L3 interface (`lan_bridge`, `vlan10`, ...), used only for the VLAN of clients without a lease. |
| `/interface/bridge/host` | `mac-address`, `on-interface`, `interface`, `vid`, `local`, `invalid`, `disabled` | `on-interface` is the physical port. One MAC can appear once per `vid`. `local=true` entries are the router's own MACs. Entries age out when a device is idle. |
| `/interface/vlan` | `name`, `vlan-id` | Maps `vlan10` to `10`. |
| `/interface/wifi/registration-table` | `mac-address`, `interface`, `ssid` | Empty on routers without a radio or CAPsMAN. A 4xx (package missing) is treated as an empty list. |
| `/ip/firewall/connection` | `.id`, `src-address`, `reply-src-address`, `orig-bytes`, `repl-bytes` | Per-client traffic. `orig-bytes` already includes FastTracked bytes. Addresses can be `ip` or `ip:port`; the port is stripped. |

Merge rules (`mergeClients`, pure function, keyed by MAC):

- **Identity:** the MAC address, so 30-day history follows a device across IP changes.
- **Bound leases are primary:** every lease with `status=bound` and an address is a connected client (IP = `active-address`, server = `active-server`, else `server`). Non-bound leases are used only for the name of an ARP-only client.
- **Static-IP clients:** an ARP entry that is complete with status `reachable`/`delay`/`probe`/`stale`, whose IP is not a bound lease IP and whose MAC is not already a lease client, is a client only if the MAC has a bridge port (current host entry or remembered) or a Wi-Fi registration. WAN gateways and other neighbours without a bridge port (e.g. `192.168.0.1` on `lte1`) and bridge MACs without any IP are not listed.
- **Name:** lease `comment`, else lease `host-name`, else empty.
- **Interface (bridge port only):** Wi-Fi registration `interface`, else the current bridge host `on-interface`, else the remembered port, else empty (`-`). With several host entries: the one whose `vid` matches the client's VLAN, else the lowest `vid`, else the first. Host entries whose port is a bridge (`/interface` type `bridge`, from the same poll) and local entries are ignored, and the ARP L3 interface is never used.
- **Remembered ports:** on each successful client poll the current host port of every MAC (same `vid` preference) is stored in `clientPorts` with today's date. Entries not seen for 30 days are pruned before the merge.
- **VLAN:** `vlan-id` of the lease's DHCP server interface when that is a `/interface/vlan`; for ARP-only clients, of the ARP interface. Otherwise `null`.
- **Wireless vs wired:** wireless if the MAC is in the Wi-Fi registration table or its interface (current or remembered port) is in the "Wireless Access Point interfaces" setting; otherwise wired.
- **Wi-Fi name:** `ssid` from the registration table; empty for clients behind a standalone AP, which the router cannot know about.

Traffic attribution (`attribute`, called from `Collector.applyClients`):

- Per connection (keyed by `.id` plus both endpoints, because RouterOS reuses `.id` values): `delta = current - last`. A new connection counts its full bytes; a counter drop counts the current value.
- Strip the port from `src-address`. If that IP belongs to a client, the client's OUT (tx) += orig delta and IN (rx) += repl delta (connections the client started).
- Strip the port from `reply-src-address`. If that IP is a different client (dst-nat, inter-VLAN, inbound), its IN (rx) += orig delta and OUT (tx) += repl delta.
- The first successful client poll after start, and the first after a router reboot, is baseline only: no bytes, rate 0. Rates are `bytes * 8 / seconds since previous poll`.
- Deltas go into `clientDaily` (same `YYYY-MM-DD` local-day buckets and 30-day pruning as interfaces) and are saved with the rest of the state.

Failure handling: if any client table fails (except a 4xx from the Wi-Fi table), `Clients()` returns an error. The collector logs it, keeps the hardware/interface snapshot, keeps the previous client list and sets the client error (`stale`/`error` in `/api/clients`).

Router load: seven extra GETs per poll. Only the connection table grows with traffic (about 170 B per entry; 55 entries were 9 KB on the test router).

## Resource history

The System page shows CPU, memory and disk graphs like RouterOS Graphing (`/tool/graphing/resource`), but the data is collected by the app:

- **Why own sampling:** RouterOS does not expose its graph history through the API. `/rest/tool/graphing` returns only `page-refresh`/`store-every`, `/rest/tool/graphing/resource` returns only the rule settings (allowed addresses, `store-on-disk`), and the `/graphs/` web pages serve only rendered GIF images. Graphing therefore does not need to be enabled on the router.
- **Source:** every successful poll (`Collector.apply`) adds one `/system/resource` sample: `cpu-load` (clamped to 0-100), used memory `total-memory - free-memory` and used disk `total-hdd-space - free-hdd-space` (0 if free > total). A failed poll records nothing, so the graph shows a gap. No extra REST calls.
- **Series:** three independent series, each fed with every sample, so none is derived from another and an open bucket survives a restart:

  | Series | Step (bucket) | Window | Max points |
  |---|---|---|---|
  | daily | 5 min (300 s) | 24 h | 288 |
  | weekly | 30 min (1800 s) | 7 d | 336 |
  | monthly | 2 h (7200 s) | 30 d | 360 |

- **Bucket model:** a point holds the bucket start `t`, the sample count `n` and the sums of CPU, memory and disk. A sample in the last bucket increments `n` and the sums; a later bucket appends a new point. Averages are computed only when viewed (`sum / n`, CPU rounded to one decimal), so open buckets average exactly.
- **Alignment:** `t = unix - unix % step` on the UTC epoch. 2 h buckets therefore start at odd local hours in UTC+1, which is harmless.
- **Pruning and view filtering:** on every sample, points with `t <= now - window` are dropped. The API view also skips points outside `(now - window, now]` (older than the window or dated in the future) and points with `n = 0`, so a history loaded after a long downtime shows only what is still in range.
- **Clock correction:** the hEX S has no RTC, so the clock can jump back after NTP sync. If a sample falls more than 2 steps before the last bucket, the clock is treated as corrected: all buckets at or after the sample's bucket are dropped (the "future" points), older history is kept and the sample is recorded normally. A backward jump of up to 2 steps is jitter and the sample is ignored for that series.
- **Import sanitizing:** when `state.json` is loaded, a series whose `step`/`window` differs from the current ones is reset, and points with `n = 0`, a `t` not aligned to the step, or not strictly increasing `t` are dropped. Points with `t <= newest t - window` are dropped too, and each series keeps at most `window / step` points (the newest).
- **Footprint:** at most 984 points (288 + 336 + 360), about 40 KB in RAM and about 65 KB in `state.json`. It is saved with the rest of the state every `PERSIST_INTERVAL` (default 10 min), so up to one interval can be lost on power loss.
- **UI:** nine inline SVG area charts (CPU 0-100 %, memory and disk from 0 to the total in bytes) with max/average/current like RouterOS (bytes and % for memory and disk). The line breaks where two points are more than 1.5 steps apart (app down or router unreachable). An empty series shows "Collecting data…".

## Configuration

| Variable | Required | Default | Notes |
|---|---|---|---|
| `DASHBOARD_USER`, `DASHBOARD_PASSWORD` | yes | - | Dashboard login. |
| `ROUTER_USER`, `ROUTER_PASSWORD` | yes | - | RouterOS REST account (read-only group). |
| `ROUTER_ADDRESS` | no | `192.168.88.1` | Host (and optional port) of the router as seen from the container, for example the veth gateway/bridge IP. |
| `ROUTER_SCHEME` | no | `http` | `http` or `https`. |
| `ROUTER_INSECURE_TLS` | no | `false` | Skip certificate verification (self-signed `www-ssl`). |
| `LISTEN_ADDR` | no | `:8080` | |
| `DATA_DIR` | no | `/data` | Holds `state.json`. |
| `POLL_INTERVAL` | no | `5s` | Go duration, must be > 0. |
| `PERSIST_INTERVAL` | no | `10m` | Go duration, must be > 0. Also covers the resource history. The `compose.yaml` fallback is `10m` too (`POLL_INTERVAL` fallback `5s`); values set in the shell or with `docker run -e` take effect. |
| `TZ` | no | UTC | IANA name; tzdata is embedded. Decides daily bucket rollover. |

Invalid configuration prints all errors and exits with code 1.

## UI notes

- Server-rendered Go templates plus one `app.css` and one `app.js` (size budget 15 KB and 20 KB, enforced by `TestStaticAssetBudget`), all embedded in the binary. No external fonts, CDNs or frameworks; gauges, chart and bars are inline SVG built by `app.js`.
- Pages poll `/api/dashboard`, `/api/interfaces`, `/api/clients` or `/api/system/history` (every 60 s) periodically with `fetch` and update in place. A 401 sends the browser to `/login`.
- Security headers on every response: `Content-Security-Policy: default-src 'self'; img-src 'self' data:`, `X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`. There is no inline script or style, which the CSP requires.
- Session cookie `session`: random token, `HttpOnly`, `SameSite=Strict`, 24 h, kept in memory (all users must log in again after a restart). No `Secure` flag because the app speaks plain HTTP on the LAN.
- Screenshots: `docs/proof/screenshots/` (fake router) and `docs/proof/screenshots/real/` (real hEX S).

## Testing strategy

- `go test ./... -race` and `go vet ./...`: unit tests for config (including `POLL_INTERVAL`/`PERSIST_INTERVAL` from env and their use by the collector), client (against real scrubbed fixtures and a fake server), storage, collector math (resets, baselines, restarts, day rollover, pruning, physical-only total, WAN), auth and the HTTP layer. Resource history tests (`internal/stats/history_test.go`, `state_test.go`, `collector_test.go`) cover averaging within a bucket, bucket boundaries, window pruning and view filtering, CPU rounding and clamping, clock correction (small jitter, long jumps, jumps beyond the window), bounded size over a long run, persist round-trips, import of old files and sanitizing (including stale and oversized series), `stale`/`updatedAt` reported by `History`, and that a failed poll records no sample. `internal/web/server_test.go` covers `/api/system/history` (with data and empty), the System page with nine graphs, the JS renderer, and `TestStaticAssetBudget` (`app.js` <= 20 KB, `app.css` <= 15 KB). `cmd/seedhistory/main_test.go` checks the seeded data.
- `./scripts/docker-smoke.sh`: builds the image, runs it under QEMU `linux/arm/v5` against `cmd/fakerouteros`, and asserts healthz, login, non-zero rates, settings save, wired and wireless clients with a non-zero rate, dashboard client counts matching `/api/clients`, `/api/system/history` steps 300/1800/7200 with non-zero totals and at least one daily point, `/system` rendering the graphs, `state.json` written (with `clientDaily` and `resourceHistory`), and settings (WAN and wireless) and resource history surviving a restart. Output goes to `docs/proof/api/`.
- Real-router verification (task 10): the armv5 image run against a real RouterOS 7.25.3 hEX S; evidence in `docs/proof/api/real/` and `docs/proof/screenshots/real/`.
- Screenshots with weeks of history: `go run ./cmd/seedhistory -dir <dir>` writes a `state.json` with 30 days of synthetic data (daily cycle, growing disk, a 3 h gap 4 days ago); mount that directory as `/data`.
- `./scripts/build-image.sh` produces `dist/mikroarm5-dashboards-armv5.tar` (classic `docker save` layout via `scripts/to-classic-archive.py`, because RouterOS handles the hybrid OCI/docker archive from modern buildx inconsistently) and `dist/mikroarm5-dashboards-armv5-oci.tar` (raw buildx output, fallback).

## Known limitations and future work

- Login throttling: after 5 failed logins within 15 minutes a client IP gets `429` until the window expires; each failed attempt also costs ~300ms. State is in memory (max 1024 IPs) and keyed by the connection's remote address, so behind a reverse proxy all clients share one IP. One shared dashboard account; expose only on the LAN.
- No guard against router clock jumps: the hEX S has no RTC, so a large forward jump (e.g. a bad NTP answer) would prune every daily bucket older than the new "today − 29 days", and a clock in the past puts bytes into a bogus day.
- Uptime is shown in Go duration format (`123h4m5s`) rather than RouterOS style (`5d3h4m5s`).
- The session cookie has no `Secure` flag. That's correct for plain HTTP on the LAN; add it if the app is ever served behind HTTPS.
- Sessions are in memory and lost on restart.
- REST traffic to the router is plain HTTP by default (inside the router, but unencrypted). Use `www-ssl` with `ROUTER_SCHEME=https` (and `ROUTER_INSECURE_TLS=true` for a self-signed certificate) for a stronger setup.
- Rates are averages between polls; the dashboard traffic chart is built in the browser from polled values and is not persisted.
- Up to `PERSIST_INTERVAL` of bucket data is lost on abrupt power loss.
- 30-day totals count only traffic seen while the app runs, plus the delta since last persisted counters after a restart.
- Per-client traffic comes from connection tracking, so: (1) client-to-client traffic inside the same bridge/VLAN is switched in hardware, never reaches conntrack, and is not counted; (2) the final delta of a connection that closes between two polls is lost; (3) traffic while the app is down is not counted (connection counters are kept in memory only); (4) IPv4 only.
- A client whose bridge host entry has aged out is shown with its remembered port (and as wireless when that port is in the AP setting). If its port was never seen since the app started keeping `clientPorts` (or not in the last 30 days), the interface is empty (`-`) and it counts as wired until it sends traffic again, even if it is behind a wireless AP.
- Resource history has no samples while the app is down or the router is unreachable (gaps in the graphs); unlike RouterOS Graphing it has no interface or queue graphs.
- Possible future work: IPv6/VRF specifics, per-interface history graphs, `Secure` cookie when behind TLS, optional read-only mode without persisted settings.
