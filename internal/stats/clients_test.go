package stats

import (
	"reflect"
	"testing"
	"time"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros"
)

var testServers = []routeros.DHCPServer{
	{Name: "default_lan_dhcp", Interface: "lan_bridge"},
	{Name: "sec_lan_dhcp", Interface: "vlan10"},
	{Name: "iot_lan_dhcp", Interface: "vlan20"},
}

var testVLANs = []routeros.VLAN{{Name: "vlan10", ID: 10}, {Name: "vlan20", ID: 20}}

var testBridges = []string{"lan_bridge"}

// merge runs mergeClients with the lan_bridge bridge and returns the rows.
func merge(d routeros.ClientData, wireless []string, remembered map[string]PortSeen) []clientRow {
	rows, _ := mergeClients(d, wireless, testBridges, remembered)
	return rows
}

func mergeFixture() routeros.ClientData {
	return routeros.ClientData{
		Leases: []routeros.Lease{
			{MAC: "AA:01", Address: "12.0.1.10", HostName: "laptop", Status: "bound", Dynamic: true, Server: "default_lan_dhcp"},
			{MAC: "AA:02", Address: "12.0.10.20", HostName: "phone", Comment: "Kasia phone", Status: "bound", Dynamic: true, Server: "sec_lan_dhcp"},
			{MAC: "AA:03", Address: "12.0.1.30", HostName: "printer", Status: "waiting", Server: "default_lan_dhcp"}, // not connected anywhere
			{MAC: "AA:06", Address: "12.0.20.5", HostName: "plug", Status: "bound", Dynamic: true, Server: "iot_lan_dhcp"},
			{MAC: "AA:08", Address: "12.0.1.80", Status: "bound", Dynamic: true, Server: "default_lan_dhcp"},
		},
		DHCPServers: testServers,
		ARP: []routeros.ARPEntry{
			{MAC: "AA:01", Address: "12.0.1.10", Interface: "lan_bridge", Status: "reachable", Complete: true},
			{MAC: "AA:02", Address: "12.0.10.20", Interface: "vlan10", Status: "stale", Complete: true},
			{MAC: "GW:01", Address: "192.168.0.1", Interface: "lte1", Status: "reachable", Complete: true}, // no lease, not in bridge
			{MAC: "AA:06", Address: "12.0.20.5", Interface: "vlan20", Status: "delay", Complete: true},     // lease+arp only
			{MAC: "AA:07", Address: "12.0.1.77", Interface: "lan_bridge", Status: "reachable", Complete: true},
		},
		Hosts: []routeros.BridgeHost{
			{MAC: "AA:01", Port: "ether2", VID: 1},
			{MAC: "AA:02", Port: "ether4", VID: 1},
			{MAC: "AA:02", Port: "ether3_ap", VID: 10}, // matches vlan10
			{MAC: "SW:01", Port: "ether5", VID: 1},     // switch, no IP
			{MAC: "RT:01", Port: "lan_bridge", Local: true},
			{MAC: "AA:07", Port: "ether3_ap", VID: 1},
		},
		VLANs: []routeros.VLAN{{Name: "vlan10", ID: 10}, {Name: "vlan20", ID: 20}},
		Wifi:  []routeros.WifiReg{{MAC: "AA:08", Interface: "wifi1", SSID: "HomeNet"}},
	}
}

