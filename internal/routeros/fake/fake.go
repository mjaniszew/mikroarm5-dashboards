// Package fake provides an in-memory RouterOS REST server for tests and dev.
package fake

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// Iface is one fake interface. LastUp and LastDown are router-local
// "2006-01-02 15:04:05" timestamps; empty means never.
type Iface struct {
	Name     string
	Type     string
	Running  bool
	Disabled bool
	Rx, Tx   uint64

	LinkDowns        uint64
	LastUp, LastDown string
}

// route is one fake IPv4 default route. seedActive is restored when the
// route becomes active again.
type route struct {
	id, gateway, immediateGW, vrfInterface string
	active, inactive, seedActive           bool
}

// dhcpClient is one fake /ip/dhcp-client row.
type dhcpClient struct{ iface, status string }

// zone is the fake router's local time zone (Europe/Warsaw in winter).
var zone = time.FixedZone("+01:00", 3600)

// Resource is the fake /system/resource state.
type Resource struct {
	CPULoad, CPUCount                    int
	FreeMem, TotalMem, FreeHDD, TotalHDD uint64
	Uptime, Version, Board, Arch         string
}

// WifiReg is one fake Wi-Fi registration table entry. LastActivity is a
// RouterOS duration, "20ms" when empty.
type WifiReg struct{ MAC, Interface, SSID, LastActivity string }

// conn is one fake connection-tracking entry.
type conn struct {
	id, src, replySrc string
	orig, repl        uint64
}

// Static client tables mirroring a real hEX S: lan_bridge with vlan10/vlan20,
// an AP on ether3_ap and a managed switch on ether5_sw.
var (
	fakeLeases = []map[string]string{
		lease("*34", "02:00:00:00:00:01", "12.0.1.251", "phone", "", "bound", "default_lan_dhcp", "8s", true),
		lease("*39", "02:00:00:00:00:02", "12.0.1.249", "pihole", "", "bound", "default_lan_dhcp", "2m10s", false),
		lease("*3D", "02:00:00:00:00:05", "12.0.10.250", "laptop", "Work laptop", "bound", "sec_lan_dhcp", "45s", false),
		lease("*40", "02:00:00:00:00:03", "12.0.10.247", "tablet", "", "bound", "sec_lan_dhcp", "1m30s", true),
		lease("*3A", "02:00:00:00:00:06", "12.0.20.254", "iot-plug", "", "bound", "iot_lan_dhcp", "4m", true),
		lease("*41", "02:00:00:00:00:07", "12.0.1.247", "printer", "", "waiting", "default_lan_dhcp", "3d2h", false),
		// idle: bound lease, stale ARP, no connections
		lease("*42", "02:00:00:00:00:08", "12.0.1.236", "smart-tv", "", "bound", "default_lan_dhcp", "2h3m", true),
		// iot-plug moved from the untagged LAN to vlan20: the old lease stays
		// bound until it expires, its ARP entry failed
		lease("*43", "02:00:00:00:00:06", "12.0.1.233", "iot-plug", "", "bound", "default_lan_dhcp", "25m", true),
	}
	fakeDHCPServers = []map[string]string{
		{".id": "*1", "name": "default_lan_dhcp", "interface": "lan_bridge"},
		{".id": "*2", "name": "sec_lan_dhcp", "interface": "vlan10"},
		{".id": "*3", "name": "iot_lan_dhcp", "interface": "vlan20"},
	}
	fakeARP = []map[string]string{
		arp("*1", "02:00:00:00:00:01", "12.0.1.251", "lan_bridge", "reachable", true),
		arp("*2", "02:00:00:00:00:02", "12.0.1.249", "lan_bridge", "stale", true),
		arp("*3", "02:00:00:00:00:05", "12.0.10.250", "vlan10", "reachable", true),
		arp("*4", "02:00:00:00:00:03", "12.0.10.247", "vlan10", "stale", true),
		arp("*5", "02:00:00:00:00:06", "12.0.20.254", "vlan20", "delay", true),
		arp("*6", "02:00:00:00:00:0A", "192.168.0.1", "lte1", "stale", true),
		arp("*7", "", "12.0.1.247", "lan_bridge", "failed", false),
		// static IP (the managed switch on ether5_sw), no lease, no connections
		arp("*8", "02:00:00:00:00:04", "12.0.1.240", "lan_bridge", "reachable", true),
		arp("*9", "02:00:00:00:00:08", "12.0.1.236", "lan_bridge", "stale", true),
		arp("*A", "02:00:00:00:00:06", "12.0.1.233", "lan_bridge", "failed", false),
		// static-IP device without any lease, only a leftover stale ARP entry:
		// never seen active, so not listed (and gone once its last activity
		// is more than 24 h ago)
		arp("*B", "02:00:00:00:00:09", "12.0.1.239", "lan_bridge", "stale", true),
		// static ARP entry set on the router (a NAS): listed although idle
		staticARP(arp("*C", "02:00:00:00:00:0B", "12.0.1.5", "lan_bridge", "permanent", true)),
	}
	fakeHosts = []map[string]string{
		host("*7A", "02:00:00:00:00:FE", "lan_bridge", "", true),
		host("*79", "02:00:00:00:00:FE", "lan_bridge", "1", true),
		host("*69", "02:00:00:00:00:FD", "ether3_ap", "1", true),
		host("*72", "02:00:00:00:00:04", "ether5_sw", "1", false),
		host("*64", "02:00:00:00:00:01", "ether3_ap", "1", false),
		host("*61", "02:00:00:00:00:03", "ether3_ap", "10", false),
		host("*63", "02:00:00:00:00:02", "ether2_pihole", "1", false),
		host("*5F", "02:00:00:00:00:05", "ether4_sw", "1", false),
		host("*6B", "02:00:00:00:00:05", "ether4_sw", "10", false),
		host("*66", "02:00:00:00:00:06", "ether4_sw", "20", false),
		host("*67", "02:00:00:00:00:08", "ether5_sw", "1", false),
		host("*68", "02:00:00:00:00:09", "ether5_sw", "1", false),
		host("*69", "02:00:00:00:00:0B", "ether5_sw", "1", false),
	}
	fakeIPv6 = []map[string]string{
		neighbor("*1", "02:00:00:00:00:05", "2001:db8:10::250", "vlan10", "reachable"),
		neighbor("*2", "02:00:00:00:00:05", "fe80::5", "vlan10", "stale"),
		neighbor("*3", "02:00:00:00:00:02", "fd00::249", "lan_bridge", "stale"),
		neighbor("*4", "02:00:00:00:00:02", "2001:db8:1::249", "lan_bridge", "stale"),
		neighbor("*5", "02:00:00:00:00:01", "fe80::1", "lan_bridge", "stale"),
		neighbor("*6", "", "2001:db8:1::99", "lan_bridge", "failed"),
	}
	fakeVLANs = []map[string]string{
		{".id": "*A", "name": "vlan10", "vlan-id": "10"},
		{".id": "*B", "name": "vlan20", "vlan-id": "20"},
	}
)

