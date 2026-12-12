# Connected Clients Implementation Plan

> **For agentic workers:** REQUIRED: Use superpowers:subagent-driven-development (if subagents available) or superpowers:executing-plans to implement this plan. Steps use checkbox (`- [ ]`) syntax for tracking.
>
> **Resuming after interruption:** run `git log --oneline -15` and `go test ./... -race`, then continue with the first unchecked step.

**Goal:** Add a "Clients" page with separate wired and wireless lists of connected LAN clients, a "Connected clients" tile on the home dashboard, and a "Wireless Access Point interfaces" setting. Per-client 30-day traffic is kept in memory and saved to the data volume every 10 minutes.

**Architecture:**
- **Router client:** `routeros.Client` gets one new read-only method, `Clients(ctx)`. It fetches six REST tables per poll: DHCP leases, ARP, bridge hosts, VLAN interfaces, the Wi-Fi registration table and the connection-tracking table.
- **Merge:** a pure function in `internal/stats/clients.go` joins these tables by MAC/IP into client rows.
- **Traffic:** per-client bytes come from deltas of the connection-tracking counters (`orig-bytes`/`repl-bytes`) between polls. On the test router these counters include FastTracked traffic, so no router config change is needed.
- **Storage:** the deltas go into per-client (MAC) daily buckets inside the existing `Persisted` state. Those buckets are saved by the existing `PERSIST_INTERVAL=10m` loop.
- **Frontend:** the web layer adds `/clients`, `/api/clients`, a `clients` field in `/api/dashboard`, and the new setting.

**Tech Stack:** Go (stdlib only), vanilla JS/CSS, RouterOS 7.25 REST API, Docker buildx `linux/arm/v5`.

---

## Source spec

- `docs/tasks/add-connected-clients.md`: Definition of Done 1–7 and development rules
- `docs/OVERVIEW.md`: features list (updated in the last task)

## What the real router returns (hEX S, RouterOS 7.25.3, probed 2026-12-12 over HTTPS)

| REST path | Used fields | Notes |
|---|---|---|
| `/ip/dhcp-server/lease` | `mac-address`, `active-mac-address`, `address`, `active-address`, `host-name`, `comment`, `status`, `disabled` | Gives name and IP. `status=bound` means the lease is active. Leases last 12h, so a lease alone does **not** mean the client is connected. |
| `/ip/arp` | `address`, `mac-address`, `interface`, `status`, `complete`, `invalid` | `interface` is the L3 interface (`lan_bridge`, `vlan10`, …). It is used to work out the VLAN. |
| `/interface/bridge/host` | `mac-address`, `on-interface`, `interface`, `vid`, `local`, `invalid` | `on-interface` is the physical port (`ether3_ap`). One MAC can appear once per VLAN (`vid`). `local=true` entries are the router's own MACs. |
| `/interface/vlan` | `name`, `vlan-id` | Maps `vlan10` → `10`. |
| `/interface/wifi/registration-table` | `mac-address`, `interface`, `ssid` | Empty on the hEX S, which has no radio or CAPsMAN. Returns `[]`. A 4xx response (package missing) is treated as an empty list. |
| `/ip/firewall/connection` | `.id`, `src-address`, `reply-src-address`, `orig-bytes`, `repl-bytes` | 55 entries and 9 KB with `.proplist` in 0.13 s. `orig-bytes` already includes `orig-fasttrack-bytes`. Addresses can be `ip` or `ip:port`, so the port is stripped. |

The `/interface/wireless/registration-table` path (legacy wireless package) returns **400 "no such command"** on this router, so it isn't used. Kid-control (`/ip/kid-control/device`) is empty unless a profile is configured. Using it would mean changing router config, so it was rejected.

## Key decisions (confirm in review)

