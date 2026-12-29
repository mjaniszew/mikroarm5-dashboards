# Implementation guide

mikroarm5-dashboards is a stdlib-only Go 1.27 web application (no third-party modules) that polls the RouterOS REST API of the router it runs on and renders six pages (dashboard, network, clients, system, logs, settings). It is built as a `FROM scratch` linux/arm/v5 image (about 10 MB) for MikroTik devices such as the hEX S (E60iUGS, `architecture-name=arm`).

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
| `cmd/mikroarm5-dashboards` | Wiring, signal handling, JSON slog logging to stdout. `setupTLS`/`serve` pick plain HTTP or HTTPS on `LISTEN_ADDR`. Embeds `time/tzdata` so `TZ` works in the scratch image. |
| `cmd/fakerouteros` | Dev-only fake RouterOS REST server (flags `-listen :18080 -user admin -pass admin`; `-gateway-down-after <dur>` / `-gateway-up-after <dur>` mark the `wan_eth1` default routes inactive / active again after that time from start, to simulate a gateway outage; `-log-lines <n>` fills the system log with n lines (max 1000, a full buffer, so every second drops the oldest line), otherwise 30 lines are seeded; one line is added per second). Used by local dev, the smoke test and `scripts/logs-scroll-proof.mjs`. |
| `cmd/seedhistory` | Dev-only tool: writes a `state.json` with 30 days of synthetic resource and network traffic history (flags `-dir` (required), `-days 30`, `-step 5s`) for screenshots and manual UI checks. Not in the Docker image. |
| `internal/tlscert` | Certificate for `DASHBOARD_HTTPS`: loads `cert.pem` + `key.pem` from `DATA_DIR/tls` when both exist and the cert has not expired, otherwise generates a self-signed ECDSA P-256 certificate in memory (825 days, SANs `localhost`, loopback IPs, hostname and the container's IPs, not a CA). Never writes files. `ServerConfig` sets TLS 1.2 minimum. |
| `internal/config` | Reads and validates environment variables; collects all errors; `String()` redacts passwords. |
| `internal/routeros` | GET-only REST client (`/system/resource`, `/system/health`, `/interface`, `/system/identity`, `/tool/graphing/interface`, plus the eight client tables listed under "Connected clients" and the WAN status paths listed under "WAN status"; `/log` through `Logs`, the separate `LogReader` interface, see "Logs page"). RouterOS returns all values as strings, parsed here. `ErrUnauthorized` for 401/403. Temperature preference: `cpu-temperature`, then `temperature`, then any name containing `temperature`; absent sensor means no temperature. `fake/` is the in-process fake (`Advance()` also varies CPU, free memory and free disk), `testdata/` holds scrubbed real responses. |
| `internal/stats` | `State` (mutex-guarded persisted data plus latest `Snapshot`) and `Collector` (poll loop, rate and bucket math, WAN aggregation, persistence triggers). `clients.go` holds the pure client merge (`mergeClients`, `indexIPv6`), the activity rules (`clientActivity`, `isActive`) and the connection-tracking accounting (`attribute`). `history.go` holds the resource history series (`History`, `Series`, `Point`), `bucket.go` the generic bucket helpers they share with `traffic.go`, which holds the per-interface network traffic history (`TrafficHistory`, `graphedNames`), with its peak series in `peak.go` (`PeakSeries`, `PeakOpen`). `wan.go` holds the WAN status rules (`evalWAN`, route mapping `routeMemory`) and outage tracking (`trackWAN`, `WANTrack`). |
| `internal/storage` | Atomic JSON persistence: write a unique `state-*.tmp`, fsync, rename over `state.json`, fsync the directory. |
| `internal/auth` | Constant-time credential check against env credentials, in-memory sessions (24 h), middleware (redirect to `/login` for pages, 401 JSON for `/api/*`). |
| `internal/web` | Routes, JSON API, HTML templates and static assets (all `go:embed`), security headers, login throttling (`limiter.go`). |

## HTTP surface

| Method and path | Auth | Purpose |
|---|---|---|
| `GET /healthz` | no | Returns `ok`; used by the smoke test. |
| `GET /login`, `POST /login`, `POST /logout`, `GET /static/*` | no | Login form, session handling, embedded assets. |
| `GET /`, `/network`, `/clients`, `/system`, `/logs`, `/settings` | yes | HTML pages. |
| `GET /client_stats/{id}` | yes | Client stats page (tile and 30-day graph) of the client with URL id `{id}`; `404` page "Client not found" for an invalid or unknown id. |
| `GET /api/dashboard` | yes | Dashboard snapshot. |
| `GET /api/interfaces` | yes | Interface table. |
| `GET /api/clients` | yes | Connected clients, split into wired and wireless. |
| `GET /api/clients/{id}` | yes | One client (device) for the client stats tile; `404` for an invalid or unknown id. |
| `GET /api/clients/{id}/history` | yes | One client's 2 h average traffic over 30 days, `{step, window, points: [{t, rx, tx}]}` in bit/s; `404` like above. |
| `GET /api/system/history` | yes | CPU, memory and disk history (daily, weekly, monthly averages). |
| `GET /api/network/history` | yes | Per-interface IN/OUT traffic history: `daily` / `monthly` averages (5 min over 24 h, 2 h over 30 d) and `dailyPeak` / `monthlyPeak` peaks (5 min 95th percentile over 24 h, top 5 min per 2 h over 30 d), each `{step, window, series: [{name, points: [{t, in, out}]}]}` in bit/s. |
| `GET /api/logs?q=` | yes | Router system log, read from the router on every request; `q` filters by message. `400` for a `q` over 200 bytes, `502` when the router cannot be read. |
| `GET /api/settings` | yes | WAN and wireless AP lists. |
| `POST /api/settings` | yes | Save WAN and/or wireless AP list; requires `Content-Type: application/json`, body limited. |

All `/api/*` responses use `Cache-Control: no-store`. Unauthenticated `/api/*` requests get `401`.

### API contracts

Real examples captured from a hEX S are in `docs/proof/api/real/`.

`GET /api/dashboard`:

```json
{
  "identity": "hEXer", "board": "hEX S", "version": "7.25.3", "uptime": "0 days 02:18:32",
  "cpu": 0, "cpuCount": 2,
  "memory": {"used": 92655616, "total": 536870912, "pct": 17},
  "disk":   {"used": 25624576, "total": 134217728, "pct": 19},
  "temperatureC": 52,
  "totalRxBps": 4415549.5,
  "totalTxBps": 4398112.3,
  "wan": {"rxBps": 1998016.5, "txBps": 2398259.3, "interfaces": ["wan_eth1"], "unknown": [],
          "status": [{"name": "wan_eth1", "state": "online", "reason": "", "since": "2026-12-11T17:52:04Z",
                      "forSec": 8312, "lastDown": "2026-12-11T17:51:40Z", "lastUp": "2026-12-11T17:51:40Z", "outages": 3}]},
  "clients": {"wired": 7, "wireless": 7},
  "stale": false, "lastError": "", "updatedAt": "2026-12-11T20:10:36.418Z",
  "nextRefreshMs": 4831
}
```

`temperatureC` is `null` when the router reports no sensor. `wan` is `null` (section hidden) when the WAN list is empty. `unknown` lists configured names that do not exist on the router. `status` has one entry per configured name in setting order (see "WAN status"): `state` is `online`, `offline` or `unknown` (name not on the router, `reason` `not found`); `reason` is the offline reason, else `""`; `since` is the start of the current state and `forSec` the seconds since then at request time; `lastDown`/`lastUp` are RFC 3339 or `""` when unknown; `outages` is the cumulative count. `stale` is true when the last poll failed (data shown is the previous snapshot) and `lastError` carries the reason; the UI shows a stale pill. Rates are bits per second. `updatedAt` is the time of the last successful poll with millisecond precision (polls can be 1 s apart or less), `""` before the first one. `nextRefreshMs` tells the browser when to fetch again so it lands just after the next poll: `updatedAt + POLL_INTERVAL + margin - now` with `margin = min(250 ms, POLL_INTERVAL / 4)`, at least the margin (a slow poll is retried soon); with no snapshot yet, or one older than two intervals (router unreachable), it is `POLL_INTERVAL`.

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
  "wired": [{"id": "020000000005", "mac": "02:00:00:00:00:05", "wireless": false, "name": "Work laptop", "ip": "12.0.10.250",
             "ipv6": ["2001:db8:10::250", "fe80::5"], "dhcp": true, "staticLease": true,
             "active": true, "lastSeen": "2026-12-21T13:05:12+01:00", "lastSeenAgo": 0,
             "interface": "ether4_sw", "vlan": 10, "ssid": "",
             "rxBps": 50124.8, "txBps": 16719.5, "rx30d": 227362, "tx30d": 953298},
            {"mac": "02:00:00:00:00:08", "name": "smart-tv", "ip": "12.0.1.236",
             "ipv6": [], "dhcp": true, "staticLease": false,
             "active": false, "lastSeen": "2026-12-21T11:02:12+01:00", "lastSeenAgo": 7380,
             "interface": "ether5_sw", "vlan": null, "ssid": "",
             "rxBps": 0, "txBps": 0, "rx30d": 0, "tx30d": 0}],
  "wireless": [{"mac": "02:00:00:00:00:01", "name": "phone", "ip": "12.0.1.251",
                "ipv6": ["fe80::1"], "dhcp": true, "staticLease": false,
                "active": true, "lastSeen": "2026-12-21T13:05:12+01:00", "lastSeenAgo": 0,
                "interface": "ether3_ap", "vlan": null, "ssid": "",
                "rxBps": 5345285.1, "txBps": 53329.0, "rx30d": 22410669, "tx30d": 465740}],
  "stale": false, "error": "", "updatedAt": "2026-12-12T20:12:06Z"
}
```

`vlan` is `null` when the client is not on a VLAN interface. `name` and `ssid` are empty strings when unknown (the UI shows `-`). Rates are bits per second and `rx30d`/`tx30d` are bytes, all from the client's point of view (`rx` = IN = download to the client). Each list is sorted by name (case-insensitive, named clients first), then by IP. `stale` is true when the last client poll failed; the lists are then the previous ones and `error` carries the reason, and the page shows a banner. The MAC is shown under the client name in the "Client Details" column (`-` when empty).

`ipv6` lists the client's IPv6 neighbour addresses, best first (global, then unique local `fc00::/7`, then link-local, each in numeric order); it is `[]` when there is none and the page shows `No IPv6`. `dhcp` is true when the client is listed from a bound DHCP lease (badge `DHCP`) and false for a static IP found only in ARP (badge `Static`); `staticLease` is true for DHCP from a static lease (reservation), shown in the badge tooltip. `active` is true when the client's last activity is at most 60 s before the poll; `lastSeen` is that time (RFC3339, router local time, `""` when never seen) and `lastSeenAgo` the seconds between it and `updatedAt` (`null` when never seen). See "Client activity".

Every row also carries `id`, the client's URL id: the MAC as 12 lower-case hex digits (`clientID`). `parseClientID` accepts it in any case and also with `:` or `-` separators, and turns it into the upper-case `AA:BB:CC:DD:EE:FF` form used as key in `stats`; anything else is invalid. `wireless` repeats which list the row is in.

`GET /api/clients/{id}`:

```json
{"id": "020000000005", "mac": "02:00:00:00:00:05",
 "client": {"id": "020000000005", "mac": "02:00:00:00:00:05", "name": "Work laptop", "...": "same fields as a row of /api/clients"},
 "stale": false, "error": "", "updatedAt": "2026-12-29T19:05:12+01:00", "nextRefreshMs": 5180}