func TestMergeClients(t *testing.T) {
	got := merge(mergeFixture(), []string{"ether3_ap"}, nil)
	want := []clientRow{
		{MAC: "AA:02", Name: "Kasia phone", IP: "12.0.10.20", Interface: "ether3_ap", VLAN: 10, Wireless: true, DHCP: true},
		{MAC: "AA:01", Name: "laptop", IP: "12.0.1.10", Interface: "ether2", DHCP: true},
		{MAC: "AA:06", Name: "plug", IP: "12.0.20.5", VLAN: 20, DHCP: true},
		{MAC: "AA:07", IP: "12.0.1.77", Interface: "ether3_ap", Wireless: true},
		{MAC: "AA:08", IP: "12.0.1.80", Interface: "wifi1", SSID: "HomeNet", Wireless: true, DHCP: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got\n%+v\nwant\n%+v", got, want)
	}
}

func TestMergeClientsNoWirelessSetting(t *testing.T) {
	got := merge(mergeFixture(), nil, nil)
	wireless := map[string]bool{}
	for _, r := range got {
		wireless[r.MAC] = r.Wireless
	}
	if wireless["AA:02"] || wireless["AA:07"] || !wireless["AA:08"] {
		t.Fatalf("%v", wireless)
	}
}

func TestMergeClientsMACCase(t *testing.T) {
	d := routeros.ClientData{
		Leases: []routeros.Lease{{MAC: "aa:0b", Address: "12.0.1.11", HostName: "tab", Status: "bound"}},
		Hosts:  []routeros.BridgeHost{{MAC: "AA:0B", Port: "ether2", VID: 1}},
	}
	got := merge(d, nil, nil)
	want := []clientRow{{MAC: "AA:0B", Name: "tab", IP: "12.0.1.11", Interface: "ether2", DHCP: true, StaticLease: true}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
}

func TestMergeClientsBoundLeaseWinsOverARP(t *testing.T) {
	d := routeros.ClientData{
		Leases: []routeros.Lease{{MAC: "AA:01", Address: "12.0.1.50", HostName: "pc", Status: "bound"}},
		ARP:    []routeros.ARPEntry{{MAC: "AA:01", Address: "12.0.1.10", Interface: "lan_bridge", Status: "reachable", Complete: true}},
	}
	got := merge(d, nil, nil)
	if len(got) != 1 || got[0].IP != "12.0.1.50" || got[0].Name != "pc" {
		t.Fatalf("%+v", got)
	}
}

func TestMergeClientsWaitingLeaseUsesARPAddress(t *testing.T) {
	d := routeros.ClientData{
		Leases: []routeros.Lease{{MAC: "AA:01", Address: "12.0.1.50", HostName: "pc", Status: "waiting"}},
		ARP:    []routeros.ARPEntry{{MAC: "AA:01", Address: "12.0.1.10", Interface: "lan_bridge", Status: "stale", Complete: true}},
		Hosts:  []routeros.BridgeHost{{MAC: "AA:01", Port: "ether2", VID: 1}},
	}
	got := merge(d, nil, nil)
	want := []clientRow{{MAC: "AA:01", Name: "pc", IP: "12.0.1.10", Interface: "ether2"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
}

func TestMergeClientsLowestVID(t *testing.T) {
	d := routeros.ClientData{
		ARP: []routeros.ARPEntry{{MAC: "AA:01", Address: "12.0.1.10", Interface: "lan_bridge", Status: "reachable", Complete: true}},
		Hosts: []routeros.BridgeHost{
			{MAC: "AA:01", Port: "ether4", VID: 20},
			{MAC: "AA:01", Port: "ether5", VID: 5},
		},
	}
	got := merge(d, nil, nil)
	if len(got) != 1 || got[0].Interface != "ether5" || got[0].VLAN != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestMergeClientsIncompleteARP(t *testing.T) {
	// A bound lease is listed regardless of ARP; an ARP-only entry that is
	// not complete is not.
	d := routeros.ClientData{
		Leases: []routeros.Lease{{MAC: "AA:01", Address: "12.0.1.10", Status: "bound"}},
		ARP: []routeros.ARPEntry{
			{MAC: "AA:01", Address: "12.0.1.10", Interface: "lan_bridge", Status: "failed"},
			{MAC: "AA:02", Address: "12.0.1.20", Interface: "lan_bridge", Status: "failed"},
		},
		Hosts: []routeros.BridgeHost{{MAC: "AA:02", Port: "ether2", VID: 1}},
	}
	want := []clientRow{{MAC: "AA:01", IP: "12.0.1.10", DHCP: true, StaticLease: true}}
	if got := merge(d, nil, nil); !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
}

func TestMergeClientsSortUnnamedByNumericIP(t *testing.T) {
	d := routeros.ClientData{
		Hosts: []routeros.BridgeHost{{MAC: "AA:01", Port: "e"}, {MAC: "AA:02", Port: "e"}, {MAC: "AA:03", Port: "e"}},
		ARP: []routeros.ARPEntry{
			{MAC: "AA:01", Address: "12.0.1.100", Status: "reachable", Complete: true},
			{MAC: "AA:02", Address: "12.0.1.9", Status: "reachable", Complete: true},
			{MAC: "AA:03", Address: "12.0.1.20", Status: "reachable", Complete: true},
		},
		Leases: []routeros.Lease{{MAC: "AA:03", Address: "12.0.1.20", HostName: "Zed", Status: "bound"}},
	}
	got := merge(d, nil, nil)
	var ips []string
	for _, r := range got {
		ips = append(ips, r.IP)
	}
	if !reflect.DeepEqual(ips, []string{"12.0.1.20", "12.0.1.9", "12.0.1.100"}) {
		t.Fatalf("%v", ips)
	}
}

func TestMergeClientsEmpty(t *testing.T) {
	got := merge(routeros.ClientData{}, nil, nil)
	if got == nil || len(got) != 0 {
		t.Fatalf("%#v", got)
	}
}

// watchData is the real-router bug: the Apple Watch has a bound lease and a
// stale ARP entry on lan_bridge, but its bridge host entry has aged out.
func watchData() routeros.ClientData {
	return routeros.ClientData{
		Leases:      []routeros.Lease{{MAC: "WA:01", Address: "12.0.1.243", HostName: "Watch", Status: "bound", Server: "default_lan_dhcp"}},
		DHCPServers: testServers,
		VLANs:       testVLANs,
		ARP:         []routeros.ARPEntry{{MAC: "WA:01", Address: "12.0.1.243", Interface: "lan_bridge", Status: "stale", Complete: true}},
	}
}

func TestMergeClientsWatchRememberedPort(t *testing.T) {
	rem := map[string]PortSeen{"WA:01": {Port: "ether3_ap", Day: "2026-12-10"}}
	got := merge(watchData(), []string{"ether3_ap"}, rem)
	want := []clientRow{{MAC: "WA:01", Name: "Watch", IP: "12.0.1.243", Interface: "ether3_ap", Wireless: true, DHCP: true, StaticLease: true}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}

func TestMergeClientsWatchNothingRemembered(t *testing.T) {
	got := merge(watchData(), []string{"ether3_ap"}, nil)
	want := []clientRow{{MAC: "WA:01", Name: "Watch", IP: "12.0.1.243", DHCP: true, StaticLease: true}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}

func TestMergeClientsIgnoresBridgePorts(t *testing.T) {
	d := watchData()
	d.Hosts = []routeros.BridgeHost{{MAC: "WA:01", Port: "lan_bridge", VID: 1}}
	rem := map[string]PortSeen{"WA:01": {Port: "ether3_ap", Day: "2026-12-10"}}
	rows, ports := mergeClients(d, []string{"ether3_ap"}, testBridges, rem)
	if len(rows) != 1 || rows[0].Interface != "ether3_ap" || !rows[0].Wireless {
		t.Fatalf("rows %+v", rows)
	}
	if len(ports) != 0 {
		t.Fatalf("bridge port reported as current: %v", ports)
	}
	// a remembered bridge name (old state) is ignored too
	rows = merge(watchData(), nil, map[string]PortSeen{"WA:01": {Port: "lan_bridge"}})
	if rows[0].Interface != "" {
		t.Fatalf("rows %+v", rows)
	}
}

func TestMergeClientsStaticARPWithHost(t *testing.T) {
	d := routeros.ClientData{
		VLANs: testVLANs,
		ARP:   []routeros.ARPEntry{{MAC: "ST:01", Address: "12.0.10.5", Interface: "vlan10", Status: "reachable", Complete: true}},
		Hosts: []routeros.BridgeHost{{MAC: "ST:01", Port: "ether4", VID: 1}, {MAC: "ST:01", Port: "ether5", VID: 10}},
	}
	got := merge(d, nil, nil)
	want := []clientRow{{MAC: "ST:01", IP: "12.0.10.5", Interface: "ether5", VLAN: 10}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
	// remembered port is enough as well
	d.Hosts = nil
	got = merge(d, nil, map[string]PortSeen{"ST:01": {Port: "ether4"}})
	want[0].Interface = "ether4"
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("remembered: got %+v", got)
	}
}

func TestMergeClientsARPSameIPAsLeaseNotDuplicated(t *testing.T) {
	d := watchData()
	d.ARP = append(d.ARP,
		routeros.ARPEntry{MAC: "XX:99", Address: "12.0.1.243", Interface: "lan_bridge", Status: "reachable", Complete: true},
		routeros.ARPEntry{MAC: "WA:01", Address: "12.0.1.200", Interface: "lan_bridge", Status: "reachable", Complete: true})
	d.Hosts = []routeros.BridgeHost{{MAC: "XX:99", Port: "ether2", VID: 1}, {MAC: "WA:01", Port: "ether3_ap", VID: 1}}
	got := merge(d, nil, nil)
	want := []clientRow{{MAC: "WA:01", Name: "Watch", IP: "12.0.1.243", Interface: "ether3_ap", DHCP: true, StaticLease: true}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}

func TestMergeClientsWANGatewayExcluded(t *testing.T) {
	d := routeros.ClientData{
		ARP: []routeros.ARPEntry{{MAC: "GW:01", Address: "192.168.0.1", Interface: "lte1", Status: "reachable", Complete: true}},
	}
	if got := merge(d, nil, nil); len(got) != 0 {
		t.Fatalf("got %+v", got)
	}
}

func TestMergeClientsVLANFromLeaseServer(t *testing.T) {
	d := routeros.ClientData{
		Leases:      []routeros.Lease{{MAC: "AA:10", Address: "12.0.10.9", HostName: "tv", Status: "bound", Server: "sec_lan_dhcp"}},
		DHCPServers: testServers,
		VLANs:       testVLANs,
	}
	want := []clientRow{{MAC: "AA:10", Name: "tv", IP: "12.0.10.9", VLAN: 10, DHCP: true, StaticLease: true}}
	if got := merge(d, nil, nil); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}

func TestMergeClientsBoundLeaseAlone(t *testing.T) {
	d := routeros.ClientData{
		Leases: []routeros.Lease{{MAC: "AA:11", Address: "12.0.1.9", Comment: "NAS", HostName: "nas", Status: "bound", Server: "default_lan_dhcp"}},
	}
	want := []clientRow{{MAC: "AA:11", Name: "NAS", IP: "12.0.1.9", DHCP: true, StaticLease: true}}
	if got := merge(d, nil, nil); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}

func TestMergeClientsCurrentPorts(t *testing.T) {
	d := routeros.ClientData{
		Leases:      []routeros.Lease{{MAC: "AA:02", Address: "12.0.10.20", Status: "bound", Server: "sec_lan_dhcp"}},
		DHCPServers: testServers,
		VLANs:       testVLANs,
		Hosts: []routeros.BridgeHost{
			{MAC: "AA:02", Port: "ether4", VID: 1},
			{MAC: "AA:02", Port: "ether3_ap", VID: 10},
			{MAC: "SW:01", Port: "ether5", VID: 1},
			{MAC: "RT:01", Port: "ether2", Local: true},
			{MAC: "BR:01", Port: "lan_bridge"},
		},
	}
	_, ports := mergeClients(d, nil, testBridges, nil)
	want := map[string]string{"AA:02": "ether3_ap", "SW:01": "ether5"}
	if !reflect.DeepEqual(ports, want) {
		t.Fatalf("ports %v", ports)
	}
}

func TestUpdateClientPorts(t *testing.T) {
	ports := map[string]PortSeen{
		"AA:01": {Port: "ether2", Day: "2026-11-01"},
		"AA:02": {Port: "ether4", Day: "2026-11-13"}, // exactly 30 days incl. today: kept
		"AA:03": {Port: "ether4", Day: "2026-11-12"}, // older: pruned
	}
	updateClientPorts(ports, map[string]string{"AA:01": "ether3_ap", "AA:04": "ether5"}, "2026-12-12", "2026-11-13", "2026-12-13")
	want := map[string]PortSeen{
		"AA:01": {Port: "ether3_ap", Day: "2026-12-12"},
		"AA:02": {Port: "ether4", Day: "2026-11-13"},
		"AA:04": {Port: "ether5", Day: "2026-12-12"},
	}
	if !reflect.DeepEqual(ports, want) {
		t.Fatalf("ports %v", ports)
	}
}

func conn(id, src, reply string, orig, repl uint64) routeros.Connection {
	return routeros.Connection{ID: id, Src: src, ReplySrc: reply, OrigBytes: orig, ReplBytes: repl}
}

var testIPToMAC = map[string]string{"12.0.1.10": "AA:01", "12.0.10.20": "AA:02"}

func TestAttributeBaseline(t *testing.T) {
	conns := []routeros.Connection{conn("*1", "12.0.1.10", "1.1.1.1", 100, 1000)}
	per, next := attribute(conns, nil, true, testIPToMAC)
	if len(per) != 0 {
		t.Fatalf("per %v", per)
	}
	if next[connKey(conns[0])] != (Bytes{Rx: 1000, Tx: 100}) {
		t.Fatalf("next %v", next)
	}
}

func TestAttributeDeltas(t *testing.T) {
	c1 := conn("*1", "12.0.1.10", "1.1.1.1", 150, 1500)
	c2 := conn("*2", "12.0.1.10", "8.8.8.8", 10, 20)      // new id → full bytes
	c3 := conn("*3", "12.0.1.10", "9.9.9.9", 5, 7)        // counter drop → cur
	c4 := conn("*4", "1.2.3.4", "12.0.10.20", 300, 3000)  // inbound dst-nat to AA:02
	c5 := conn("*5", "12.0.1.10", "12.0.10.20", 40, 400)  // inter-VLAN
	c6 := conn("*6", "12.0.1.1", "1.1.1.1", 99999, 99999) // router's own traffic
	last := map[string]Bytes{
		connKey(c1): {Rx: 500, Tx: 50},
		connKey(c3): {Rx: 70, Tx: 50},
		connKey(c4): {Rx: 1000, Tx: 100},
		"*9|a|b":    {Rx: 1, Tx: 1}, // gone
		connKey(c5): {},
		connKey(c6): {Rx: 1, Tx: 1},
	}
	per, next := attribute([]routeros.Connection{c1, c2, c3, c4, c5, c6}, last, false, testIPToMAC)
	// AA:01: c1 {1000,100} + c2 {20,10} + c3 {7,5} + c5 {400,40}
	// AA:02: c4 {Rx: orig 200, Tx: repl 2000} + c5 mirrored {Rx: 40, Tx: 400}
	want := map[string]Bytes{
		"AA:01": {Rx: 1427, Tx: 155},
		"AA:02": {Rx: 240, Tx: 2400},
	}
	if !reflect.DeepEqual(per, want) {
		t.Fatalf("per %v", per)
	}
	if len(next) != 6 {
		t.Fatalf("next %v", next)
	}
	if _, ok := next["*9|a|b"]; ok {
		t.Fatal("gone conn kept")
	}
	if next[connKey(c1)] != (Bytes{Rx: 1500, Tx: 150}) {
		t.Fatalf("next %v", next[connKey(c1)])
	}
}

func TestConnKeyIncludesEndpoints(t *testing.T) {
	a := conn("*1", "12.0.1.10", "1.1.1.1", 0, 0)
	b := conn("*1", "12.0.1.10", "2.2.2.2", 0, 0)
	if connKey(a) == connKey(b) {
		t.Fatal("reused id with new endpoints must be a new key")
	}
}

func TestMergeClientsDHCPFlag(t *testing.T) {
	d := mergeFixture()
	d.Leases[0].Dynamic = false // laptop: static lease (reservation)
	for i := 1; i < len(d.Leases); i++ {
		d.Leases[i].Dynamic = true
	}
	got := map[string][2]bool{}
	for _, r := range merge(d, nil, nil) {
		got[r.MAC] = [2]bool{r.DHCP, r.StaticLease}
	}
	want := map[string][2]bool{"AA:01": {true, true}, "AA:02": {true, false},
		"AA:06": {true, false}, "AA:08": {true, false}, "AA:07": {false, false}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestIndexIPv6Order(t *testing.T) {
	ns := []routeros.IPv6Neighbor{
		{MAC: "AA:01", Address: "fe80::1", Status: "reachable"},
		{MAC: "AA:01", Address: "fd00::1", Status: "stale"},
		{MAC: "AA:01", Address: "2001:db8::20", Status: "stale"},
		{MAC: "aa:01", Address: "2001:db8::3", Status: "delay"},
		{MAC: "AA:01", Address: "2001:db8::3", Status: "stale"}, // duplicate
		{MAC: "AA:01", Address: "2001:db8::9", Status: "failed"},
		{MAC: "AA:01", Address: "2001:db8::a", Status: "incomplete"},
		{MAC: "AA:02", Address: "2001:db8::2", Status: "reachable"},
		{MAC: "AA:01", Address: "bogus", Status: "reachable"},
		{MAC: "", Address: "2001:db8::5", Status: "stale"},
	}
	got := indexIPv6(ns)
	want := map[string][]string{
		"AA:01": {"2001:db8::3", "2001:db8::20", "fd00::1", "fe80::1"},
		"AA:02": {"2001:db8::2"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got)
	}
}

func TestMergeClientsIPv6(t *testing.T) {
	d := mergeFixture()
	d.IPv6 = []routeros.IPv6Neighbor{
		{MAC: "AA:07", Address: "fe80::7", Status: "stale"},
		{MAC: "AA:01", Address: "2001:db8::1", Status: "reachable"},
	}
	got := map[string][]string{}
	for _, r := range merge(d, nil, nil) {
		got[r.MAC] = r.IPv6
	}
	want := map[string][]string{"AA:01": {"2001:db8::1"}, "AA:02": nil, "AA:06": nil, "AA:07": {"fe80::7"}, "AA:08": nil}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
}

func TestClientActivity(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	unk := routeros.Unknown
	tests := []struct {
		name    string
		d       routeros.ClientData
		traffic Bytes
		want    time.Time
	}{
		{name: "nothing", want: time.Time{}},
		{name: "download", traffic: Bytes{Rx: 1}, want: now},
		{name: "upload", traffic: Bytes{Tx: 1}, want: now},
		{name: "arp reachable", d: routeros.ClientData{ARP: []routeros.ARPEntry{
			{MAC: "AA:01", Address: "12.0.1.10", Status: "stale", Complete: true},
			{MAC: "aa:01", Address: "12.0.1.11", Status: "reachable", Complete: true}}}, want: now},
		{name: "arp stale/delay/probe", d: routeros.ClientData{ARP: []routeros.ARPEntry{
			{MAC: "AA:01", Status: "stale", Complete: true}, {MAC: "AA:01", Status: "delay", Complete: true},
			{MAC: "AA:01", Status: "probe", Complete: true}}}, want: time.Time{}},
		{name: "other mac reachable", d: routeros.ClientData{ARP: []routeros.ARPEntry{
			{MAC: "AA:02", Status: "reachable", Complete: true}}}, want: time.Time{}},
		{name: "ipv6 reachable", d: routeros.ClientData{IPv6: []routeros.IPv6Neighbor{
			{MAC: "AA:01", Address: "fe80::1", Status: "reachable"}}}, want: now},
		{name: "ipv6 stale", d: routeros.ClientData{IPv6: []routeros.IPv6Neighbor{
			{MAC: "AA:01", Address: "fe80::1", Status: "stale"}}}, want: time.Time{}},
		{name: "wifi last activity", d: routeros.ClientData{Wifi: []routeros.WifiReg{
			{MAC: "AA:01", LastActivity: 3 * time.Second}}}, want: now.Add(-3 * time.Second)},
		{name: "wifi unknown", d: routeros.ClientData{Wifi: []routeros.WifiReg{
			{MAC: "AA:01", LastActivity: unk}}}, want: time.Time{}},
		{name: "lease recent", d: routeros.ClientData{Leases: []routeros.Lease{
			{MAC: "AA:01", Status: "bound", LastSeen: 20 * time.Second}}}, want: now.Add(-20 * time.Second)},
		{name: "lease old", d: routeros.ClientData{Leases: []routeros.Lease{
			{MAC: "AA:01", Status: "bound", LastSeen: 2 * time.Hour}}}, want: now.Add(-2 * time.Hour)},
		{name: "lease unknown", d: routeros.ClientData{Leases: []routeros.Lease{
			{MAC: "AA:01", Status: "bound", LastSeen: unk}}}, want: time.Time{}},
		{name: "two leases, most recent wins", d: routeros.ClientData{Leases: []routeros.Lease{
			{MAC: "AA:01", Status: "waiting", LastSeen: 3 * time.Hour},
			{MAC: "AA:01", Status: "bound", LastSeen: 5 * time.Minute},
			{MAC: "AA:01", Status: "bound", LastSeen: unk}}}, want: now.Add(-5 * time.Minute)},
		{name: "latest signal wins", d: routeros.ClientData{
			Leases: []routeros.Lease{{MAC: "AA:01", Status: "bound", LastSeen: 2 * time.Hour}},
			Wifi:   []routeros.WifiReg{{MAC: "AA:01", LastActivity: 7 * time.Second}}}, want: now.Add(-7 * time.Second)},
	}
	for _, tc := range tests {
		tab := indexClientTables(tc.d, nil)
		if got := clientActivity("AA:01", tab, tc.traffic, now); !got.Equal(tc.want) {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}

func TestIsActive(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		last time.Time
		want bool
	}{
		{now, true},
		{now.Add(-60 * time.Second), true},
		{now.Add(-61 * time.Second), false},
		{time.Time{}, false},
	} {
		if got := isActive(tc.last, now); got != tc.want {
			t.Errorf("isActive(%v) = %v", tc.last, got)
		}
	}
}