| Topic | Decision |
|---|---|
| Client identity | **MAC address**. 30-day history follows the device even when its IP changes. |
| "Connected" | A MAC is connected if it has an IPv4 address (from ARP or a bound lease) **and** at least one of these holds: (a) a non-local, valid bridge host entry; (b) a Wi-Fi registration entry; (c) a complete ARP entry with status `reachable`/`delay`/`probe`/`stale` plus a DHCP lease. Bridge MACs without any IP (e.g. managed switches) are not listed. ARP-only neighbours without a lease, such as the upstream gateway on `lte1`, are not listed either. |
| Client name | Lease `comment`, else lease `host-name`, else empty (UI shows `-`) |
| Client IP | `active-address` of a **bound** lease, else ARP `address`. Non-bound leases (`waiting`, …) are used only for the name. |
| Interface | Wi-Fi registration `interface`, else the bridge host `on-interface`, else the ARP `interface`. With several bridge host entries: prefer the one whose `vid` matches the client's VLAN, else the lowest `vid`, else the first in API order. |
| VLAN ID | `vlan-id` of the VLAN interface the client's IP is on (ARP `interface` is a `/interface/vlan`). Otherwise empty. On the test router, `vlan10`/`vlan20` clients show 10/20 and `lan_bridge` clients show nothing. |
| Wireless vs wired | Wireless if the client is in the Wi-Fi registration table **or** its interface is in the new "Wireless Access Point interfaces" setting (e.g. `ether3_ap`). Otherwise wired. |
| Wi-Fi name | `ssid` from the Wi-Fi registration table. Empty for clients behind a standalone AP, because the router can't know it (shown as `-`). |
| RX/TX direction | **From the client's point of view.** RX = download to the client = reply bytes of connections it started, TX = upload. This matches the dashboard's "Download/Upload" wording. Columns: "RX speed", "TX speed", "Downloaded (30d)", "Uploaded (30d)". |
| Traffic attribution | Per connection `.id`: delta = current − last (new `.id` → full bytes; a counter drop → current value). Strip the port from `src-address`. If that IP is a client: client TX += orig delta, RX += repl delta. Strip the port from `reply-src-address`. If that IP is a different client (dst-nat / inter-VLAN / inbound): RX += orig delta, TX += repl delta. On the first successful poll after start, everything is baseline only (no bytes, rate 0). |
| Known limits (documented) | 1. Client-to-client traffic inside the same bridge/VLAN is switched in hardware and is never in conntrack, so it isn't counted. 2. The final delta of a connection that closes between two polls (5 s) is lost. 3. Traffic while the app is down isn't counted (connection counters are held in memory only). 4. IPv4 only. |
| Persistence | `Persisted` gets `ClientDaily map[mac]map[day]Bytes` (`json:"clientDaily,omitempty"`) and `Settings.WirelessInterfaces` (`json:"wirelessInterfaces,omitempty"`). `Version` stays 1, and old state files still load. The data is saved by the existing loop, which defaults to `PERSIST_INTERVAL=10m` (DoD 5), plus on shutdown and on settings save. Days older than 30 are pruned. |
| Failure handling | If any client endpoint fails (except a 4xx from the Wi-Fi table), `Clients()` returns an error. The collector logs it, **keeps the hardware/interface snapshot**, keeps the previous client list, and sets `ClientsError`. `/api/clients` returns `stale: true` and the UI shows a banner. |
| Settings API | `POST /api/settings` takes `{"wanInterfaces": "...", "wirelessInterfaces": "..."}`. Each field is optional, and an omitted field is left unchanged. The response adds `wirelessInterfaces` and `unknownWireless`. |
| UI | New left-menu item "Clients" (people icon) between Network and Settings. The page has two cards, "Wired clients (N)" and "Wireless clients (N)", using the same table style as Network. An empty list shows "No Wired Clients" / "No Wireless Clients". Home gets a "Connected clients" card with two big numbers, Wired and Wireless, linking to `/clients`. Settings gets a second card, "Wireless Access Point interfaces". |
| Router load | 6 extra GETs per poll with `.proplist`. The connection table is the only one that grows with traffic. At about 170 B/entry, even 5 000 connections is about 850 KB per poll, which is acceptable for a LAN REST call. If needed later, a separate `CLIENTS_POLL_INTERVAL` could be added, but YAGNI for now. |

## File structure

```
internal/routeros/types.go            # + Lease, ARPEntry, BridgeHost, VLAN, WifiReg, Connection, ClientData; Client.Clients
internal/routeros/clients.go          # NEW: HTTPClient.Clients (6 GETs + parsing)
internal/routeros/clients_test.go     # NEW: fixture-based tests
internal/routeros/testdata/{lease,arp,bridge_host,vlan,wifi_reg,connection}.json   # NEW: scrubbed real responses
internal/routeros/fake/fake.go        # + clients endpoints, Advance grows connection bytes
internal/stats/clients.go             # NEW: mergeClients (pure), clientAccounting (conn deltas → per-MAC bytes)
internal/stats/clients_test.go        # NEW
internal/stats/state.go               # + Settings.WirelessInterfaces, Persisted.ClientDaily, Snapshot.Clients/ClientsError, ClientView, SetSettings change
internal/stats/collector.go           # call Clients() in Tick, apply client data
internal/stats/{collector,state}_test.go   # stub gets Clients(); new tests
internal/web/server.go                # /api/clients, dashboard.clients, settings fields
internal/web/pages.go                 # /clients page
internal/web/templates/clients.html   # NEW
internal/web/templates/{layout,home,settings}.html
internal/web/static/{app.js,app.css}
internal/web/server_test.go
scripts/docker-smoke.sh               # clients checks + proof
docs/OVERVIEW.md, docs/IMPLEMENTATION.md, docs/DEPLOYMENT.md, README.md, docs/PROGRESS.md
docs/proof/api/{clients.json,...}, docs/proof/api/real/clients.json, docs/proof/screenshots/{clients*.png,home*.png}
```