```

`client` is the device's **current** row (`State.Client`; the row that is not `ClientView.Old`, see "Several leases per MAC"), or `null` when the device is not listed now but still has stored data (client history or 30-day totals). A MAC with neither gives `404 {"error": "client not found"}`. `stale`/`error`/`updatedAt` are those of the last client poll, `nextRefreshMs` is as in `/api/dashboard`.

`GET /api/clients/{id}/history`:

```json
{"step": 7200, "window": 2592000, "stale": false, "updatedAt": "2026-12-29T19:05:12+01:00",
 "points": [{"t": 1798524000, "rx": 1843021.4, "tx": 96233.1}, {"t": 1798531200, "rx": 0, "tx": 0}]}
```

`rx` is Data Received (download to the client), `tx` Data Sent, both bit/s averages of the 2 h bucket starting at `t` (see "Client traffic history"). `points` is never `null`.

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

`GET /api/network/history`:

```json
{
  "daily":   {"step": 300,  "window": 86400,   "series": [{"name": "wan_eth1", "points": [{"t": 1797159300, "in": 1998016.5, "out": 2398259.3}]}]},
  "monthly": {"step": 7200, "window": 2592000, "series": [{"name": "wan_eth1", "points": [{"t": 1797156000, "in": 1850210.0, "out": 2210934.8}]}]},
  "stale": false, "updatedAt": "2026-12-13T10:55:12Z"
}
```

`t` is the bucket start (unix seconds, UTC-aligned); `in`/`out` are the average rates over the covered time in bits per second (IN = rx, OUT = tx of the router interface). `series` and `points` are `[]`, never `null`. Series are sorted by name. `stale`/`updatedAt` mirror `/api/dashboard`. The Network page reloads it every 60 s.

`GET /api/logs?q=12.0.0.1`:

```json
{
 "logs": [
  {"id": "*26CB", "time": "2026-12-29 20:35:15", "topics": "system, info, account", "message": "user admin logged in from 12.0.0.1 via winbox", "level": ""},
  {"id": "*26CC", "time": "2026-12-29 20:36:02", "topics": "system, error, critical", "message": "login failure for user admin from 12.0.0.1 via ssh", "level": "error"}
 ],
 "total": 1000,
 "truncated": false,
 "nextRefreshMs": 5180
}
```

`logs` is in router order (oldest first) and `[]`, never `null`. `id` is the RouterOS `.id`, `time` the raw router timestamp, `topics` the topics joined WinBox style, `level` is `error` (topic `error` or `critical`), `warning` or `""`, for the row colour. `total` is the number of lines on the router before filtering, `truncated` is true when more than 5000 lines matched (the newest 5000 are kept). `q` is trimmed and matched as a case-insensitive substring of `message` only. `nextRefreshMs` is as in `/api/dashboard`. Errors: `400 {"error": "search text too long"}`, `502 {"error": "<router error>"}`.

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
  "clientLastSeen": {"02:00:00:00:00:08": 1797159312},
  "clientHistory": {
    "polled": [{"t": 1797156000, "ms": 7195000}],
    "macs": {"02:00:00:00:00:08": [{"t": 1797156000, "r": 1665189000, "x": 89934700}]}
  },
  "lastCounters": {"ether3_ap": {"rx": 987654321, "tx": 123456789}},
  "lastUptimeSeconds": 6418,
  "countersAt": "2026-12-11T12:00:00Z",
  "resourceHistory": {
    "daily":   {"step": 300,  "window": 86400,   "points": [{"t": 1797159300, "n": 60, "c": 204, "m": 5559336960, "d": 1537474560}]},
    "weekly":  {"step": 1800, "window": 604800,  "points": [{"t": 1797157800, "n": 360, "c": 1044, "m": 33264599040, "d": 9224847360}]},
    "monthly": {"step": 7200, "window": 2592000, "points": [{"t": 1797156000, "n": 660, "c": 2046, "m": 60920217600, "d": 16909516800}]},
    "memTotal": 536870912, "diskTotal": 134217728
  },
  "trafficHistory": {
    "graphed": ["wan_eth1"],
    "ifaces": {"wan_eth1": {
      "daily":   {"step": 300,  "window": 86400,   "points": [{"t": 1797159300, "ms": 300000, "r": 74925600, "x": 89934700}]},
      "monthly": {"step": 7200, "window": 2592000, "points": [{"t": 1797156000, "ms": 7200000, "r": 1665189000, "x": 1989841000}]},
      "dailyPeak":   {"step": 300,  "window": 86400,   "points": [{"t": 1797159300, "i": 8421000, "o": 6103000}]},
      "monthlyPeak": {"step": 7200, "window": 2592000, "points": [{"t": 1797156000, "i": 9875000, "o": 7311000}]},
      "peakOpen": {"t": 1797159300, "n": 42, "i": [9120000, 8421000, 8001000], "o": [6503000, 6103000, 5994000]}
    }}
  },
  "wanStatus": {"wan_eth1": {"online": true, "since": "2026-12-11T17:52:04Z", "lastDown": "2026-12-11T17:51:40Z",
                             "lastUp": "2026-12-11T17:51:40Z", "outages": 3, "linkDowns": 2}}
}
```