func lease(id, mac, addr, host, comment, status, server, lastSeen string, dynamic bool) map[string]string {
	m := map[string]string{".id": id, "mac-address": mac, "address": addr, "status": status,
		"server": server, "disabled": "false", "last-seen": lastSeen, "dynamic": strconv.FormatBool(dynamic)}
	if status == "bound" {
		m["active-mac-address"], m["active-address"], m["active-server"] = mac, addr, server
	}
	if host != "" {
		m["host-name"] = host
	}
	if comment != "" {
		m["comment"] = comment
	}
	return m
}

func neighbor(id, mac, addr, iface, status string) map[string]string {
	m := map[string]string{".id": id, "address": addr, "interface": iface, "status": status,
		"invalid": "false", "disabled": "false"}
	if mac != "" {
		m["mac-address"] = mac
	}
	return m
}

func arp(id, mac, addr, iface, status string, complete bool) map[string]string {
	m := map[string]string{".id": id, "address": addr, "interface": iface, "status": status,
		"complete": strconv.FormatBool(complete), "dynamic": "true", "invalid": "false", "disabled": "false"}
	if mac != "" {
		m["mac-address"] = mac
	}
	return m
}

// staticARP marks an ARP entry as set on the router.
func staticARP(m map[string]string) map[string]string {
	m["dynamic"] = "false"
	return m
}

func host(id, mac, port, vid string, local bool) map[string]string {
	m := map[string]string{".id": id, "mac-address": mac, "on-interface": port, "interface": port,
		"local": strconv.FormatBool(local), "invalid": "false", "disabled": "false"}
	if vid != "" {
		m["vid"] = vid
	}
	return m
}

// GraphRule is one /tool/graphing/interface rule.
type GraphRule struct {
	Interface string
	Disabled  bool
}

// Router is an http.Handler emulating the RouterOS REST API.
type Router struct {
	User, Password string

	mu       sync.Mutex
	res      Resource
	temp     *float64
	ifaces   []Iface
	graphing []GraphRule
	identity string
	failNext []int
	wifi     []WifiReg
	conns    []conn
	nextConn int
	routes   []route
	dhcp     []dhcpClient
	nowFn    func() time.Time // nil means time.Now
	logs     []logLine
	nextLog  int
}