---

## Chunk 1: RouterOS client

### Task 1: Fixtures + types + `HTTPClient.Clients`

**Files:** Create `internal/routeros/clients.go`, `internal/routeros/clients_test.go`, `internal/routeros/testdata/{lease,arp,bridge_host,vlan,wifi_reg,connection}.json`. Modify `internal/routeros/types.go`, `internal/routeros/client_test.go` (fixture map + helper), and the stubs in `internal/stats/collector_test.go` and `internal/web/server_test.go`, which get a no-op `Clients` so every package keeps compiling.

- [x] **Step 1: Capture fixtures.** Fetch each path from the real router with the `.proplist` used in code. Take credentials from env only (`curl -sk -u "$ROUTER_USER:$ROUTER_PASSWORD"`). Scrub them: replace MACs with `02:00:00:00:00:NN` and host names with generic ones (`laptop`, `phone`, `pihole`, `iot-plug`), keep IPs in 12.0.x.x, and keep 3–4 representative rows per table. The rows must include: a client on vlan10 that appears in the bridge host table twice (vid 1 and vid 10), a local bridge entry, a switch MAC with no IP, an ARP-only gateway on `lte1`, and a connection with `ip:port` addresses. `wifi_reg.json` is synthetic (one entry, `ssid: "HomeNet"`) because the real one is `[]`.

- [x] **Step 2: Write failing tests** in `clients_test.go`, reusing `fixtureServer`. Extend its file map with the 6 paths. Today overrides always reply 200, so add a status option: an override body of the form `"<status>|<body>"` (e.g. `"400|{...}"`), where a plain body still means 200, so existing callers are unchanged. Also add an optional `func(*http.Request)` recorder argument via a new `fixtureServerRec` wrapper, used by the proplist test.

```go
func TestClientsParsesAllTables(t *testing.T) {
	srv := fixtureServer(t, nil)
	c := New(srv.URL+"/rest", tUser, tPass, false)
	d, err := c.Clients(context.Background())
	if err != nil { t.Fatal(err) }
	// exact expectations written against the scrubbed fixtures, e.g.:
	// d.Leases[0] == Lease{MAC: "02:00:00:00:00:01", Address: "12.0.1.251", HostName: "phone", Status: "bound"}
	// d.Hosts contains BridgeHost{MAC: "02:00:00:00:00:05", Port: "ether4_sw", VID: 10}
	// d.VLANs == []VLAN{{Name: "vlan10", ID: 10}, {Name: "vlan20", ID: 20}}
	// d.Conns[0] == Connection{ID: "*9B", Src: "12.0.10.250", ReplySrc: "160.79.104.10", OrigBytes: 867263, ReplBytes: 213386}
	// d.Wifi[0] == WifiReg{MAC: "02:00:00:00:00:09", Interface: "wifi1", SSID: "HomeNet"}
}
func TestClientsWifiMissingIsEmpty(t *testing.T)   // override wifi path with HTTP 400 {"detail":"no such command or directory (wifi)"} → no error, len(d.Wifi)==0
func TestClientsOtherErrorFails(t *testing.T)      // override /rest/ip/arp with 500 → error; 401 → errors.Is(err, ErrUnauthorized)
func TestClientsBadNumber(t *testing.T)            // orig-bytes "x" → error mentioning field
func TestClientsUsesProplist(t *testing.T)         // record r.URL.RawQuery per path; each contains ".proplist="
func TestStripPort(t *testing.T)                   // "1.2.3.4:80"→"1.2.3.4", "1.2.3.4"→"1.2.3.4", ""→""
```

- [x] **Step 3: Run** `go test ./internal/routeros/ -run 'Clients|StripPort'`. Expected: FAIL (undefined: `Clients`, types).

- [x] **Step 4: Implement.** In `types.go`:

```go
type Lease struct{ MAC, Address, HostName, Comment, Status string }
type ARPEntry struct {
	MAC, Address, Interface, Status string
	Complete                        bool
}
type BridgeHost struct {
	MAC, Port string // Port = on-interface, falling back to interface
	VID       int    // 0 when absent
	Local     bool
}
type VLAN struct {
	Name string
	ID   int
}
type WifiReg struct{ MAC, Interface, SSID string }
type Connection struct {
	ID, Src, ReplySrc    string // IPs without port
	OrigBytes, ReplBytes uint64
}
// ClientData is the raw material for the connected-clients view.
type ClientData struct {
	Leases []Lease
	ARP    []ARPEntry
	Hosts  []BridgeHost
	VLANs  []VLAN
	Wifi   []WifiReg
	Conns  []Connection
}
```

Add `Clients(ctx context.Context) (ClientData, error)` to the `Client` interface.

In `clients.go`:
- `HTTPClient.Clients` does the 6 GETs with these proplists:
  - `/ip/dhcp-server/lease?.proplist=mac-address,active-mac-address,address,active-address,host-name,comment,status,disabled`
  - `/ip/arp?.proplist=address,mac-address,interface,status,complete,invalid,disabled`
  - `/interface/bridge/host?.proplist=mac-address,on-interface,interface,vid,local,invalid,disabled`
  - `/interface/vlan?.proplist=name,vlan-id`
  - `/interface/wifi/registration-table?.proplist=mac-address,interface,ssid`
  - `/ip/firewall/connection?.proplist=.id,src-address,reply-src-address,orig-bytes,repl-bytes`
- Parsing rules:
  - Leases: skip `disabled=true`; prefer the `active-*` fields over the plain ones.
  - ARP and hosts: skip `invalid`/`disabled` rows.
  - Normalise MACs to upper case.
  - `stripPort` cuts at the last `:` only when the string contains exactly one `:` (IPv4:port).
- For the Wi-Fi GET, a `routeros: GET ...: HTTP 4xx` error that is not `ErrUnauthorized` means an empty list. To support this, add a typed `*HTTPError{Status int}` returned by `get` that wraps the existing message, so callers can `errors.As`. Existing tests must still pass unchanged.

- [x] **Step 4b:** Add `func (s *stubClient) Clients(context.Context) (routeros.ClientData, error) { return routeros.ClientData{}, nil }` to the stats and web test stubs. Tasks 6/7 replace it with real data.
- [x] **Step 5: Run** `go test ./... -race`. Expected: PASS (old and new tests, all packages compile).
- [x] **Step 6: Commit** `feat(routeros): read clients data (leases, arp, bridge hosts, vlans, wifi, connections)`

### Task 2: Fake router serves client tables

**Files:** Modify `internal/routeros/fake/fake.go` and `internal/routeros/fake_test.go`.

- [x] **Step 1: Failing test** in `fake_test.go`: start `httptest.NewServer(fake.New())`, call `routeros.New(...).Clients`, and check:
  - at least 4 connected-looking clients across `lan_bridge`/`vlan10`/`vlan20`, with 2 behind `ether3_ap`
  - after `r.Advance()`, the summed `OrigBytes+ReplBytes` has grown
  - `SetWifi([]fake.WifiReg{...})` shows up in `d.Wifi`

- [x] **Step 2: Run.** Expected FAIL: 404 "no such command" on the new paths.
- [x] **Step 3: Implement.** Add static fake data that mirrors the real topology with scrubbed MACs/names. That means 6 leases (one `waiting`), the ARP entries, bridge hosts (including a switch MAC without an IP and local entries), `vlan10`/`vlan20`, and about 6 connections. `Advance` adds random bytes to the connections; any connection with 0 bytes gets a new `.id` so the "new connection" path is exercised. Wi-Fi defaults to `[]`, with a `SetWifi` setter. Field values must be strings, like the real API.
- [x] **Step 4: Run** `go test ./internal/routeros/... -race`. Expected PASS.
- [x] **Step 5: Commit** `feat(fake): serve clients tables`

## Chunk 2: Stats (merge, accounting, persistence)

### Task 3: Pure merge, `mergeClients`

**Files:** Create `internal/stats/clients.go` and `internal/stats/clients_test.go`.

- [x] **Step 1: Failing table-driven tests** for `mergeClients(d routeros.ClientData, wireless []string) []clientRow`, where `clientRow{MAC, Name, IP, Interface string; VLAN int; SSID string; Wireless bool}`. Cases, one per decision row:

```go
func TestMergeClients(t *testing.T) {
	d := routeros.ClientData{
		Leases: []routeros.Lease{
			{MAC: "AA:01", Address: "12.0.1.10", HostName: "laptop", Status: "bound"},
			{MAC: "AA:02", Address: "12.0.10.20", HostName: "phone", Comment: "Kasia phone", Status: "bound"},
			{MAC: "AA:03", Address: "12.0.1.30", HostName: "printer", Status: "waiting"}, // not connected anywhere
			{MAC: "AA:06", Address: "12.0.20.5", HostName: "plug", Status: "bound"},
			{MAC: "AA:08", Address: "12.0.1.80", Status: "bound"},
		},
		ARP: []routeros.ARPEntry{
			{MAC: "AA:01", Address: "12.0.1.10", Interface: "lan_bridge", Status: "reachable", Complete: true},
			{MAC: "AA:02", Address: "12.0.10.20", Interface: "vlan10", Status: "stale", Complete: true},
			{MAC: "GW:01", Address: "192.168.0.1", Interface: "lte1", Status: "reachable", Complete: true}, // no lease, not in bridge → excluded
			{MAC: "AA:06", Address: "12.0.20.5", Interface: "vlan20", Status: "delay", Complete: true},       // lease+arp only → included
			{MAC: "AA:07", Address: "12.0.1.77", Interface: "lan_bridge", Status: "reachable", Complete: true}, // static IP, in bridge
		},
		Hosts: []routeros.BridgeHost{
			{MAC: "AA:01", Port: "ether2", VID: 1},
			{MAC: "AA:02", Port: "ether4", VID: 1},
			{MAC: "AA:02", Port: "ether3_ap", VID: 10}, // matches vlan10 → chosen
			{MAC: "SW:01", Port: "ether5", VID: 1},     // switch, no IP → excluded
			{MAC: "RT:01", Port: "lan_bridge", Local: true},
			{MAC: "AA:07", Port: "ether3_ap", VID: 1},
		},
		VLANs: []routeros.VLAN{{Name: "vlan10", ID: 10}, {Name: "vlan20", ID: 20}},
		Wifi:  []routeros.WifiReg{{MAC: "AA:08", Interface: "wifi1", SSID: "HomeNet"}},
	}
	got := mergeClients(d, []string{"ether3_ap"})
	// named rows first (case-insensitive by name), then unnamed rows by numeric IP
	want := []clientRow{
		{MAC: "AA:02", Name: "Kasia phone", IP: "12.0.10.20", Interface: "ether3_ap", VLAN: 10, Wireless: true},
		{MAC: "AA:01", Name: "laptop", IP: "12.0.1.10", Interface: "ether2"},
		{MAC: "AA:06", Name: "plug", IP: "12.0.20.5", Interface: "vlan20", VLAN: 20},
		{MAC: "AA:07", IP: "12.0.1.77", Interface: "ether3_ap", Wireless: true},
		{MAC: "AA:08", IP: "12.0.1.80", Interface: "wifi1", SSID: "HomeNet", Wireless: true},
	}
	// assert reflect.DeepEqual(got, want)
}
```

  Extra cases: with `wireless=nil`, AA:02/AA:07 are wired; MAC case-insensitivity; a bound lease `active-address` that differs from ARP (lease wins); a `waiting` lease with a different address plus a stale ARP entry (ARP IP wins, lease name is still used); a MAC with bridge host entries vid 20 and vid 5 and no VLAN interface (vid 5 port chosen); empty input → empty (non-nil) slice.
  Sort order: rows with a name first, by name (case-insensitive), then unnamed rows by IP compared numerically (`net/netip`).

- [x] **Step 2: Run** `go test ./internal/stats/ -run MergeClients`. Expected: FAIL (undefined).
- [x] **Step 3: Implement** `mergeClients` following the decision table: index maps by MAC and IP, build the candidate set, pick fields, sort.
- [x] **Step 4: Run.** Expected: PASS.
- [x] **Step 5: Commit** `feat(stats): merge router tables into connected clients`

### Task 4: Connection accounting, `clientTraffic`

**Files:** `internal/stats/clients.go` and `internal/stats/clients_test.go`.