Written atomically every `PERSIST_INTERVAL` (default 30 min), on SIGTERM/SIGINT, immediately after a settings save, and right after a retention check that removed something (see "Data retention"). Between writes up to one interval of bucket data can be lost on a hard power loss (a router reboot normally stops the container gracefully). Everything else (rates, snapshot, sessions) lives only in memory. `lastUptimeSeconds` and `countersAt` are optional (older files load fine) and are used for reboot detection. `clientDaily` (per-client daily buckets keyed by MAC, client point of view), `clientPorts` (last bridge port per MAC and the day it was seen), `clientLastSeen` (last activity per MAC, unix seconds; see "Client activity") and `settings.wirelessInterfaces` are optional too and omitted when empty, so files from before the clients feature still load and `version` stays 1. Connection-tracking counters are not persisted. `resourceHistory` is optional as well: files without it load with an empty history, so `version` stays 1. Its points store the sample count `n` and the sums `c` (CPU %), `m` (used memory bytes) and `d` (used disk bytes) of each bucket (see "Resource history"). `trafficHistory` is optional too (see "Network traffic history"; its `dailyPeak`, `monthlyPeak` and `peakOpen` are optional as well, so older files load with empty peak graphs and `version` stays 1), as is `clientHistory` (see "Client traffic history"; files without it load with an empty history), as is `wanStatus` (per WAN interface: current state, offline `reason`, `since`, `lastDown`, `lastUp`, `outages` (since tracking started, reset after 30 days without an outage) and the router `linkDowns` counter at the last poll; see "WAN status"). Tracks of names removed from the WAN list are dropped.

Saving writes a unique temp file (`state-*.tmp`, created in the data dir), fsyncs it, renames it over `state.json` and fsyncs the directory. Saves are serialised by a mutex in storage and in the collector (`PersistNow` is called from the collector goroutine and from `POST /api/settings`). If `state.json` is corrupt at startup it is renamed to `state.json.corrupt-<unix>` and the app starts with fresh state. Such quarantined files and temp files left by a crash are deleted by the retention check once older than 30 days.

## Data retention

Data is kept for 30 days. Besides the pruning on each poll (below), `Collector.CheckRetention` runs once at start (before the first poll) and then every `RETENTION_CHECK_INTERVAL` (default 24 h), so old data is deleted against the current time even when nothing is polled or saved:

- **State (`State.EnforceRetention`):** day buckets in `daily`, `clientDaily` and `clientPorts` outside today plus the 29 previous days, and days after tomorrow (written while the clock was ahead); `clientLastSeen` times older than 30 days or more than a day ahead; resource and traffic graph points (average and peak) outside each series' window; traffic interfaces with no data in the last 30 days; `clientHistory` buckets (`polled` and per MAC) at or before now − 30 days and MACs left without buckets; WAN history (see "WAN status"). Then the count caps below are applied.
- **Save:** `state.json` is written immediately only when something was removed; otherwise nothing is written (no extra flash wear).
- **Files (`storage.PruneOld`):** `state.json.corrupt-*` and `state-*.tmp` files in `DATA_DIR` whose modification time is older than 30 days. `state.json`, other files and directories (e.g. `tls/`) are never touched.
- **Sessions:** expired login sessions are purged from memory (`auth.Manager.Purge`).
- **Log:** one `"msg":"retention check"` info line with `removed` (state items) and `files`; errors as `retention check failed`.
- **Clock not set:** the hEX S has no RTC and may run with a 1970 or firmware date until NTP syncs. While the clock is before 2026-01-01 the check is skipped with a warning (`retention check skipped: clock not set`), and the poll path neither drops "future" days nor records anything at the wrong date: no System/Network graph samples (a 1970 sample would otherwise drop all later buckets as a clock correction), no day bytes for interfaces or clients, no client port days, no client last-seen times (Active then comes from the current poll's signals only), no WAN track changes, and `countersAt` keeps the last set time. Live values (rates, resources, clients, WAN state) are still shown. The interface counters and connection baseline still advance, so traffic during those polls is not recorded in the history or the 30-day totals, and is not counted again once the clock is set.
- **Memory bounds:** the MAC- and interface-keyed maps are capped by count, because rotating/private Wi-Fi MACs and dynamic interfaces could otherwise grow them within 30 days (about 3 KB per MAC): `clientDaily` 2048 MACs, `clientLastSeen` 2048 MACs, `clientPorts` 4096 MACs, `clientHistory` 256 MACs, `daily` 256 interfaces. The least recently seen keys are evicted first, on each poll and in the retention check. Currently connected clients and interfaces in the current poll are never evicted (on a poll also MACs in the current bridge host table), so the effective bound is the cap plus the size of the router's current table. An evicted device that returns starts its 30-day totals from 0. Everything else is bounded already: resource history (984 points), traffic history (16 interfaces x 1296 points plus 32 open-bucket rates each), client history (360 shared `polled` points plus at most 360 points per MAC with history: about 9 KB of memory and 16 KB of JSON per MAC at most, so up to about 2.3 MB / 4 MB with all 256 MACs; a typical home network of 16 devices about 250 KB of JSON), WAN tracks (names in the WAN list), last counters (interfaces in the last poll), connection counters (current conntrack entries), login throttling (1024 IPs) and sessions (24 h, purged).

## Rate math and 30-day buckets

- Poll every `POLL_INTERVAL`. For each interface, `delta = current - lastCounter`. If `current < lastCounter` the counter was reset (router reboot, interface recreated) and the new value itself is counted as the delta.
- Rate in bits per second = `delta * 8 / seconds since previous poll`. The first poll after start reports a rate of 0 because there is no previous tick.
- An interface with no stored last counter is only a baseline: no rate, no bytes.
- After an app restart, persisted counters are used, so traffic that flowed while the app was down is added to the day of the first poll.
- Deltas are added to the daily bucket keyed `YYYY-MM-DD` in the process-local timezone (`TZ`). The day rolls over at local midnight, so set `TZ` (for example `Europe/Warsaw`); the default is UTC in the scratch image.
- Buckets older than 30 days (today plus the 29 previous days), and buckets dated after tomorrow (written while the clock was ahead; only dropped while the clock is set), are pruned on each poll and by the retention check against the current time. `rx30d`/`tx30d` are sums of the remaining buckets. History of an interface that disappeared stays until it ages out.
- `totalRxBps` / `totalTxBps` sum the rx / tx rates of physical interfaces only (types `ether`, `wlan`, `wifi`, `lte`), so VLANs, bridges, tunnels and veths do not double count. Rates are from the router's point of view: IN total (`totalRxBps`) is everything entering the router on any physical port (WAN downloads, LAN uploads, inter-LAN traffic) and OUT total (`totalTxBps`) everything leaving it. WAN IN/OUT (`rx`/`tx`) sums the interfaces named in the WAN list (any type).
- Reboot detection: if the router uptime drops below the previous poll's uptime, or, on the first poll after an app restart, is shorter than the time since the persisted counters were recorded (`countersAt`, 5s tolerance), the router rebooted and counters restarted, so the raw current values are the deltas (even if they already exceed the old counters).
- Counters of interfaces absent from a poll are dropped from `lastCounters`; if the interface returns it is baseline-only. Its daily history stays until it ages out.
- `/system/health` and `/system/identity` failures are non-fatal: the poll still succeeds (temperature is nil, identity keeps its last value). Unparseable health entries are skipped. Identity is fetched on the first poll and then every 12th poll; `/interface` is requested with `.proplist` to reduce router load (it includes `link-downs`, `last-link-up-time` and `last-link-down-time` for the WAN status).
- A failed poll (resource or interfaces) keeps the previous snapshot, sets `stale` and `lastError`, and does not touch counters or buckets.

## Connected clients

Each poll also calls `Client.Clients()`, which makes eight GETs (all with `.proplist`):

| REST path | Used fields | Notes |
|---|---|---|
| `/ip/dhcp-server/lease` | `mac-address`, `active-mac-address`, `address`, `active-address`, `host-name`, `comment`, `status`, `server`, `active-server`, `disabled`, `dynamic`, `last-seen` | Name, IP and DHCP server. `dynamic=false` is a static lease (reservation). `last-seen` is the time since the last DHCP message (`never`, absent or unparsable = unknown). Leases have no bridge-port property (WinBox derives its "Bridge Port" column from the bridge host table). |
| `/ip/dhcp-server` | `name`, `interface` | Maps a lease's server to the interface it serves (`lan_bridge`, `vlan10`, ...), used for the VLAN. |
| `/ip/arp` | `address`, `mac-address`, `interface`, `status`, `complete`, `dynamic`, `invalid`, `disabled` | `interface` is the L3 interface (`lan_bridge`, `vlan10`, ...), used only for the VLAN of clients without a lease. `dynamic=false` marks a static entry set on the router. |
| `/interface/bridge/host` | `mac-address`, `on-interface`, `interface`, `vid`, `local`, `invalid`, `disabled` | `on-interface` is the physical port. One MAC can appear once per `vid`. `local=true` entries are the router's own MACs. Entries age out when a device is idle. |
| `/interface/vlan` | `name`, `vlan-id` | Maps `vlan10` to `10`. |
| `/interface/wifi/registration-table` | `mac-address`, `interface`, `ssid`, `last-activity` | Empty on routers without a radio or CAPsMAN. A 4xx (package missing) is treated as an empty list. |
| `/ipv6/neighbor` | `address`, `mac-address`, `interface`, `status`, `invalid`, `disabled` | IPv6 addresses per MAC and activity (`reachable`). Empty when IPv6 is disabled (`/ipv6/settings disable-ipv6=yes`); a 4xx is treated as an empty list. |
| `/ip/firewall/connection` | `.id`, `src-address`, `reply-src-address`, `orig-bytes`, `repl-bytes` | Per-client traffic. `orig-bytes` already includes FastTracked bytes. Addresses can be `ip` or `ip:port`; the port is stripped. |

Merge rules (`mergeClients`, pure function, keyed by MAC):

- **Identity:** the MAC address, so 30-day history follows a device across IP changes.
- **Bound leases are primary:** every lease with `status=bound` and an address is a connected client (IP = `active-address`, server = `active-server`, else `server`). Non-bound leases are used only for the name of an ARP-only client.
- **Several leases per MAC:** a device moved to another network (e.g. untagged LAN to `vlan20`) keeps the old lease bound until it expires, so a MAC can have bound leases on several addresses. Each address gets its own row (identical leases, same MAC and address, give one row). The **current** lease (`currentLeases`) is the one whose address has a live ARP entry (complete, `reachable`/`delay`/`probe`/`stale`), else the one with the most recent known `last-seen`, else the first; the others are **old** rows (`clientRow.Old`). The current row gets the device-wide data: activity from all signals and the stored `clientLastSeen`, the remembered port's VLAN preference, and the IPv6 neighbours not on an old row's DHCP server interface. An old row gets the IPv6 neighbours on its own server interface, its activity from its own address only (see "Client activity"), and live rates from the connections of its own address; the current row's rates are likewise from its own address. The 30-day totals are per MAC and the same on every row of the device. The dashboard counts devices: each MAC once, as wired or wireless by its first row.
- **Hidden clients (`isHidden`):** a MAC with a static IP set on the router (a static DHCP lease in any state, or a static ARP entry) is never hidden. Otherwise it is hidden when it is
  - **gone:** no DHCP lease on the router in any state and its last activity (see "Client activity") is known and more than 24 h before the poll, or
  - **never seen:** no bound DHCP lease and no last activity at all (none this poll, nothing in `clientLastSeen`).

  A hidden client is not listed (`dropHidden`), and on every successful client poll the `clientDaily`, `clientPorts` and `clientHistory` of every hidden MAC are deleted (`forgetHidden`, also for MACs that are only in the data, e.g. from before `clientLastSeen` existed); they are used only by the Clients page. This runs after the poll's last seen times are stored, so a client active now is never hidden. A gone client's `clientLastSeen` is kept until the 30-day pruning, so a leftover ARP entry does not list it again as never seen; any new activity lists it again with fresh data. Bridge hosts without an IP (switches, APs) have no last seen, so their remembered ports are not kept either, and a MAC evicted from `clientLastSeen` by its cap loses its data on the next poll. A quiet static-IP device on a fresh install is listed only once it shows activity (on a real router, typically within a minute). Nothing is hidden or deleted while the router clock is not set. Bound-lease clients are never hidden.
- **Static-IP clients:** an ARP entry that is static (set on the router, `dynamic=false`) or complete with status `reachable`/`delay`/`probe`/`stale`, whose IP is not a bound lease IP and whose MAC is not already a lease client, is a client only if the MAC has a bridge port (current host entry or remembered) or a Wi-Fi registration. WAN gateways and other neighbours without a bridge port (e.g. `192.168.0.1` on `lte1`) and bridge MACs without any IP are not listed.
- **Name:** lease `comment`, else lease `host-name`, else empty.
- **Interface (bridge port only):** Wi-Fi registration `interface`, else the current bridge host `on-interface`, else the remembered port, else empty (`-`). With several host entries: the one whose `vid` matches the client's VLAN, else the lowest `vid`, else the first. Host entries whose port is a bridge (`/interface` type `bridge`, from the same poll) and local entries are ignored, and the ARP L3 interface is never used.
- **Remembered ports:** on each successful client poll the current host port of every MAC (same `vid` preference) is stored in `clientPorts` with today's date. Entries not seen for 30 days are pruned before the merge (and by the retention check); at most 4096 MACs are kept (see "Data retention").
- **VLAN:** `vlan-id` of the lease's DHCP server interface when that is a `/interface/vlan`; for ARP-only clients, of the ARP interface. Otherwise `null`.
- **Wireless vs wired:** wireless if the MAC is in the Wi-Fi registration table or its interface (current or remembered port) is in the "Wireless Access Point interfaces" setting; otherwise wired.
- **Wi-Fi name:** `ssid` from the registration table; empty for clients behind a standalone AP, which the router cannot know about.
- **DHCP / Static:** clients from a bound lease are `DHCP` (a static lease too: the address still comes from the DHCP server); ARP-only clients are `Static`.
- **IPv6:** `/ipv6/neighbor` entries with the client's MAC, except `failed`/`incomplete` and unparsable ones, ordered as described for `ipv6` above. IPv6 traffic is not counted (rates and totals come from the IPv4 connection table).

### Client activity

`clientActivity` gives the time of a client's latest activity seen in a poll, from these signals (latest wins):

- traffic credited to the client since the previous poll (the deltas below; none on the baseline poll) → now,
- an ARP entry (any of its IPs) or an IPv6 neighbour entry with status `reachable` (the neighbour was confirmed in the last ~15-45 s) → now,
- Wi-Fi `last-activity` → now minus it,
- DHCP lease `last-seen` (the smallest of the MAC's leases) → now minus it.

An old-lease row (see "Several leases per MAC") uses only its own address (`oldLeaseActivity`): connection traffic to or from that IP or a `reachable` ARP entry for it → now, else now minus that lease's `last-seen`. It does not read or write `clientLastSeen`, which belongs to the device's current row.

`stale`/`delay`/`probe` neighbour states are not activity. The last seen time is the later of that and the stored `clientLastSeen` time, clamped to now (a clock stepped back), and is stored in `clientLastSeen` (whole seconds). A client is **Active** when it is at most 60 s before the poll, else **Inactive**; with no signal ever, Last seen is `-`. Which clients are listed does not change: an idle device with a bound lease is listed as Inactive with the time it was last active. While the router clock is not set nothing is stored and only the current poll's signals are used. Traffic between two clients on the same bridge does not pass connection tracking, so such a client relies on the other signals.

Traffic attribution (`attribute`, called from `Collector.applyClients`):

- Per connection (keyed by `.id` plus both endpoints, because RouterOS reuses `.id` values): `delta = current - last`. A new connection counts its full bytes; a counter drop counts the current value.
- Strip the port from `src-address`. If that IP belongs to a client, the client's OUT (tx) += orig delta and IN (rx) += repl delta (connections the client started).
- Strip the port from `reply-src-address`. If that IP is a different client (dst-nat, inter-VLAN, inbound), its IN (rx) += orig delta and OUT (tx) += repl delta.
- The first successful client poll after start, and the first after a router reboot, is baseline only: no bytes, rate 0. Rates are `bytes * 8 / seconds since previous poll`.
- Deltas go into `clientDaily` (same `YYYY-MM-DD` local-day buckets and 30-day pruning as interfaces) and are saved with the rest of the state. At most 2048 MACs keep totals; the least recently seen are evicted first, current clients never (see "Data retention").

### Client traffic history

`stats.ClientHistory` (`internal/stats/clienthist.go`, persisted as `clientHistory`) feeds the "Traffic (2 h average) · last 30 days" graph of the client stats page. It uses the same per-MAC deltas as `clientDaily` (`perMAC` from `attribute`, so per device, Rx = download to the client), in 2 h buckets aligned like the monthly Network graph (`t` = bucket start, unix seconds) over a 30-day window:

- `polled` is the polling time per bucket, shared by all clients: each non-baseline client poll adds its `ms` since the previous client poll, with the gap rule of the Network history (a gap of 0 or more than 600 s is not recorded). `macs` keeps, per MAC, only the buckets in which the device had traffic (`r` received, `x` sent, bytes), so idle and rarely used devices cost little.
- The API rate of a bucket is `bytes * 8 * 1000 / ms` of that bucket (`rate`), like the Network graphs. A polled bucket without an entry for the MAC is 0 bit/s; a bucket without polling time (app down) has no point, so the line has a gap. Points start at the device's first bucket with traffic inside the window.
- On every recorded poll the history is added to; when a poll opens a new bucket (about once per 2 h) all buckets at or before now − 30 days are dropped (`pruneMACs`) and MACs left empty are deleted, so the per-poll cost is the number of MACs with traffic. A router clock stepped back by more than 2 buckets drops the "future" buckets of `polled` and of every MAC (`dropFrom`). Then the 256-MAC cap is applied (`capClientHist`: least recently active first, current clients and bridge hosts never).
- Nothing is recorded while the router clock is not set; hidden clients lose their history (`forgetHidden`); the retention check prunes and caps it as well (see "Data retention"). Loaded data is cleaned like the other histories (`sanitize`: misaligned, out of order, empty or impossible buckets dropped).
- The graph and the 30-day totals come from the same bytes, but the totals cover 30 calendar days and the graph a rolling 720 h, and the graph starts only when the history feature was first running.

Failure handling: if any client table fails (except a 4xx from the Wi-Fi table), `Clients()` returns an error. The collector logs it, keeps the hardware/interface snapshot, keeps the previous client list and sets the client error (`stale`/`error` in `/api/clients`).

Router load: eight extra GETs per poll (the IPv6 neighbour table is empty when IPv6 is disabled). Only the connection table grows with traffic (about 170 B per entry; 55 entries were 9 KB on the test router).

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
- **Pruning and view filtering:** on every sample, and in the retention check (so also while the router is unreachable), points with `t <= now - window` are dropped. The API view also skips points outside `(now - window, now]` (older than the window or dated in the future) and points with `n = 0`, so a history loaded after a long downtime shows only what is still in range.
- **Clock correction:** the hEX S has no RTC, so the clock can jump back after NTP sync. If a sample falls more than 2 steps before the last bucket, the clock is treated as corrected: all buckets at or after the sample's bucket are dropped (the "future" points), older history is kept and the sample is recorded normally. A backward jump of up to 2 steps is jitter and the sample is ignored for that series.
- **Import sanitizing:** when `state.json` is loaded, a series whose `step`/`window` differs from the current ones is reset, and points with `n = 0`, a `t` not aligned to the step, or not strictly increasing `t` are dropped. Points with `t <= newest t - window` are dropped too, and each series keeps at most `window / step` points (the newest).
- **Footprint:** at most 984 points (288 + 336 + 360), about 40 KB in RAM and about 65 KB in `state.json`. It is saved with the rest of the state every `PERSIST_INTERVAL` (default 30 min), so up to one interval can be lost on power loss.
- **UI:** nine inline SVG area charts (CPU 0-100 %, memory and disk from 0 to the total in bytes) with max/average/current like RouterOS (bytes and % for memory and disk). The line breaks where two points are more than 1.5 steps apart (app down or router unreachable). An empty series shows "Collecting data…".

## Network traffic history

The Network page graphs per-interface IN/OUT like RouterOS Graphing (`/tool/graphing/interface`). As with resources, the history is collected by the app because RouterOS does not expose graph data through the API.

- **Which interfaces:** the Graphing rules are read with `Client.GraphingInterfaces`. Enabled rules naming interfaces select those names. An enabled `all` rule, or no enabled rule at all, selects every interface except loopback (fallback). At most 16 interfaces are kept: in fallback, interfaces present in the current poll take priority for the slots, then stored ones. An interface missing from a poll keeps its history until it expires after 30 days without data (on a poll or in the retention check).
- **Rules fetch:** on the first tick, then every 12th tick (about 1 min at the default 5 s polling). After a failure it is retried every 12th tick too. A warning is logged once per failure streak and an info line on recovery. A selection loaded from `state.json` is kept until the rules were read successfully once, so a router error at startup does not drop the history.
- **Source:** the counter deltas the collector already computes for the interface table, so no extra REST calls except the rules. The first poll after a restart is not recorded (no previous tick), and neither is a poll more than 600 s after the previous one (a gap, shown as a break in the line).
- **Series:** two average series per interface, 5 min buckets over 24 h (max 288 points) and 2 h buckets over 30 d (max 360), with UTC-aligned bucket starts and the same pruning and clock-correction helpers as the resource history (`bucket.go`); the retention check prunes them against the current time too.
- **Bucket model:** a point stores bytes in and out and the covered milliseconds (`r`, `x`, `ms`). Rates are computed only when viewed (`bytes * 8 / seconds`), so partly covered buckets average exactly. Views skip points outside the window and points with no covered time.
- **Import sanitizing:** on load, a series whose `step`/`window` differs is reset, and misaligned, empty (`ms = 0`), oversized (`ms` above step + 600 s, one maximum poll gap) or non-increasing points are dropped, as are points beyond the window.
- **Peak series:** two more series per interface (`dailyPeak`, `monthlyPeak`, `peak.go`) with the same steps, windows, alignment and helpers. Each recorded poll (same skip rules as above) gives one IN and one OUT rate, `round(bytes * 8 / seconds)` bit/s. A daily peak point is the nearest-rank 95th percentile of the rates of its 5 min bucket: the k-th highest with `k = n - ceil(0.95 n) + 1` (at 5 s polling, n = 60: the 4th highest, so 3 polls, about 15 s, are left out). A monthly peak point is the highest daily peak point inside its 2 h bucket, IN and OUT separately (they may come from different 5 min buckets). It is recomputed from the daily peak points on every poll, because the open bucket's 95th percentile can drop as polls arrive.
- **Open bucket accumulator (`peakOpen`):** only the open 5 min bucket needs its samples, and only the highest ones: the poll count `n` and the 16 highest rates per direction (descending). That is exact up to 319 polls per bucket (`POLL_INTERVAL` >= ~1 s); with more polls the 16th highest is used, slightly above the 95th percentile. Closed buckets keep just the value (`i`, `o`, bit/s). The accumulator is persisted, so a restart in the middle of a bucket continues exactly.
- **Peak import:** files from before the peak graphs have no `dailyPeak`/`monthlyPeak`; they load with empty peak series (step/window mismatch resets the series) while the average series are kept. Misaligned, out of order and out of window peak points are dropped like other points. `peakOpen` is dropped unless it belongs to the last daily peak point, is step-aligned and holds 1..16 descending rates per direction, no more than `n`.
- **Footprint:** at most 16 interfaces x (648 average + 648 peak points + 32 open rates). Measured with `seedhistory` (5 interfaces, full 30 days): about 312 KB of `trafficHistory` in `state.json` (about 38 KB per interface for the average series and 27 KB for the peak series), so the 16-interface worst case is about 1 MB.
- **UI:** four cards above the interfaces table in the style of the home graph: "Traffic (5 min average) · last 24 hours", "Peak traffic (95th percentile) · last 24 hours", "Traffic (2 h average) · last 30 days", "Peak traffic (top 5 min in 2 h) · last 30 days". IN solid with a fill, OUT dashed, one colour per interface by index. Each card header has one toggle button per interface (a `role="group"`), toggling its lines in that graph only. Empty data shows "Collecting data…".

## WAN status

The home "WAN status" tile shows, for every interface in the WAN list, whether it is online. The rules are generic (no assumptions about ISP or WAN type) and evaluated on every poll (`evalWAN`); the first match makes the interface offline:

1. `disabled`: the interface is disabled.
2. `link down`: `running=false`. This also covers PPPoE, LTE and VPN interfaces, which stop running when the session drops.
3. `no DHCP lease`: an enabled DHCP client on the interface has status `searching`, `requesting`, `stopped` or `error` (`bound`, `renewing`, `rebinding` are fine).
4. `gateway unreachable`: the interface has enabled IPv4 default routes (`0.0.0.0/0`, any routing table) and all of them are inactive (e.g. `check-gateway` failed). One active route is enough; standby routes with a higher distance are not failures.

Otherwise it is online. A configured name not present on the router is `unknown` (`not found`).

- **Data:** only when the WAN list is non-empty, each poll adds two GETs (with `.proplist`): `/ip/route?dst-address=0.0.0.0/0` (`.id`, `gateway`, `immediate-gw`, `vrf-interface`, `routing-table`, `active`, `inactive`, `disabled`) and `/ip/dhcp-client` (`interface`, `status`, `disabled`). `/system/clock` (`gmt-offset`) is read on the first poll and then every 12th, to interpret the router-local `last-link-up-time`/`last-link-down-time` (both `2006-01-02 15:04:05` and the older `jan/02/2006 15:04:05` format).
- **Route to interface:** the interface after `%` in `immediate-gw` or `gateway`, else a `gateway` that is an interface name, else `vrf-interface`. The mapping is remembered per route `.id` (in memory), so a route whose `immediate-gw` became empty while inactive still counts against its interface. Disabled routes are ignored.
- **Failures:** if the routes or DHCP clients cannot be read, only the link rules (1, 2) apply for that poll, and an ongoing `no DHCP lease` or `gateway unreachable` outage is kept rather than reset to online. A warning is logged once per failure streak. Clock failures keep the last known offset (initially `TZ`).
- **Tracking (`trackWAN`, persisted as `wanStatus`):** on first sight a track is seeded from the router: `outages` = `link-downs`, `lastDown` = `last-link-down-time`, `since` = `last-link-up-time`. After that the app tracks transitions itself: online to offline adds one outage (or the `link-downs` increase, if larger); `link-downs` increasing while the interface stayed online between two polls counts those short flaps; a router reboot (uptime dropped) counts as one outage at the boot time plus post-boot flaps. `lastUp` is the last moment seen online: the router's link-down time when known, else the last poll that saw it online. `outages` therefore counts outages since tracking started and is not reset by a router reboot (unlike the router counter).
- **30-day aging (retention check):** an online interface whose last outage started more than 30 days ago gets no `lastDown` and `outages` 0; an outage still going on since more than 30 days keeps `lastDown` (it is the current state) and counts as 1 outage; a `lastUp` older than 30 days is cleared. `since` and `linkDowns` are current state and kept.
- **UI:** one entry per configured name with an Online/Offline/Unknown chip. Online shows uptime, last down (`none in 30 days` when none) and outages; offline shows reason, downtime, last up and outages; unknown shows "Not found on router". The tile is hidden when the WAN list is empty.

## Logs page

- Nothing is stored and the collector is not involved: `GET /api/logs` calls `routeros.HTTPClient.Logs`, which reads `GET /rest/log?.proplist=.id,time,topics,message` (the memory log, oldest first; `extra-info` is left out to keep the response small, about 130 KB for 1000 lines) with the request's context and the client's 5 s timeout, then filters and returns it (`internal/web/logs.go`). The router is therefore only asked while a Logs page is open, once per refresh and open page. `LogReader` is a separate interface from `routeros.Client` so the collector and its test doubles are unchanged; `web.New` takes it as its last argument.
- `logs.js` and `logs.css` are loaded on `/logs` only (`app.js` and `app.css` are close to their size budgets). `logs.js` runs before `app.js` and registers its feed in `window.M5_FEEDS`; `app.js` appends those feeds to its `live()` loop, which accepts a function as the feed URL, so the log is fetched together with `/api/dashboard` just after every router poll. A periodic response made for an older search text is dropped.
- Rows are built with `textContent` (log messages are untrusted text) and carry `data-id`. Before replacing the rows, `logs.js` checks whether the table is scrolled to the bottom (within 4 px); if so it scrolls to the new bottom, otherwise it remembers the first row below the sticky header and its offset and restores that after the update, so the view stays put when new lines arrive and old ones drop off the top. Typing in the search box (300 ms debounce) fetches at once and jumps to the bottom.
- Layout: on `body[data-page="logs"]` the app is exactly the viewport high, `.content` and `.logs-card` are flex children with `min-height: 0`, and `.logs-wrap` is the only scroll container; the header cells are `position: sticky` (with an inset shadow instead of a collapsed border, which sticky cells do not paint). Under 560 px all cells wrap so the message keeps room.
- `scripts/logs-scroll-proof.mjs` (Node 22+, no dependencies) drives headless Chrome over CDP: log in, open `/logs`, then check the order, the bottom position on load and after refreshes, the same row at the same offset after refreshes while scrolled up, that the page itself does not scroll and the header and search stay visible, and the search; optional screenshots (`--shots`, `--width/--height`, `--prefix`). Credentials come from `M5_USER`/`M5_PASS`.

## Configuration

| Variable | Required | Default | Notes |
|---|---|---|---|
| `DASHBOARD_USER`, `DASHBOARD_PASSWORD` | yes | - | Dashboard login. |
| `ROUTER_USER`, `ROUTER_PASSWORD` | yes | - | RouterOS REST account (read-only group). |
| `ROUTER_ADDRESS` | no | `192.168.88.1` | Host (and optional port) of the router as seen from the container, for example the veth gateway/bridge IP. |
| `ROUTER_SCHEME` | no | `http` | `http` or `https`. |
| `ROUTER_INSECURE_TLS` | no | `false` | Skip certificate verification (self-signed `www-ssl`). |
| `DASHBOARD_HTTPS` | no | `false` | `true`/`false` (also `True`, `1`, `0`). Serve the dashboards over HTTPS on `LISTEN_ADDR` instead of HTTP (no second port, no redirect; plain HTTP requests get `400`). Certificate: `DATA_DIR/tls/cert.pem` + `key.pem` if present and valid, else a self-signed one generated in memory on every start. See "HTTPS" below. |
| `LISTEN_ADDR` | no | `:8080` | |
| `DATA_DIR` | no | `/data` | Holds `state.json`. |
| `POLL_INTERVAL` | no | `5s` | Go duration, must be > 0. How often the router is polled; the web UI refreshes at the same interval (see "Web UI"). |
| `PERSIST_INTERVAL` | no | `30m` | Go duration, must be > 0. Also covers the resource and network traffic histories. The `compose.yaml` fallback is `30m` too (`POLL_INTERVAL` fallback `5s`); values set in the shell or with `docker run -e` take effect. |
| `RETENTION_CHECK_INTERVAL` | no | `24h` | Go duration, must be > 0. How often data older than 30 days is deleted (also once at start); see "Data retention". The `compose.yaml` fallback is `24h`. |
| `TZ` | no | UTC | IANA name; tzdata is embedded. Decides daily bucket rollover. |

Invalid configuration prints all errors and exits with code 1.

## UI notes

- Server-rendered Go templates plus one `app.css` and one `app.js` (size budget 17 KB and 30 KB, enforced by `TestStaticAssetBudget`), and `logs.css`/`logs.js` for the Logs page only (2 KB and 4 KB), all embedded in the binary. No external fonts, CDNs or frameworks; gauges, chart and bars are inline SVG built by `app.js`.
- Pages poll `/api/dashboard`, `/api/interfaces`, `/api/clients`, `/api/system/history` or `/api/network/history` periodically with `fetch` and update in place. A 401 sends the browser to `/login`.
- Live data follows `POLL_INTERVAL`: every page carries it as `<body data-poll-ms>` (ms) and `app.js` fetches `/api/dashboard` plus the page's own endpoint (`/api/interfaces` on Network, `/api/clients` on Clients) together, then schedules the next fetch after `nextRefreshMs` from the dashboard response (`POLL_INTERVAL` if the request failed, a request times out after `max(10 s, 2 x POLL_INTERVAL)`). This keeps each refresh just after the backend's poll, so every refresh shows new data at 5 s as well as at 1 s. The history endpoints keep a fixed 60 s refresh (their buckets are 5 min or longer).
- Clients page: a tip on top; each row is a link (`tr.link`, `tabindex=0`, the name an `<a>`) to `/client_stats/{id}`; click and Enter listeners sit once on each `tbody` (rows are rebuilt each poll) and ignore clicks on the link itself, with a modifier key, with other buttons and while text is selected. The hand cursor is set only under `@media (hover: hover) and (pointer: fine)`, so not on touch screens.
- Client stats page: `layout.html` gets `data-page="client_stats"` and `data-client-id` (absent for "Client not found", then nothing is fetched); the Clients menu item stays highlighted. `app.js` builds the tile from `clientCells`, the same cell builder as the Clients tables, refreshes it with `/api/clients/{id}` like other live data, and draws `/api/clients/{id}/history` (every 60 s) with the shared `drawHistory`. A `404` from either (the client was deleted while the page was open) replaces tile and graph with "Client not found".
- The home traffic chart always spans 2 minutes: `120 s / POLL_INTERVAL` points (2 to 600; 24 at 5 s, 120 at 1 s), one point per new `updatedAt` (no duplicates when a refresh sees the same snapshot), with a time label every 30 s (60 s on narrow screens).
- Security headers on every response: `Content-Security-Policy: default-src 'self'; img-src 'self' data:`, `X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`. There is no inline script or style, which the CSP requires.
- Session cookie `session`: random token, `HttpOnly`, `SameSite=Strict`, 24 h, kept in memory (all users must log in again after a restart). The `Secure` flag is set only when `DASHBOARD_HTTPS=true`; over plain HTTP it would stop the browser from sending the cookie.
- Screenshots: `docs/proof/screenshots/` (fake router) and `docs/proof/screenshots/real/` (real hEX S).

## HTTPS

- Off by default. `DASHBOARD_HTTPS=true` makes the server use `ServeTLS` on the same listener (`LISTEN_ADDR`), TLS 1.2 minimum, Go's default cipher suites. HSTS is not sent on purpose: with a self-signed certificate it would block the browser's click-through and make switching back to HTTP painful.
- Certificate source, decided once at startup (`internal/tlscert`):
  1. `DATA_DIR/tls/cert.pem` and `key.pem` both exist, parse, match and the certificate has not expired: used as-is (`"source":"provided"`). The app never writes, renews or deletes these files.
  2. Neither file exists: a self-signed ECDSA P-256 certificate is generated in memory (`"source":"generated"`). Nothing is written to flash, so a new certificate (and a new browser warning) comes with every restart. P-256 is used because RSA key generation takes seconds on ARMv5.
  3. Only one of the files exists, or the provided certificate has expired: a warning is logged and case 2 applies; the files are left untouched.
  4. Both files exist but cannot be parsed or do not match: `cannot set up https`, exit code 1.
- The startup log line `"msg":"https certificate"` shows `source`, the SHA-256 `sha256` fingerprint (same format as `openssl x509 -fingerprint -sha256` and the browser's certificate viewer) and `notAfter`, so the certificate in the browser warning can be verified.
- An expired provided certificate is only detected at startup; restart the container after replacing it.

## Testing strategy

- `go test ./... -race` and `go vet ./...`: unit tests for config (including `POLL_INTERVAL`/`PERSIST_INTERVAL` from env and their use by the collector, and `DASHBOARD_HTTPS` parsing), client (against real scrubbed fixtures and a fake server), storage, collector math (resets, baselines, restarts, day rollover, pruning, physical-only total, WAN), auth and the HTTP layer. Resource history tests (`internal/stats/history_test.go`, `state_test.go`, `collector_test.go`) cover averaging within a bucket, bucket boundaries, window pruning and view filtering, CPU rounding and clamping, clock correction (small jitter, long jumps, jumps beyond the window), bounded size over a long run, persist round-trips, import of old files and sanitizing (including stale and oversized series), `stale`/`updatedAt` reported by `History`, and that a failed poll records no sample. `internal/web/server_test.go` covers `/api/system/history` (with data and empty), the System page with nine graphs, the JS renderer, and `TestStaticAssetBudget` (`app.js` <= 26 KB, now about 25.2 KB; `app.css` <= 15 KB, now 14.8 KB). Traffic history tests (`traffic_test.go`, `bucket_test.go`, `state_test.go`, `collector_test.go`) cover bucket math, rule selection and fallback priority, rules backoff and recovery, gaps and first-poll handling, persistence and sanitizing; peak tests (`peak_test.go`, `state_test.go`, `retention_test.go`, `collector_test.go`) cover the nearest-rank 95th percentile against a full sort (1 to 319 polls), the exclusion of the top polls, the 16-rate cap, 5 min rollover, the 2 h max with independent IN/OUT and following the open bucket down, skipped polls, clock jitter and rewind, bounded size over 40 days, views, clone, a JSON save/load with `peakOpen`, old files keeping average data with empty peaks, sanitizing of points and accumulators, retention pruning and the clock-not-set skip; `/api/network/history` is covered in `server_test.go`. `cmd/seedhistory/main_test.go` checks the seeded data, including visible bursts in the peak graph and 2 h peaks equal to the max of their 5 min peaks. WAN status: `internal/routeros` tests cover the route, DHCP client, clock and link fields (real fixtures, flags, errors) and the fake router; `wan_test.go` covers route mapping and memory, every offline rule and outage tracking (seeding, flaps, reboots, `lastUp`); `collector_test.go` covers order and unknown names, route and link outages, link-only fallback and outage kept across failed fetches, no extra requests without a WAN list, clock cadence and router time zone, reboots, dropped tracks and persistence across restarts; `server_test.go` covers `wan.status` and the hidden tile. Web refresh: `server_test.go` covers `data-poll-ms` on every page (5 s, 1 s, 1.5 s), `nextRefresh` (fresh, mid-interval, late, stale, no data, clock ahead; 5 s, 1 s, 400 ms), `nextRefreshMs` in `/api/dashboard`, millisecond `updatedAt` and that `app.js` has no hardcoded interval; `scripts/docker-smoke.sh` checks both on the armv5 image with `POLL_INTERVAL=2s`. HTTPS: `internal/tlscert/tlscert_test.go` covers the generated certificate (ECDSA P-256, self-signed, not a CA, SANs, validity, new on every call, no files written), a provided pair used with files unchanged, expired or incomplete pairs falling back with a warning, broken or mismatched pairs as errors, and a real TLS handshake that refuses TLS 1.1; `internal/auth` covers the `Secure` cookie flag; `cmd/mikroarm5-dashboards/main_test.go` covers `serve` over HTTPS (TLS 1.2+, plain HTTP gets `400`) and plain HTTP. Data retention: `internal/stats/retention_test.go` covers day buckets (cutoff, future days), graph series windows, an imported old file, a no-op returning 0, WAN aging, caps on oversized maps keeping the current snapshot, and the skip while the clock is not set; `caps_test.go` covers `capDaily`/`capPorts` order and kept keys and that client and interface maps stay bounded over a long run with rotating MACs and interfaces; `collector_test.go` covers `CheckRetention` (saves only when something was removed, returns errors, skipped while the clock is not set), `Run` checking at start and on the interval, `SetRetention` ignoring a non-positive interval, the poll dropping future days only while the clock is set, and polls while the clock is not set keeping graph history, day buckets, ports, WAN tracks and `countersAt` without double counting afterwards; `internal/storage` covers `PruneOld` (only old leftovers, `state.json` and `tls/` untouched, missing dir); `internal/config` covers `RETENTION_CHECK_INTERVAL` (default, from env, invalid); `internal/auth` covers `Purge`; `server_test.go` covers the WAN tile's `none in 30 days`.
- `./scripts/docker-smoke.sh`: builds the image, runs it under QEMU `linux/arm/v5` against `cmd/fakerouteros`, and asserts healthz, login, non-zero rates, settings save, wired and wireless clients with a non-zero rate, a moved device listed once per bound lease (old row inactive, no rate), dashboard client counts matching the unique MACs of `/api/clients`, `/api/system/history` steps 300/1800/7200 with non-zero totals and at least one daily point, `/system` rendering the graphs, the client stats API and page (`id` = MAC without `:` in lower case, `/api/clients/{id}` and `/api/clients/{id}/history` with step 7200 and a point with traffic, `404` for unknown and invalid ids, `401` without login, `/client_stats/{id}` with the graph, the Clients page tip, `clientHistory` in `state.json`), `state.json` written (with `clientDaily` and `resourceHistory`), `/api/network/history` average and peak graphs (steps 300/7200) with non-empty series, `trafficHistory` with `dailyPeak` and `peakOpen` in `state.json`, `wan.status` (`wan_eth1` online, `lte1` offline with `link down`, an unknown name `not found`, all keys present), and settings (WAN and wireless), resource history and network history (average and peak) surviving a restart. An HTTPS phase (`DASHBOARD_HTTPS=true`) checks healthz over TLS, a self-signed P-256 certificate whose fingerprint matches the startup log, TLS 1.2+, rejection without `-k`, a `Secure` session cookie, `/api/dashboard`, `400` for plain HTTP, a new in-memory certificate after restart with nothing written to `/data/tls`, a provided certificate served with its files unchanged, and an expired one ignored (log in `docs/proof/api/https.log`, certificate in `https-cert.txt`). A retention phase (`RETENTION_CHECK_INTERVAL=1m`) seeds `state.json` with data older than 30 days, 3000 client MACs and an old `state.json.corrupt-1`, then checks that the startup check deletes the old days, points, traffic interface, WAN outages and file and trims `clientDaily` to 2048 MACs, that two gone clients (no lease, last seen 2 days ago: a fake-router static device with a stale ARP entry and a MAC unknown to the router) are not listed and lose `clientDaily` and `clientPorts` but keep `clientLastSeen`, (earlier, in the clients checks) that the never-seen static device is not listed while a static ARP entry set on the router is, that `clientHistory` buckets older than 30 days and MACs with only such buckets are gone while a fresh bucket is kept, and that a later periodic check (within about 1 minute) deletes newly dropped old leftovers while keeping a fresh one; container memory is logged (log in `docs/proof/api/retention.log`). The armv5 image is 10.6 MB. Output goes to `docs/proof/api/`.
- Logs page: `internal/routeros` tests cover `Logs` against a real scrubbed fixture (`testdata/log.json`: order, topics, the proplist without `extra-info`, 401) and the fake router's log (seed, one line per `Advance`, the 1000-line cap, `FillLog`); `internal/web/logs_test.go` covers `/api/logs` (fields, order, levels, `total`, the filter: case-insensitive, message only, trimmed; a fresh read per request, the 5000 cap keeping the newest, `502`, `400`, `401` without calling the router, `[]` when empty), the page (title, search, columns, assets loaded before `app.js`, no router call on render), the menu item and icon on every page, and the JS/CSS hooks (no `innerHTML`). `scripts/docker-smoke.sh` checks the page, assets, menu item, the API on the armv5 image (oldest first, fields, levels, new lines between two requests, the filter, `400`, `401`, `502` while the fake router is disconnected from the network, recovery) and writes `docs/proof/api/logs.json`, `logs-filtered.json` and `logs-router-down.json`. The scroll behaviour is proven by `scripts/logs-scroll-proof.mjs` (`docs/proof/api/logs-scroll.log`, `logs-scroll-real.log`).
- Real-router verification (task 10): the armv5 image run against a real RouterOS 7.25.3 hEX S; evidence in `docs/proof/api/real/` and `docs/proof/screenshots/real/`.
- Screenshots with weeks of history: `go run ./cmd/seedhistory -dir <dir>` writes a `state.json` with 30 days of synthetic resource and traffic data (daily cycle, a few 1-5 min traffic bursts a day, growing disk, a 3 h gap 4 days ago); mount that directory as `/data`.
- `./scripts/build-image.sh` produces `dist/mikroarm5-dashboards-armv5.tar` (classic `docker save` layout via `scripts/to-classic-archive.py`, because RouterOS handles the hybrid OCI/docker archive from modern buildx inconsistently) and `dist/mikroarm5-dashboards-armv5-oci.tar` (raw buildx output, fallback).

## Known limitations and future work

- Login throttling: after 5 failed logins within 15 minutes a client IP gets `429` until the window expires; each failed attempt also costs ~300ms. State is in memory (max 1024 IPs) and keyed by the connection's remote address, so behind a reverse proxy all clients share one IP. One shared dashboard account; expose only on the LAN.
- Limited guard against router clock jumps: the hEX S has no RTC. A clock before 2026 (not set after boot) skips the retention check, and days dated after tomorrow are dropped after a jump back, but a large forward jump to a plausible date (e.g. a bad NTP answer) still prunes every daily bucket older than the new "today − 29 days", and a clock in the past puts bytes into a bogus day. The "clock not set" floor is fixed at 2026-01-01, so a wrong clock later than that (e.g. a firmware date from a newer build) is treated as set. Traffic during polls while the clock is not set is not recorded in the history or totals.
- At most 256 devices keep a client stats history (plus the currently connected ones); a device evicted by the cap or forgotten as hidden starts a new graph when it comes back. The graph has no data from before the app version with this feature.
- At most 2048 clients (MACs) keep 30-day totals, plus the ones currently connected; with more devices (e.g. many rotating private Wi-Fi MACs) the least recently seen are dropped and restart from 0 if they come back. Interface totals are capped at 256 interfaces the same way.
- Uptime is shown in Go duration format (`123h4m5s`) rather than RouterOS style (`5d3h4m5s`).
- Plain HTTP is the default, so the login and session cookie cross the LAN unencrypted unless `DASHBOARD_HTTPS=true` is set.
- The generated HTTPS certificate is self-signed and new on every start, so browsers warn after each restart. For a warning-free setup, provide your own certificate in `DATA_DIR/tls` (it is never renewed by the app).
- Sessions are in memory and lost on restart.
- REST traffic to the router is plain HTTP by default (inside the router, but unencrypted). Use `www-ssl` with `ROUTER_SCHEME=https` (and `ROUTER_INSECURE_TLS=true` for a self-signed certificate) for a stronger setup.
- Network traffic history has no samples while the app is down, for the first poll after a restart, or across polls more than 600 s apart; it graphs at most 16 interfaces and, unlike RouterOS Graphing, has no queue graphs. Peaks are measured per poll, so a burst shorter than `POLL_INTERVAL` is already averaged over that poll; the 95th percentile is exact only up to 319 polls per 5 min bucket.
- Rates are averages between polls; the dashboard traffic chart is built in the browser from polled values and is not persisted.
- Up to `PERSIST_INTERVAL` of bucket data is lost on abrupt power loss.
- 30-day totals count only traffic seen while the app runs, plus the delta since last persisted counters after a restart.
- Per-client traffic comes from connection tracking, so: (1) client-to-client traffic inside the same bridge/VLAN is switched in hardware, never reaches conntrack, and is not counted; (2) the final delta of a connection that closes between two polls is lost; (3) traffic while the app is down is not counted (connection counters are kept in memory only); (4) IPv4 only.
- A client whose bridge host entry has aged out is shown with its remembered port (and as wireless when that port is in the AP setting). If its port was never seen since the app started keeping `clientPorts` (or not in the last 30 days), the interface is empty (`-`) and it counts as wired until it sends traffic again, even if it is behind a wireless AP.
- Resource history has no samples while the app is down or the router is unreachable (gaps in the graphs); unlike RouterOS Graphing it has no interface or queue graphs.
- WAN status checks IPv4 default routes only. Routes disabled by netwatch scripts are ignored, so such a setup is judged by the link and DHCP rules only. `outages` counts from when the app started tracking the interface (seeded from the router's `link-downs`), not from a fixed window. No samples while the app is down: an outage that started and ended then is only seen through `link-downs`.
- Possible future work: IPv6/VRF specifics, `Secure` cookie when behind TLS, optional read-only mode without persisted settings.