// SetNow sets the clock used for link events and /system/clock; nil
// restores time.Now.
func (r *Router) SetNow(fn func() time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nowFn = fn
}

// now returns the current fake router-local time. Callers hold r.mu.
func (r *Router) now() time.Time {
	if r.nowFn != nil {
		return r.nowFn().In(zone)
	}
	return time.Now().In(zone)
}

// New returns a Router with data resembling a real hEX S.
func New() *Router {
	t := 53.0
	r := &Router{
		User: "admin", Password: "admin",
		res: Resource{
			CPULoad: 3, CPUCount: 2,
			FreeMem: 444403712, TotalMem: 536870912,
			FreeHDD: 108593152, TotalHDD: 134217728,
			Uptime: "1h49m15s", Version: "7.25.3", Board: "hEX S", Arch: "arm",
		},
		temp:     &t,
		identity: "hEXer",
		conns: []conn{
			{id: "*9B", src: "12.0.10.250:52100", replySrc: "160.79.104.10:443", orig: 867263, repl: 213386},
			{id: "*9C", src: "12.0.1.251:40122", replySrc: "142.250.147.188:443", orig: 4902, repl: 9467},
			{id: "*9D", src: "12.0.10.247:61000", replySrc: "57.144.112.141:443", orig: 14914, repl: 7238},
			{id: "*9E", src: "12.0.20.254:51234", replySrc: "192.168.0.1:53", orig: 65, repl: 127},
			{id: "*9F", src: "203.0.113.7:40000", replySrc: "12.0.1.249:443", orig: 1200, repl: 5400},
			{id: "*A0", src: "12.0.1.249:5353", replySrc: "12.0.1.251:5353"},
		},
		nextConn: 0xA1,
		graphing: []GraphRule{{"all", true}, {"lan_bridge", false}, {"vlan10", false},
			{"wan_eth1", false}, {"lte1", false}, {"vlan20", false}},
		ifaces: []Iface{
			{Name: "ether2_pihole", Type: "ether", Running: true, Rx: 19505, Tx: 2489882, LastUp: "2026-12-11 18:52:25"},
			{Name: "ether3_ap", Type: "ether", Running: true, Rx: 4373423, Tx: 13528573, LastUp: "2026-12-11 18:52:27"},
			{Name: "wan_eth1", Type: "ether", Running: true, Rx: 285402747, Tx: 31000000,
				LinkDowns: 1, LastDown: "2026-12-17 03:09:19", LastUp: "2026-12-17 03:09:38"},
			{Name: "sfp1", Type: "ether", Running: false},
			{Name: "lan_bridge", Type: "bridge", Running: true, Rx: 90000000, Tx: 280000000, LastUp: "2026-12-11 18:52:22"},
			{Name: "lo", Type: "loopback", Running: true, LastUp: "2026-12-11 18:52:22"},
			{Name: "lte1", Type: "lte", Running: false,
				LinkDowns: 1, LastDown: "2026-12-17 02:40:00", LastUp: "2026-12-11 18:52:24"},
			{Name: "vlan10", Type: "vlan", Running: true, Rx: 1000, Tx: 2000, LastUp: "2026-12-11 18:52:22"},
			{Name: "vlan20", Type: "vlan", Running: true, Rx: 500, Tx: 800, LastUp: "2026-12-11 18:52:22"},
		},
		routes: []route{
			{id: "*8000001E", gateway: "1.1.1.1", immediateGW: "192.168.2.1%wan_eth1", active: true, seedActive: true},
			{id: "*8000001F", gateway: "8.8.8.8", immediateGW: "192.168.2.1%wan_eth1"},
			{id: "*80000020", gateway: "192.168.0.1", immediateGW: "192.168.0.1%lte1", vrfInterface: "lte1"},
		},
		dhcp: []dhcpClient{{"wan_eth1", "bound"}, {"lte1", "searching..."}},
	}
	r.seedLog()
	return r
}

// SetGraphing replaces the /tool/graphing/interface rules.
func (r *Router) SetGraphing(list []GraphRule) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.graphing = append([]GraphRule(nil), list...)
}

// SetInterfaces replaces the interface list.
func (r *Router) SetInterfaces(ifs []Iface) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ifaces = append([]Iface(nil), ifs...)
}

// AddTraffic adds to the counters of the named interface.
func (r *Router) AddTraffic(name string, rx, tx uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.ifaces {
		if r.ifaces[i].Name == name {
			r.ifaces[i].Rx += rx
			r.ifaces[i].Tx += tx
		}
	}
}

