package routeros_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros"
	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros/fake"
)

func TestFakeRouter(t *testing.T) {
	f := fake.New()
	srv := httptest.NewServer(f)
	defer srv.Close()
	c := routeros.New(srv.URL+"/rest", "admin", "admin", false)
	ctx := context.Background()

	before, err := c.Interfaces(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f.AddTraffic("wan_eth1", 10, 20)
	f.Advance()
	after, _ := c.Interfaces(ctx)
	for i := range before {
		if before[i].Name == "wan_eth1" && after[i].RxBytes < before[i].RxBytes+10 {
			t.Errorf("counters did not grow: %v -> %v", before[i], after[i])
		}
	}
	if h, err := c.Health(ctx); err != nil || h.TemperatureC == nil {
		t.Errorf("health %v %v", h, err)
	}
	f.SetHealthTemp(nil)
	if h, _ := c.Health(ctx); h.TemperatureC != nil {
		t.Error("expected nil temp")
	}
	f.FailNext(http.StatusInternalServerError)
	if _, err := c.Identity(ctx); err == nil {
		t.Error("expected injected failure")
	}
	if n, err := c.Identity(ctx); err != nil || n != "hEXer" {
		t.Errorf("identity %q %v", n, err)
	}
	bad := routeros.New(srv.URL+"/rest", "admin", "nope", false)
	if _, err := bad.Resource(ctx); !errors.Is(err, routeros.ErrUnauthorized) {
		t.Errorf("err %v", err)
	}
}

func TestFakeRouterClients(t *testing.T) {
	f := fake.New()
	srv := httptest.NewServer(f)
	defer srv.Close()
	c := routeros.New(srv.URL+"/rest", "admin", "admin", false)
	ctx := context.Background()

	d, err := c.Clients(ctx)
	if err != nil {
		t.Fatal(err)
	}
	arpIface := map[string]string{}
	for _, a := range d.ARP {
		if a.Complete && a.MAC != "" {
			arpIface[a.MAC] = a.Interface
		}
	}
	connected := 0
	for _, ifc := range arpIface {
		switch ifc {
		case "lan_bridge", "vlan10", "vlan20":
			connected++
		}
	}
	if connected < 4 {
		t.Errorf("connected-looking clients = %d, arp = %+v", connected, d.ARP)
	}
	behindAP := map[string]bool{}
	for _, h := range d.Hosts {
		if _, ok := arpIface[h.MAC]; ok && !h.Local && h.Port == "ether3_ap" {
			behindAP[h.MAC] = true
		}
	}
	if len(behindAP) != 2 {
		t.Errorf("clients behind ether3_ap = %v", behindAP)
	}
	servers := map[string]string{}
	for _, s := range d.DHCPServers {
		servers[s.Name] = s.Interface
	}
	if !reflect.DeepEqual(servers, map[string]string{"default_lan_dhcp": "lan_bridge", "sec_lan_dhcp": "vlan10", "iot_lan_dhcp": "vlan20"}) {
		t.Errorf("dhcp servers = %+v", d.DHCPServers)
	}
	for _, l := range d.Leases {
		if l.Server == "" {
			t.Errorf("lease without server: %+v", l)
		}
	}
	if len(d.Leases) == 0 || len(d.VLANs) != 2 || len(d.Wifi) != 0 || len(d.Conns) == 0 {
		t.Errorf("unexpected data: %+v", d)
	}

	leases := map[string]routeros.Lease{}
	for _, l := range d.Leases {
		leases[l.MAC] = l
	}
	if tv := leases["02:00:00:00:00:08"]; tv.Status != "bound" || tv.Address != "12.0.1.236" || tv.HostName != "smart-tv" ||
		!tv.Dynamic || tv.LastSeen != 2*time.Hour+3*time.Minute {
		t.Errorf("idle smart-tv lease = %+v", tv)
	}
	if ph := leases["02:00:00:00:00:02"]; ph.Dynamic || ph.LastSeen <= 0 {
		t.Errorf("pihole must be a static lease with last-seen: %+v", ph)
	}
	var plug []string // moved device: both leases bound
	for _, l := range d.Leases {
		if l.MAC == "02:00:00:00:00:06" && l.Status == "bound" {
			plug = append(plug, l.Server+" "+l.Address)
		}
	}
	if !reflect.DeepEqual(plug, []string{"iot_lan_dhcp 12.0.20.254", "default_lan_dhcp 12.0.1.233"}) {
		t.Errorf("moved iot-plug leases = %v", plug)
	}
	if _, ok := leases["02:00:00:00:00:04"]; ok {
		t.Error("static-IP switch must have no lease")
	}
	arpByMAC := map[string]routeros.ARPEntry{}
	for _, a := range d.ARP {
		arpByMAC[a.MAC] = a
	}
	if a := arpByMAC["02:00:00:00:00:0B"]; !a.Static || a.Address != "12.0.1.5" {
		t.Errorf("static ARP NAS = %+v", a)
	}
	if a := arpByMAC["02:00:00:00:00:09"]; a.Static {
		t.Errorf("leftover dynamic ARP entry is static: %+v", a)
	}
	if a := arpByMAC["02:00:00:00:00:04"]; a.Address != "12.0.1.240" || a.Status != "reachable" || !a.Complete {
		t.Errorf("static-IP switch arp = %+v", a)
	}
	if a := arpByMAC["02:00:00:00:00:08"]; a.Address != "12.0.1.236" || a.Status != "stale" {
		t.Errorf("smart-tv arp = %+v", a)
	}
	for _, cn := range d.Conns {
		if cn.Src == "12.0.1.236" || cn.ReplySrc == "12.0.1.236" || cn.Src == "12.0.1.240" || cn.ReplySrc == "12.0.1.240" {
			t.Errorf("idle clients must have no connections: %+v", cn)
		}
	}
	v6 := map[string][]string{}
	for _, n := range d.IPv6 {
		if n.MAC == "" {
			continue // the failed entry
		}
		v6[n.MAC] = append(v6[n.MAC], n.Address)
	}
	wantV6 := map[string][]string{
		"02:00:00:00:00:05": {"2001:db8:10::250", "fe80::5"},
		"02:00:00:00:00:02": {"fd00::249", "2001:db8:1::249"},
		"02:00:00:00:00:01": {"fe80::1"},
	}
	if !reflect.DeepEqual(v6, wantV6) {
		t.Errorf("ipv6 = %v", v6)
	}

	sum := func(d routeros.ClientData) (n uint64) {
		for _, cn := range d.Conns {
			n += cn.OrigBytes + cn.ReplBytes
		}
		return n
	}
	before := sum(d)
	f.Advance()
	d2, err := c.Clients(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sum(d2) <= before {
		t.Errorf("conn bytes did not grow: %d -> %d", before, sum(d2))
	}

	f.SetWifi([]fake.WifiReg{{MAC: "02:00:00:00:00:09", Interface: "wifi1", SSID: "HomeNet"}})
	d3, err := c.Clients(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(d3.Wifi) != 1 || d3.Wifi[0] != (routeros.WifiReg{MAC: "02:00:00:00:00:09", Interface: "wifi1", SSID: "HomeNet", LastActivity: 20 * time.Millisecond}) {
		t.Errorf("wifi = %+v", d3.Wifi)
	}
	f.SetWifi([]fake.WifiReg{{MAC: "02:00:00:00:00:09", Interface: "wifi1", SSID: "HomeNet", LastActivity: "3s"}})
	if d4, err := c.Clients(ctx); err != nil || len(d4.Wifi) != 1 || d4.Wifi[0].LastActivity != 3*time.Second {
		t.Errorf("wifi = %+v %v", d4.Wifi, err)
	}
}

func TestFakeAdvanceVariesMemoryAndDisk(t *testing.T) {
	f := fake.New()
	srv := httptest.NewServer(f)
	defer srv.Close()
	c := routeros.New(srv.URL+"/rest", "admin", "admin", false)
	ctx := context.Background()
	mem, hdd := map[uint64]bool{}, map[uint64]bool{}
	for range 50 {
		f.Advance()
		r, err := c.Resource(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if r.FreeMem == 0 || r.FreeMem > r.TotalMem || r.FreeHDD == 0 || r.FreeHDD > r.TotalHDD {
			t.Fatalf("out of range: %+v", r)
		}
		if fm := float64(r.FreeMem) / float64(r.TotalMem); fm < 0.30 || fm > 0.90 {
			t.Fatalf("free-memory %.3f of total; want within [0.30, 0.90]", fm)
		}
		if fh := float64(r.FreeHDD) / float64(r.TotalHDD); fh < 0.50 || fh > 0.95 {
			t.Fatalf("free-hdd-space %.3f of total; want within [0.50, 0.95]", fh)
		}
		mem[r.FreeMem], hdd[r.FreeHDD] = true, true
	}
	if len(mem) < 2 || len(hdd) < 2 {
		t.Errorf("distinct free-memory %d, free-hdd-space %d; want >= 2 each", len(mem), len(hdd))
	}
}

func TestFakeRouterGraphing(t *testing.T) {
	f := fake.New()
	srv := httptest.NewServer(f)
	defer srv.Close()
	c := routeros.New(srv.URL+"/rest", "admin", "admin", false)
	rules, err := c.GraphingInterfaces(context.Background())
	if err != nil || len(rules) != 6 || rules[0] != (routeros.GraphingRule{Interface: "all", Disabled: true}) {
		t.Fatalf("%+v %v", rules, err)
	}
	f.SetGraphing([]fake.GraphRule{{Interface: "all"}})
	rules, _ = c.GraphingInterfaces(context.Background())
	if len(rules) != 1 || rules[0] != (routeros.GraphingRule{Interface: "all"}) {
		t.Fatalf("%+v", rules)
	}
	ifs, _ := c.Interfaces(context.Background())
	found := false
	for _, i := range ifs {
		found = found || i.Name == "vlan20"
	}
	if !found {
		t.Error("fake has no vlan20")
	}
}

func fakeClient(t *testing.T, f *fake.Router) *routeros.HTTPClient {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return routeros.New(srv.URL+"/rest", "admin", "admin", false)
}

func ifaceByName(t *testing.T, c *routeros.HTTPClient) map[string]routeros.Interface {
	t.Helper()
	ifs, err := c.Interfaces(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]routeros.Interface{}
	for _, i := range ifs {
		by[i.Name] = i
	}
	return by
}

func TestFakeInterfaceLinkFields(t *testing.T) {
	f := fake.New()
	by := ifaceByName(t, fakeClient(t, f))
	wan := by["wan_eth1"]
	if !wan.Running || wan.LinkDowns != 1 || wan.LastLinkDown != "2026-12-17 03:09:19" || wan.LastLinkUp != "2026-12-17 03:09:38" {
		t.Errorf("wan_eth1 = %+v", wan)
	}
	lte := by["lte1"]
	if lte.Running || lte.LinkDowns != 1 || lte.LastLinkDown == "" || lte.LastLinkUp != "2026-12-11 18:52:24" {
		t.Errorf("lte1 = %+v", lte)
	}
	if e := by["ether2_pihole"]; e.LastLinkUp == "" || e.LastLinkDown != "" || e.LinkDowns != 0 {
		t.Errorf("ether2_pihole = %+v", e)
	}

	// Time keys are omitted when empty, like RouterOS.
	srv := httptest.NewServer(f)
	defer srv.Close()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/rest/interface", nil)
	req.SetBasicAuth("admin", "admin")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var rows []map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&rows); err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r["name"] == "ether2_pihole" {
			if _, ok := r["last-link-down-time"]; ok {
				t.Errorf("ether2_pihole has last-link-down-time: %v", r)
			}
			if r["link-downs"] != "0" {
				t.Errorf("ether2_pihole link-downs = %q", r["link-downs"])
			}
		}
		if r["name"] == "sfp1" {
			if _, ok := r["last-link-up-time"]; ok {
				t.Errorf("sfp1 has last-link-up-time: %v", r)
			}
		}
	}
}

func TestFakeWANAndClock(t *testing.T) {
	c := fakeClient(t, fake.New())
	ctx := context.Background()
	d, err := c.WAN(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantRoutes := []routeros.Route{
		{ID: "*8000001E", Gateway: "1.1.1.1", ImmediateGW: "192.168.2.1%wan_eth1", RoutingTable: "main", Active: true},
		{ID: "*8000001F", Gateway: "8.8.8.8", ImmediateGW: "192.168.2.1%wan_eth1", RoutingTable: "main"},
		{ID: "*80000020", Gateway: "192.168.0.1", ImmediateGW: "192.168.0.1%lte1", VRFInterface: "lte1", RoutingTable: "main"},
	}
	if !reflect.DeepEqual(d.Routes, wantRoutes) {
		t.Errorf("routes = %+v", d.Routes)
	}
	wantDHCP := []routeros.DHCPClient{{Interface: "wan_eth1", Status: "bound"}, {Interface: "lte1", Status: "searching..."}}
	if !reflect.DeepEqual(d.DHCPClients, wantDHCP) {
		t.Errorf("dhcp = %+v", d.DHCPClients)
	}
	loc, err := c.Clock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if name, off := time.Now().In(loc).Zone(); off != 3600 || name != "+01:00" {
		t.Errorf("clock zone %s %d", name, off)
	}
}

func TestFakeSetLink(t *testing.T) {
	f := fake.New()
	at := time.Date(2026, 12, 17, 2, 30, 0, 0, time.UTC) // 03:30:00 at +01:00
	f.SetNow(func() time.Time { return at })
	c := fakeClient(t, f)

	f.SetLink("wan_eth1", false)
	wan := ifaceByName(t, c)["wan_eth1"]
	if wan.Running || wan.LinkDowns != 2 || wan.LastLinkDown != "2026-12-17 03:30:00" || wan.LastLinkUp != "2026-12-17 03:09:38" {
		t.Errorf("after down: %+v", wan)
	}
	f.SetLink("wan_eth1", false) // already down: no new event
	if w := ifaceByName(t, c)["wan_eth1"]; w.LinkDowns != 2 {
		t.Errorf("repeat down counted: %+v", w)
	}

	at = at.Add(90 * time.Second)
	f.SetLink("wan_eth1", true)
	wan = ifaceByName(t, c)["wan_eth1"]
	if !wan.Running || wan.LinkDowns != 2 || wan.LastLinkUp != "2026-12-17 03:31:30" || wan.LastLinkDown != "2026-12-17 03:30:00" {
		t.Errorf("after up: %+v", wan)
	}
	if lt, ok := routeros.ParseTime(wan.LastLinkUp, time.FixedZone("+01:00", 3600)); !ok || !lt.Equal(at) {
		t.Errorf("LastLinkUp %q does not round-trip to %v", wan.LastLinkUp, at)
	}
}

func TestFakeSetRouteInactiveAndDHCPStatus(t *testing.T) {
	f := fake.New()
	c := fakeClient(t, f)
	ctx := context.Background()
	routes := func() map[string]routeros.Route {
		d, err := c.WAN(ctx)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]routeros.Route{}
		for _, r := range d.Routes {
			m[r.ID] = r
		}
		return m
	}
	f.SetRouteInactive("*8000001E", true)
	if r := routes()["*8000001E"]; !r.Inactive || r.Active {
		t.Errorf("inactive: %+v", r)
	}
	f.SetRouteInactive("*8000001E", false)
	if r := routes()["*8000001E"]; r.Inactive || !r.Active {
		t.Errorf("restored: %+v", r)
	}
	f.SetRouteInactive("*8000001F", true)
	f.SetRouteInactive("*8000001F", false)
	if r := routes()["*8000001F"]; r.Inactive || r.Active {
		t.Errorf("backup route must stay not active: %+v", r)
	}

	f.SetDHCPStatus("lte1", "bound")
	d, err := c.WAN(ctx)
	if err != nil || len(d.DHCPClients) != 2 {
		t.Fatalf("dhcp = %+v %v", d.DHCPClients, err)
	}
	if d.DHCPClients[1] != (routeros.DHCPClient{Interface: "lte1", Status: "bound"}) {
		t.Errorf("dhcp = %+v", d.DHCPClients)
	}
}

func TestFakeClockUsesNow(t *testing.T) {
	f := fake.New()
	f.SetNow(func() time.Time { return time.Date(2026, 12, 17, 2, 13, 45, 0, time.UTC) })
	srv := httptest.NewServer(f)
	defer srv.Close()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/rest/system/clock", nil)
	req.SetBasicAuth("admin", "admin")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var m map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		t.Fatal(err)
	}
	if m["date"] != "2026-12-17" || m["time"] != "03:13:45" || m["gmt-offset"] != "+01:00" {
		t.Errorf("clock = %v", m)
	}
}

func TestFakeRouterLogs(t *testing.T) {
	r := fake.New()
	srv := httptest.NewServer(r)
	defer srv.Close()
	c := routeros.New(srv.URL+"/rest", "admin", "admin", false)
	ctx := context.Background()
	first, err := c.Logs(ctx)
	if err != nil || len(first) < 20 {
		t.Fatalf("seed: %d %v", len(first), err)
	}
	var sawErr, sawWarn, sawIP bool
	for i, e := range first {
		if e.ID == "" || e.Time == "" || e.Message == "" || len(e.Topics) == 0 {
			t.Fatalf("incomplete entry %+v", e)
		}
		if i > 0 && e.Time < first[i-1].Time {
			t.Fatalf("not oldest-first at %d: %s < %s", i, e.Time, first[i-1].Time)
		}
		for _, tp := range e.Topics {
			sawErr = sawErr || tp == "error"
			sawWarn = sawWarn || tp == "warning"
		}
		sawIP = sawIP || strings.Contains(e.Message, "12.0.0.1")
	}
	if !sawErr || !sawWarn || !sawIP {
		t.Errorf("seed needs error and warning entries and a message containing 12.0.0.1 (%v %v %v)", sawErr, sawWarn, sawIP)
	}
	r.Advance()
	next, _ := c.Logs(ctx)
	if len(next) != len(first)+1 || next[len(next)-1].ID == first[len(first)-1].ID {
		t.Fatalf("Advance should append one entry: %d -> %d", len(first), len(next))
	}
	for range 1100 {
		r.Advance()
	}
	all, _ := c.Logs(ctx)
	if len(all) != 1000 {
		t.Fatalf("buffer cap: %d, want 1000", len(all))
	}
	ids := map[string]bool{}
	for _, e := range all {
		if ids[e.ID] {
			t.Fatalf("duplicate id %s", e.ID)
		}
		ids[e.ID] = true
	}
}

func TestFakeRouterFillLog(t *testing.T) {
	r := fake.New()
	srv := httptest.NewServer(r)
	defer srv.Close()
	c := routeros.New(srv.URL+"/rest", "admin", "admin", false)
	r.FillLog(5000)
	all, err := c.Logs(context.Background())
	if err != nil || len(all) != 1000 {
		t.Fatalf("FillLog: %d %v", len(all), err)
	}
	for i := 1; i < len(all); i++ {
		if all[i].Time < all[i-1].Time {
			t.Fatalf("not oldest-first at %d", i)
		}
	}
	if last := all[len(all)-1].Time; last > time.Now().Format(time.DateTime) {
		t.Fatalf("entry in the future: %s", last)
	}
	oldest := all[0].ID
	r.Advance()
	if next, _ := c.Logs(context.Background()); len(next) != 1000 || next[0].ID == oldest {
		t.Fatal("a full buffer should drop the oldest line on Advance")
	}
}
