package routeros_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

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
	if len(d3.Wifi) != 1 || d3.Wifi[0] != (routeros.WifiReg{MAC: "02:00:00:00:00:09", Interface: "wifi1", SSID: "HomeNet"}) {
		t.Errorf("wifi = %+v", d3.Wifi)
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