- [x] **Step 1: Failing tests** for `type connCounters map[string]routeros.Bytes`-like state and `func attribute(conns []routeros.Connection, last map[string]Bytes, baseline bool, ipToMAC map[string]string) (perMAC map[string]Bytes, next map[string]Bytes)`:
  - first call with `baseline=true` → `perMAC` empty, `next` holds all counters
  - existing id grows 100/1000 with src=client → client `{Rx:1000, Tx:100}` (RX = repl)
  - new id (not in last, baseline=false) → full bytes counted
  - counter drop (cur < last) → cur counted
  - `ReplySrc` is a client and `Src` isn't (inbound dst-nat) → `{Rx: orig, Tx: repl}`
  - both are clients (inter-VLAN) → both credited, mirrored
  - neither is a client (router's own traffic) → ignored
  - an id missing from the current list is dropped from `next`

- [x] **Step 2: Run.** Expected FAIL. **Step 3: Implement.** **Step 4: Run.** Expected PASS.
- [x] **Step 5: Commit** `feat(stats): per-client traffic from connection-tracking deltas`

### Task 5: State, settings, persistence

**Files:** `internal/stats/state.go` and `internal/stats/state_test.go`.

- [x] **Step 1: Failing tests:**
  - `SetSettings(SettingsInput{Wireless: ptr("ether3_ap, ether3_ap ,wifi1")})` → `Settings().WirelessInterfaces == ["ether3_ap","wifi1"]`, WAN unchanged. Unknown wireless names are reported against the last seen interfaces. The existing WAN tests are updated to use `SettingsInput{WAN: ptr(...)}`.
  - `Export`/`Import` round-trip deep-copies `ClientDaily` and `WirelessInterfaces` (mutating the export doesn't touch the state).
  - `Import` of an old JSON blob without the new fields → `ClientDaily` is a non-nil empty map, and there's no panic.
  - `Snapshot()` deep-copies `Clients`.
  - `SetSettings(SettingsInput{})` changes nothing.
  - `UnknownWireless()` returns configured wireless names not in the last seen interfaces (computed under the lock from `s.seen`, like `unknownNames`).
- [x] **Step 2: Run.** Expected FAIL.
- [x] **Step 3: Implement:**

```go
type Settings struct {
	WANInterfaces      []string `json:"wanInterfaces"`
	WirelessInterfaces []string `json:"wirelessInterfaces,omitempty"`
}
type SettingsInput struct{ WAN, Wireless *string } // nil = unchanged
func (s *State) SetSettings(in SettingsInput) (set Settings, unknownWAN, unknownWireless []string)

// Persisted gains:
ClientDaily map[string]map[string]Bytes `json:"clientDaily,omitempty"` // MAC -> day -> bytes (client view: Rx=download)

type ClientView struct {
	MAC, Name, IP, Interface string
	VLAN                     int // 0 = none
	SSID                     string
	Wireless                 bool
	RxBps, TxBps             float64
	Rx30d, Tx30d             uint64
}
// Snapshot gains:
Clients      []ClientView
ClientsError string
ClientsAt    time.Time
```

  Split the comma-list parsing out of the current `SetSettings` into `parseList(raw string) []string` (DRY). Make `Settings()` and `Export()` copy both lists (via a `Settings.clone()` helper).
  **Update every existing `SetSettings` caller in the same commit** so the build stays green: `internal/web/server.go` (`apiPostSettings`: decode into `struct{ WANInterfaces, WirelessInterfaces *string }` and pass the pointers straight through; the response still lists only WAN unknowns until Task 7), `internal/web/server_test.go`, `internal/stats/collector_test.go` and `internal/stats/state_test.go`.
- [x] **Step 4: Run** `go test ./... -race`. Expected PASS.
- [x] **Step 5: Commit** `feat(stats): wireless AP setting and client history in persisted state`

### Task 6: Collector integration

**Files:** `internal/stats/collector.go` and `internal/stats/collector_test.go` (the stub gets `clients routeros.ClientData` and `clientsErr error`).

- [x] **Step 1: Failing tests:**
  - **Happy path:** with a fake clock, tick 1 is baseline (clients listed, rates 0, 30d 0). Advance 10 s with the conn for client A +1000 repl / +200 orig, then tick 2 → A `RxBps=800`, `TxBps=160`, `Rx30d=1000`, `Tx30d=200`. `Persisted.ClientDaily["A"]["2026-12-11"] == {1000,200}`.
  - **Failure path:** `clientsErr` set on tick 3 → `Tick` returns nil, the snapshot's hardware fields are updated, `Clients` equals tick 2's list, `ClientsError != ""`. Tick 4 succeeds → `ClientsError` cleared, deltas measured against tick 2's counters, elapsed time from tick 2.
  - **Prune:** a `ClientDaily` day older than 30 days is removed. A MAC that is no longer connected keeps its history (it reappears with its 30d totals).
  - **Wireless:** setting `ether3_ap` moves the client to `Wireless=true` on the next tick.
  - **Restart:** after `Import` of persisted `ClientDaily`, the first tick is baseline for connections (no double count) and the 30d totals include the imported history.
  - **Router reboot:** router uptime goes down (the existing `rebooted` detection) and a reused conn `.id` now has a larger counter → that tick is a clients baseline (no bytes credited, rate 0). Also `lastConns` is keyed by `id|src|replySrc`, so a reused id with different endpoints counts as new.
  - **Prune MACs:** a MAC whose days are all older than 30 days is deleted from `ClientDaily` entirely.
  - **Whole tick failure:** a `Resource` error leaves `lastConns`, `prevClientsTick` and `Clients` untouched; the next good tick measures from the last good clients tick.
- [x] **Step 2: Run.** Expected FAIL.
- [x] **Step 3: Implement.** In `Tick`, after the interfaces succeed, call `c.client.Clients(ctx)`; an error is logged as a warning and is not fatal. `apply` gets `cd *routeros.ClientData, cErr error`. The client part lives in a helper `applyClients(now, cd)` in `clients.go`, which runs under the state lock. The collector keeps `lastConns map[string]Bytes`, `prevClientsTick time.Time` and `haveConnBaseline bool` in memory only. The 30-day cutoff/prune reuses the logic from the interface buckets via a shared `pruneDaily(m, cutoff)`, which also deletes keys left with no days. `apply` currently rebuilds `st.snap` from scratch (`collector.go`), so when `cErr != nil` it must carry the previous `Clients` and `ClientsAt` over into the new snapshot and set `ClientsError`. `prevClientsTick`/`lastConns` advance only after a successful `Clients()`. When `rebooted` is true, the clients part is a baseline.
- [x] **Step 4: Run** `go test ./... -race`. Expected PASS.
- [x] **Step 5: Commit** `feat(stats): collect connected clients each poll`

## Chunk 3: Web API + UI

### Task 7: API

**Files:** `internal/web/server.go` and `internal/web/server_test.go` (the stub gets a `Clients` method returning a wired client, a client behind `ether3_ap`, and growing conn bytes).

- [x] **Step 1: Failing tests:**
  - `GET /api/clients` unauthenticated → 401/redirect, as for the other APIs.
  - Authenticated: `{"wired":[{"name":"laptop","ip":"12.0.1.10","interface":"ether2","vlan":null,"ssid":"","rxBps":…,"txBps":…,"rx30d":…,"tx30d":…,"mac":"…"}],"wireless":[],"stale":false,"error":"","updatedAt":"…"}`. The lists are never `null`; `vlan` is `null` when 0.
  - After `POST /api/settings {"wirelessInterfaces":"ether3_ap"}` and a tick, the client moves to `wireless`.
  - `/api/dashboard` contains `"clients":{"wired":1,"wireless":1}`.
  - `POST /api/settings {"wanInterfaces":"wan_eth1"}` leaves wireless untouched, and vice versa. `{}` changes nothing. The response includes `wirelessInterfaces` and `unknownWireless`. `GET /api/settings` includes both, with `unknownWireless` taken from `State.UnknownWireless()`.
- [x] **Step 2: Run.** Expected FAIL. **Step 3: Implement.** **Step 4: Run.** Expected PASS.
- [x] **Step 5: Commit** `feat(web): clients API, dashboard client counts, wireless setting`

### Task 8: Pages and frontend

**Files:** Create `internal/web/templates/clients.html`. Modify `pages.go`, `layout.html`, `home.html`, `settings.html`, `app.js`, `app.css` and `server_test.go`.

- [x] **Step 1: Failing tests:**
  - `GET /clients` (authenticated) → 200. The HTML contains the "Wired clients" and "Wireless clients" headings, plus `No Wired Clients` and `No Wireless Clients` placeholders, and has `data-page="clients"`.
  - The layout nav contains `href="/clients"` with `aria-current` on that page.
  - The home HTML contains the `id="clients-wired"` and `id="clients-wireless"` tile.
  - The settings HTML contains `id="wireless-input"`, prefilled with the saved value (escaped).
- [x] **Step 2: Run.** Expected FAIL.
- [x] **Step 3: Implement:**
  - **`clients.html`:** two `.card` tables with columns Name, IP, Interface, VLAN, Wi-Fi (wireless table only), RX speed, TX speed, Downloaded (30d), Uploaded (30d), plus a stale banner. Each card has a `<p class="empty" id="wired-empty">No Wired Clients</p>`, shown when the list is empty.
  - **`app.js`:** `renderClients` polls `/api/clients`, reusing `td`, `fmtBps`, `fmtBytes`, and shows `-` for empty values. `renderDashboard` fills the tile. `initSettings` handles the second form, posting only its own field.
  - **`layout.html`:** add an `icon-clients` SVG and the menu entry, and update the page-title icon switch.
  - **`home.html`:** add a "Connected clients" card in the System row, styled like the temperature tile (two big mono numbers with "Wired"/"Wireless" labels, linking to `/clients`).
  - **`settings.html`:** add a second card, "Wireless Access Point interfaces", with help text: "Comma separated interface names, e.g. `ether3_ap, wifi1`. Clients seen on these interfaces are listed as wireless. Clients in the router's Wi-Fi registration table are always wireless."
- [x] **Step 4: Run** `go test ./... -race && go vet ./...`. Expected PASS.
- [x] **Step 5: Manual check:** run the fake router and the app locally (README dev commands), open `/`, `/clients` and `/settings` in the browser, and fix layout issues at 1440×900 and 390×844.
- [x] **Step 6: Commit** `feat(ui): clients page, home tile, wireless AP setting`

## Chunk 4: Docker verification, proof, docs

### Task 9: Docker smoke test (fake router)

**Files:** `scripts/docker-smoke.sh`.

- [x] **Step 1:** Extend the script after the WAN settings check:
  - POST `{"wirelessInterfaces":"ether3_ap"}` and wait 2 polls.
  - Save `GET /api/clients` (pretty) → `docs/proof/api/clients.json`, and assert `len(wired)>0`, `len(wireless)>0`, `stale==false`, and that some client has `rxBps>0`.
  - Assert that `/api/dashboard` `clients.wired + clients.wireless` equals the list lengths.
  - After the existing restart step, assert `wirelessInterfaces` survived and that `state.json` contains `clientDaily`. The persist interval in the script is 20s, so wait for it.
- [x] **Step 2: Run** `./scripts/docker-smoke.sh`. Expected: `ALL SMOKE CHECKS PASSED`, with the arm/v5 image still under 15 MB.
- [x] **Step 3: Screenshots (fake router, Docker app):** use headless Chrome at 1440×900 to capture `docs/proof/screenshots/clients.png` (both lists), `clients-no-wireless.png` (wireless setting empty → "No Wireless Clients"), `home.png` (tile; overwrite) and `settings.png` (overwrite).
- [x] **Step 4: Commit** `test(docker): clients smoke checks + screenshots`

### Task 10: Real router in Docker

- [x] **Step 1:** Run the arm/v5 image under QEMU against the real router:
  `docker run ... -e ROUTER_ADDRESS=12.0.1.1 -e ROUTER_SCHEME=https -e ROUTER_INSECURE_TLS=true -e ROUTER_USER -e ROUTER_PASSWORD ...`, with credentials only from the shell environment. Set wireless = `ether3_ap`, wait ≥ 3 polls, generate some traffic, and log `/api/clients`, `/api/dashboard` and `/api/settings` to `docs/proof/api/real/`. **Scrub MACs before committing** (replace them with `02:..` via `python3 -I`), and keep host names as they are only if the user agrees in review; otherwise scrub them too.
- [x] **Step 2:** Screenshots `docs/proof/screenshots/real/clients.png` and `real/home.png` (overwrite). MACs are not a UI column, but real host names and IPs are visible, so **ask the user before committing** real-router screenshots. If they decline, keep them out of git and only show them in the session.
- [x] **Step 3:** Cross-check against `/ip/dhcp-server/lease` and `/interface/bridge/host` on the router, and note any mismatch in PROGRESS.
- [x] **Step 4: Commit** `docs(proof): real-router clients proof`

### Task 11: Documentation

- [x] Update `docs/OVERVIEW.md`:
  - Features: add the Clients page (feature 4) and the home tile.
  - Settings: add the wireless AP field.
  - Renumber the menu.
- [x] Update `docs/IMPLEMENTATION.md`:
  - Data sources table.
  - Merge rules and traffic attribution.
  - The `/api/clients` schema and the settings API change.
  - Persisted format (`clientDaily`, `wirelessInterfaces`).
  - Known limits from the decision table.
- [x] Update `docs/DEPLOYMENT.md`: the REST user's `read` policy is still enough, and it covers `/ip/firewall/connection`. Add a troubleshooting entry for an empty clients list.
- [x] Update `README.md`: the feature sentence.
- [x] Update `docs/PROGRESS.md`: a log entry.
- [x] Run `go test ./... -race && go vet ./...` one final time. Commit `docs: connected clients`. **Do not push.**
