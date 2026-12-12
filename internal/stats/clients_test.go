package stats

import (
	"reflect"
	"testing"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros"
)

func mergeFixture() routeros.ClientData {
	return routeros.ClientData{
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
	got := mergeClients(mergeFixture(), []string{"ether3_ap"})
	want := []clientRow{
		{MAC: "AA:02", Name: "Kasia phone", IP: "12.0.10.20", Interface: "ether3_ap", VLAN: 10, Wireless: true},
		{MAC: "AA:01", Name: "laptop", IP: "12.0.1.10", Interface: "ether2"},
		{MAC: "AA:06", Name: "plug", IP: "12.0.20.5", Interface: "vlan20", VLAN: 20},
		{MAC: "AA:07", IP: "12.0.1.77", Interface: "ether3_ap", Wireless: true},
		{MAC: "AA:08", IP: "12.0.1.80", Interface: "wifi1", SSID: "HomeNet", Wireless: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got\n%+v\nwant\n%+v", got, want)
	}
}

func TestMergeClientsNoWirelessSetting(t *testing.T) {
	got := mergeClients(mergeFixture(), nil)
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
	got := mergeClients(d, nil)
	want := []clientRow{{MAC: "AA:0B", Name: "tab", IP: "12.0.1.11", Interface: "ether2"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
}

func TestMergeClientsBoundLeaseWinsOverARP(t *testing.T) {
	d := routeros.ClientData{
		Leases: []routeros.Lease{{MAC: "AA:01", Address: "12.0.1.50", HostName: "pc", Status: "bound"}},
		ARP:    []routeros.ARPEntry{{MAC: "AA:01", Address: "12.0.1.10", Interface: "lan_bridge", Status: "reachable", Complete: true}},
	}
	got := mergeClients(d, nil)
	if len(got) != 1 || got[0].IP != "12.0.1.50" || got[0].Name != "pc" {
		t.Fatalf("%+v", got)
	}
}

func TestMergeClientsWaitingLeaseUsesARPAddress(t *testing.T) {
	d := routeros.ClientData{
		Leases: []routeros.Lease{{MAC: "AA:01", Address: "12.0.1.50", HostName: "pc", Status: "waiting"}},
		ARP:    []routeros.ARPEntry{{MAC: "AA:01", Address: "12.0.1.10", Interface: "lan_bridge", Status: "stale", Complete: true}},
	}
	got := mergeClients(d, nil)
	want := []clientRow{{MAC: "AA:01", Name: "pc", IP: "12.0.1.10", Interface: "lan_bridge"}}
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
	got := mergeClients(d, nil)
	if len(got) != 1 || got[0].Interface != "ether5" || got[0].VLAN != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestMergeClientsIncompleteARPNotConnected(t *testing.T) {
	d := routeros.ClientData{
		Leases: []routeros.Lease{{MAC: "AA:01", Address: "12.0.1.10", Status: "bound"}},
		ARP:    []routeros.ARPEntry{{MAC: "AA:01", Address: "12.0.1.10", Interface: "lan_bridge", Status: "failed"}},
	}
	if got := mergeClients(d, nil); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestMergeClientsSortUnnamedByNumericIP(t *testing.T) {
	d := routeros.ClientData{
		Hosts: []routeros.BridgeHost{{MAC: "AA:01", Port: "e"}, {MAC: "AA:02", Port: "e"}, {MAC: "AA:03", Port: "e"}},
		ARP: []routeros.ARPEntry{
			{MAC: "AA:01", Address: "12.0.1.100"},
			{MAC: "AA:02", Address: "12.0.1.9"},
			{MAC: "AA:03", Address: "12.0.1.20"},
		},
		Leases: []routeros.Lease{{MAC: "AA:03", Address: "12.0.1.20", HostName: "Zed", Status: "bound"}},
	}
	got := mergeClients(d, nil)
	var ips []string
	for _, r := range got {
		ips = append(ips, r.IP)
	}
	if !reflect.DeepEqual(ips, []string{"12.0.1.20", "12.0.1.9", "12.0.1.100"}) {
		t.Fatalf("%v", ips)
	}
}

func TestMergeClientsEmpty(t *testing.T) {
	got := mergeClients(routeros.ClientData{}, nil)
	if got == nil || len(got) != 0 {
		t.Fatalf("%#v", got)
	}
}
