package routeros

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestClientsParsesAllTables(t *testing.T) {
	c := newClient(fixtureServer(t, nil))
	d, err := c.Clients(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	wantLeases := []Lease{
		{MAC: "02:00:00:00:00:01", Address: "12.0.1.251", HostName: "phone", Status: "bound", Server: "default_lan_dhcp",
			Dynamic: true, LastSeen: 12 * time.Second},
		{MAC: "02:00:00:00:00:02", Address: "12.0.1.249", HostName: "pihole", Status: "bound", Server: "default_lan_dhcp",
			LastSeen: 2*time.Hour + 15*time.Minute + 54*time.Second},
		{MAC: "02:00:00:00:00:05", Address: "12.0.10.250", HostName: "laptop", Comment: "Work laptop", Status: "bound", Server: "sec_lan_dhcp",
			LastSeen: Unknown},
		{MAC: "02:00:00:00:00:06", Address: "12.0.20.254", HostName: "iot-plug", Status: "bound", Server: "iot_lan_dhcp",
			Dynamic: true, LastSeen: Unknown},
		{MAC: "02:00:00:00:00:07", Address: "12.0.1.247", HostName: "printer", Status: "waiting", Server: "default_lan_dhcp",
			LastSeen: 3*24*time.Hour + 19*time.Hour + 44*time.Minute + 2*time.Second},
	}
	if !reflect.DeepEqual(d.Leases, wantLeases) {
		t.Errorf("leases =\n%+v\nwant\n%+v", d.Leases, wantLeases)
	}
	wantARP := []ARPEntry{
		{MAC: "02:00:00:00:00:01", Address: "12.0.1.251", Interface: "lan_bridge", Status: "stale", Complete: true},
		{MAC: "", Address: "172.18.0.3", Interface: "containers_bridge", Status: "failed"},
		{MAC: "02:00:00:00:00:05", Address: "12.0.10.250", Interface: "vlan10", Status: "reachable", Complete: true},
		{MAC: "02:00:00:00:00:06", Address: "12.0.20.254", Interface: "vlan20", Status: "reachable", Complete: true},
		{MAC: "02:00:00:00:00:0A", Address: "192.168.0.1", Interface: "lte1", Status: "stale", Complete: true},
		{MAC: "02:00:00:00:00:0B", Address: "12.0.1.5", Interface: "lan_bridge", Status: "permanent", Complete: true, Static: true},
	}
	if !reflect.DeepEqual(d.ARP, wantARP) {
		t.Errorf("arp =\n%+v\nwant\n%+v", d.ARP, wantARP)
	}
	wantHosts := []BridgeHost{
		{MAC: "02:00:00:00:00:FE", Port: "lan_bridge", Local: true},
		{MAC: "02:00:00:00:00:04", Port: "ether5_sw", VID: 1},
		{MAC: "02:00:00:00:00:01", Port: "ether3_ap", VID: 1},
		{MAC: "02:00:00:00:00:05", Port: "ether4_sw", VID: 1},
		{MAC: "02:00:00:00:00:05", Port: "ether4_sw", VID: 10},
		{MAC: "02:00:00:00:00:06", Port: "ether3_ap", VID: 20},
	}
	if !reflect.DeepEqual(d.Hosts, wantHosts) {
		t.Errorf("hosts =\n%+v\nwant\n%+v", d.Hosts, wantHosts)
	}
	wantServers := []DHCPServer{
		{Name: "default_lan_dhcp", Interface: "lan_bridge"},
		{Name: "sec_lan_dhcp", Interface: "vlan10"},
		{Name: "iot_lan_dhcp", Interface: "vlan20"},
	}
	if !reflect.DeepEqual(d.DHCPServers, wantServers) {
		t.Errorf("dhcp servers = %+v", d.DHCPServers)
	}
	if want := []VLAN{{Name: "vlan10", ID: 10}, {Name: "vlan20", ID: 20}}; !reflect.DeepEqual(d.VLANs, want) {
		t.Errorf("vlans = %+v", d.VLANs)
	}
	if want := []WifiReg{{MAC: "02:00:00:00:00:09", Interface: "wifi1", SSID: "HomeNet", LastActivity: 1180 * time.Millisecond}}; !reflect.DeepEqual(d.Wifi, want) {
		t.Errorf("wifi = %+v", d.Wifi)
	}
	wantIPv6 := []IPv6Neighbor{
		{MAC: "02:00:00:00:00:05", Address: "2001:db8:10::25", Interface: "vlan10", Status: "reachable"},
		{MAC: "02:00:00:00:00:05", Address: "fe80::5", Interface: "vlan10", Status: "stale"},
		{MAC: "", Address: "2001:db8::99", Interface: "lan_bridge", Status: "failed"},
	}
	if !reflect.DeepEqual(d.IPv6, wantIPv6) {
		t.Errorf("ipv6 =\n%+v\nwant\n%+v", d.IPv6, wantIPv6)
	}
	wantConns := []Connection{
		{ID: "*9B", Src: "12.0.10.250", ReplySrc: "160.79.104.10", OrigBytes: 867263, ReplBytes: 213386},
		{ID: "*F6", Src: "12.0.1.251", ReplySrc: "142.250.147.188", OrigBytes: 4902, ReplBytes: 9467},
		{ID: "*F8", Src: "12.0.20.254", ReplySrc: "192.168.0.1", OrigBytes: 65, ReplBytes: 127},
		{ID: "*FA", Src: "12.0.1.249", ReplySrc: "12.0.1.1"},
	}
	if !reflect.DeepEqual(d.Conns, wantConns) {
		t.Errorf("conns =\n%+v\nwant\n%+v", d.Conns, wantConns)
	}
}

func TestClientsLeaseFallsBackToPlainFields(t *testing.T) {
	c := newClient(fixtureServer(t, map[string]string{"/rest/ip/dhcp-server/lease": `[
		{"mac-address":"aa:bb:cc:00:00:01","address":"12.0.1.5","status":"bound","active-address":"12.0.1.6","active-mac-address":"aa:bb:cc:00:00:02","server":"old_dhcp","active-server":"new_dhcp"},
		{"mac-address":"aa:bb:cc:00:00:03","address":"12.0.1.7","status":"waiting","server":"old_dhcp"}]`}))
	d, err := c.Clients(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []Lease{
		{MAC: "AA:BB:CC:00:00:02", Address: "12.0.1.6", Status: "bound", Server: "new_dhcp", LastSeen: Unknown},
		{MAC: "AA:BB:CC:00:00:03", Address: "12.0.1.7", Status: "waiting", Server: "old_dhcp", LastSeen: Unknown},
	}
	if !reflect.DeepEqual(d.Leases, want) {
		t.Errorf("leases = %+v", d.Leases)
	}
}

func TestClientsOddDurationsAreUnknown(t *testing.T) {
	c := newClient(fixtureServer(t, map[string]string{
		"/rest/ip/dhcp-server/lease": `[{"mac-address":"aa:bb:cc:00:00:01","address":"12.0.1.5","status":"bound","last-seen":"x1"},
			{"mac-address":"aa:bb:cc:00:00:02","address":"12.0.1.6","status":"bound","last-seen":"5m","dynamic":"true"}]`,
		"/rest/interface/wifi/registration-table": `[{"mac-address":"02:00:00:00:00:09","last-activity":"soon"},{"mac-address":"02:00:00:00:00:0A"}]`,
	}))
	d, err := c.Clients(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if d.Leases[0].LastSeen != Unknown || d.Leases[1].LastSeen != 5*time.Minute || !d.Leases[1].Dynamic || d.Leases[0].Dynamic {
		t.Errorf("leases = %+v", d.Leases)
	}
	if d.Wifi[0].LastActivity != Unknown || d.Wifi[1].LastActivity != Unknown {
		t.Errorf("wifi = %+v", d.Wifi)
	}
}

func TestClientsWifiMissingIsEmpty(t *testing.T) {
	c := newClient(fixtureServer(t, map[string]string{
		"/rest/interface/wifi/registration-table": `400|{"detail":"no such command or directory (wifi)","error":400,"message":"Bad Request"}`,
	}))
	d, err := c.Clients(context.Background())
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(d.Wifi) != 0 {
		t.Errorf("wifi = %+v", d.Wifi)
	}
	if len(d.Conns) == 0 {
		t.Error("other tables must still be read")
	}
}

func TestClientsIPv6MissingIsEmpty(t *testing.T) {
	c := newClient(fixtureServer(t, map[string]string{
		"/rest/ipv6/neighbor": `404|{"detail":"no such command","error":404,"message":"Not Found"}`,
	}))
	d, err := c.Clients(context.Background())
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(d.IPv6) != 0 || len(d.Leases) == 0 {
		t.Errorf("ipv6 = %+v leases %d", d.IPv6, len(d.Leases))
	}
	c = newClient(fixtureServer(t, map[string]string{"/rest/ipv6/neighbor": `500|{"error":500}`}))
	if _, err := c.Clients(context.Background()); err == nil {
		t.Error("ipv6 500 must fail")
	}
	c = newClient(fixtureServer(t, map[string]string{"/rest/ipv6/neighbor": `401|{"error":401}`}))
	if _, err := c.Clients(context.Background()); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("ipv6 401 must not be swallowed: %v", err)
	}
}

func TestClientsLowerCaseIPv6MAC(t *testing.T) {
	c := newClient(fixtureServer(t, map[string]string{
		"/rest/ipv6/neighbor": `[{"address":"fe80::1","mac-address":"aa:bb:cc:dd:ee:ff","interface":"lan_bridge","status":"stale"}]`,
	}))
	d, err := c.Clients(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(d.IPv6) != 1 || d.IPv6[0].MAC != "AA:BB:CC:DD:EE:FF" {
		t.Errorf("ipv6 = %+v", d.IPv6)
	}
}

func TestClientsOtherErrorFails(t *testing.T) {
	c := newClient(fixtureServer(t, map[string]string{"/rest/ip/arp": `500|{"error":500}`}))
	_, err := c.Clients(context.Background())
	var he *HTTPError
	if err == nil || errors.Is(err, ErrUnauthorized) || !errors.As(err, &he) || he.Status != 500 {
		t.Errorf("500: %v", err)
	}
	c = newClient(fixtureServer(t, map[string]string{"/rest/ip/dhcp-server": `500|{"error":500}`}))
	if _, err := c.Clients(context.Background()); !errors.As(err, &he) || he.Status != 500 {
		t.Errorf("dhcp-server 500: %v", err)
	}
	c = newClient(fixtureServer(t, map[string]string{"/rest/ip/arp": `401|{"error":401}`}))
	if _, err := c.Clients(context.Background()); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("401: %v", err)
	}
	c = newClient(fixtureServer(t, map[string]string{"/rest/interface/wifi/registration-table": `401|{"error":401}`}))
	if _, err := c.Clients(context.Background()); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("wifi 401 must not be swallowed: %v", err)
	}
	c = newClient(fixtureServer(t, map[string]string{"/rest/interface/wifi/registration-table": `500|{"error":500}`}))
	if _, err := c.Clients(context.Background()); err == nil {
		t.Error("wifi 500 must fail")
	}
}

func TestClientsBadNumber(t *testing.T) {
	tests := map[string]string{
		"/rest/ip/firewall/connection": `[{".id":"*1","src-address":"1.2.3.4","orig-bytes":"x"}]`,
		"/rest/interface/vlan":         `[{"name":"vlan10","vlan-id":"ten"}]`,
		"/rest/interface/bridge/host":  `[{"mac-address":"02:00:00:00:00:01","vid":"?"}]`,
	}
	for path, body := range tests {
		c := newClient(fixtureServer(t, map[string]string{path: body}))
		_, err := c.Clients(context.Background())
		if err == nil {
			t.Errorf("%s: expected error", path)
			continue
		}
		if path == "/rest/ip/firewall/connection" && !strings.Contains(err.Error(), "orig-bytes") {
			t.Errorf("error should mention field: %v", err)
		}
	}
}

func TestClientsUsesProplist(t *testing.T) {
	var mu sync.Mutex
	queries := map[string]string{}
	srv := fixtureServerRec(t, nil, func(r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		queries[r.URL.Path] = r.URL.RawQuery
	})
	if _, err := newClient(srv).Clients(context.Background()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(queries) != 8 {
		t.Errorf("paths = %v", queries)
	}
	if q := queries["/rest/ip/dhcp-server"]; q != ".proplist=name,interface" {
		t.Errorf("dhcp-server query %q", q)
	}
	if q := queries["/rest/ip/dhcp-server/lease"]; !strings.Contains(q, "active-server") || !strings.Contains(q, ",server") ||
		!strings.Contains(q, "last-seen") || !strings.Contains(q, "dynamic") {
		t.Errorf("lease query %q", q)
	}
	if q := queries["/rest/ip/arp"]; !strings.Contains(q, "dynamic") {
		t.Errorf("arp query %q", q)
	}
	if q := queries["/rest/ipv6/neighbor"]; !strings.Contains(q, "mac-address") || !strings.Contains(q, "status") {
		t.Errorf("ipv6 query %q", q)
	}
	if q := queries["/rest/interface/wifi/registration-table"]; !strings.Contains(q, "last-activity") {
		t.Errorf("wifi query %q", q)
	}
	for p, q := range queries {
		if !strings.HasPrefix(q, ".proplist=") {
			t.Errorf("%s: query %q", p, q)
		}
	}
}

func TestStripPort(t *testing.T) {
	for in, want := range map[string]string{
		"1.2.3.4:80": "1.2.3.4",
		"1.2.3.4":    "1.2.3.4",
		"":           "",
		"fe80::1":    "fe80::1",
	} {
		if got := stripPort(in); got != want {
			t.Errorf("stripPort(%q) = %q, want %q", in, got, want)
		}
	}
}