// SetLink changes the link state of the named interface like a cable
// unplug/replug: going down bumps LinkDowns and stamps LastDown, going up
// stamps LastUp. Setting the current state again is a no-op.
func (r *Router) SetLink(name string, running bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.ifaces {
		f := &r.ifaces[i]
		if f.Name != name || f.Running == running {
			continue
		}
		f.Running = running
		ts := r.now().Format(time.DateTime)
		if running {
			f.LastUp = ts
		} else {
			f.LinkDowns++
			f.LastDown = ts
		}
	}
}

// SetRouteInactive marks the default route with the given .id inactive (as
// when check-gateway fails, which also clears active) or restores it.
func (r *Router) SetRouteInactive(id string, inactive bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.routes {
		if x := &r.routes[i]; x.id == id {
			x.inactive = inactive
			x.active = !inactive && x.seedActive
		}
	}
}

// SetDHCPStatus sets the status of the DHCP client on iface (e.g. "bound",
// "searching...").
func (r *Router) SetDHCPStatus(iface, status string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.dhcp {
		if r.dhcp[i].iface == iface {
			r.dhcp[i].status = status
		}
	}
}

// SetResource replaces the resource data.
func (r *Router) SetResource(res Resource) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.res = res
}

// SetHealthTemp sets the temperature; nil removes the sensor.
func (r *Router) SetHealthTemp(t *float64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.temp = t
}

// SetWifi replaces the Wi-Fi registration table (empty by default).
func (r *Router) SetWifi(list []WifiReg) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.wifi = append([]WifiReg(nil), list...)
}

// FailNext makes the next request (after auth) respond with status.
// Calls queue up.
func (r *Router) FailNext(status int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failNext = append(r.failNext, status)
}

// Advance grows counters of running interfaces and connections by plausible
// random amounts and nudges CPU load, temperature, free memory and free disk.
// A connection with no bytes yet is replaced by a new one (new .id), as if it
// had closed. One log line is appended, as if something happened.
func (r *Router) Advance() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.ifaces {
		if !r.ifaces[i].Running || r.ifaces[i].Type == "loopback" {
			continue
		}
		r.ifaces[i].Rx += uint64(rand.IntN(2_000_000))
		r.ifaces[i].Tx += uint64(rand.IntN(500_000))
	}
	for i := range r.conns {
		if r.conns[i].orig == 0 && r.conns[i].repl == 0 {
			r.conns[i].id = fmt.Sprintf("*%X", r.nextConn)
			r.nextConn++
		}
		r.conns[i].orig += 1 + uint64(rand.IntN(50_000))
		r.conns[i].repl += 1 + uint64(rand.IntN(400_000))
	}
	r.appendLog(r.now())
	r.res.CPULoad = rand.IntN(40)
	r.res.FreeMem = walk(r.res.FreeMem, r.res.TotalMem, 4<<20, 0.30, 0.90)
	r.res.FreeHDD = walk(r.res.FreeHDD, r.res.TotalHDD, 64<<10, 0.50, 0.95)
	if r.temp != nil {
		t := 45 + float64(rand.IntN(200))/10
		r.temp = &t
	}
}

// walk moves v by a random amount in [-step, step] and clamps the result to
// [lo*total, hi*total]. A zero total leaves v unchanged.
func walk(v, total uint64, step int64, lo, hi float64) uint64 {
	if total == 0 {
		return v
	}
	n := int64(v) + rand.Int64N(2*step+1) - step
	minV, maxV := int64(float64(total)*lo), int64(float64(total)*hi)
	return uint64(min(max(n, minV), maxV))
}

func (r *Router) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	u, p, ok := req.BasicAuth()
	if !ok || u != r.User || p != r.Password {
		writeErr(w, http.StatusUnauthorized, "Unauthorized")
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.failNext) > 0 {
		st := r.failNext[0]
		r.failNext = r.failNext[1:]
		writeErr(w, st, "Injected failure")
		return
	}
	var body any
	switch req.URL.Path {
	case "/rest/system/resource":
		x := r.res
		body = map[string]string{
			"architecture-name": x.Arch, "board-name": x.Board, "version": x.Version,
			"cpu-count": strconv.Itoa(x.CPUCount), "cpu-load": strconv.Itoa(x.CPULoad),
			"free-memory": u64(x.FreeMem), "total-memory": u64(x.TotalMem),
			"free-hdd-space": u64(x.FreeHDD), "total-hdd-space": u64(x.TotalHDD),
			"uptime": x.Uptime, "platform": "MikroTik",
		}
	case "/rest/system/health":
		list := []map[string]string{{".id": "*D", "name": "voltage", "type": "V", "value": "23.7"}}
		if r.temp != nil {
			list = append(list, map[string]string{
				".id": "*1BBD", "name": "board-temperature1", "type": "C",
				"value": strconv.FormatFloat(*r.temp, 'f', -1, 64),
			})
		}
		body = list
	case "/rest/interface":
		list := make([]map[string]string, 0, len(r.ifaces))
		for i, f := range r.ifaces {
			m := map[string]string{
				".id": "*" + strconv.Itoa(i+1), "name": f.Name, "type": f.Type,
				"running": strconv.FormatBool(f.Running), "disabled": strconv.FormatBool(f.Disabled),
				"rx-byte": u64(f.Rx), "tx-byte": u64(f.Tx), "link-downs": u64(f.LinkDowns),
			}
			if f.LastUp != "" {
				m["last-link-up-time"] = f.LastUp
			}
			if f.LastDown != "" {
				m["last-link-down-time"] = f.LastDown
			}
			list = append(list, m)
		}
		body = list
	case "/rest/ip/route":
		// Only default routes exist, so the dst-address filter is implicit.
		list := make([]map[string]string, 0, len(r.routes))
		for _, x := range r.routes {
			m := map[string]string{
				".id": x.id, "dst-address": "0.0.0.0/0", "gateway": x.gateway, "immediate-gw": x.immediateGW,
				"routing-table": "main", "inactive": strconv.FormatBool(x.inactive),
			}
			if x.active { // RouterOS omits active when false
				m["active"] = "true"
			}
			if x.vrfInterface != "" {
				m["vrf-interface"], m["dynamic"], m["dhcp"] = x.vrfInterface, "true", "true"
			} else {
				m["dynamic"], m["static"], m["check-gateway"] = "false", "true", "ping"
			}
			list = append(list, m)
		}
		body = list
	case "/rest/ip/dhcp-client":
		list := make([]map[string]string, 0, len(r.dhcp))
		for i, x := range r.dhcp {
			list = append(list, map[string]string{
				".id": "*" + strconv.Itoa(i+1), "interface": x.iface, "status": x.status, "disabled": "false",
			})
		}
		body = list
	case "/rest/system/clock":
		now := r.now()
		body = map[string]string{
			"date": now.Format(time.DateOnly), "time": now.Format(time.TimeOnly), "gmt-offset": "+01:00",
			"dst-active": "false", "time-zone-autodetect": "true", "time-zone-name": "Europe/Warsaw",
		}
	case "/rest/tool/graphing/interface":
		list := make([]map[string]string, 0, len(r.graphing))
		for i, g := range r.graphing {
			list = append(list, map[string]string{".id": "*" + strconv.Itoa(i+1), "interface": g.Interface,
				"disabled": strconv.FormatBool(g.Disabled), "allow-address": "0.0.0.0/0", "store-on-disk": "false"})
		}
		body = list
	case "/rest/log":
		body = r.logBody()
	case "/rest/system/identity":
		body = map[string]string{"name": r.identity}
	case "/rest/ip/dhcp-server/lease":
		body = fakeLeases
	case "/rest/ip/dhcp-server":
		body = fakeDHCPServers
	case "/rest/ip/arp":
		body = fakeARP
	case "/rest/interface/bridge/host":
		body = fakeHosts
	case "/rest/ipv6/neighbor":
		body = fakeIPv6
	case "/rest/interface/vlan":
		body = fakeVLANs
	case "/rest/interface/wifi/registration-table":
		list := make([]map[string]string, 0, len(r.wifi))
		for i, x := range r.wifi {
			list = append(list, map[string]string{
				".id": "*" + strconv.Itoa(i+1), "mac-address": x.MAC, "interface": x.Interface, "ssid": x.SSID,
				"last-activity": cmp.Or(x.LastActivity, "20ms"),
			})
		}
		body = list
	case "/rest/ip/firewall/connection":
		list := make([]map[string]string, 0, len(r.conns))
		for _, x := range r.conns {
			list = append(list, map[string]string{
				".id": x.id, "src-address": x.src, "reply-src-address": x.replySrc,
				"orig-bytes": u64(x.orig), "repl-bytes": u64(x.repl),
			})
		}
		body = list
	default:
		writeErr(w, http.StatusNotFound, "no such command")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

func u64(v uint64) string { return strconv.FormatUint(v, 10) }

func writeErr(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": status, "message": msg})
}
