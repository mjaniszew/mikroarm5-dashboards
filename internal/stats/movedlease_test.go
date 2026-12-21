package stats

import (
	"reflect"
	"testing"
	"time"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros"
)

// movedClient mirrors a real case: an IoT device moved from the untagged LAN
// to vlan20. Both DHCP leases stay bound until the old one expires; the ARP
// entry of the old address failed and the bridge host is on VID 20.
func movedClient() routeros.ClientData {
	return routeros.ClientData{
		Leases: []routeros.Lease{
			{MAC: "C4:E7:AE:01:C0:89", Address: "12.0.1.235", Status: "bound", Dynamic: true,
				Server: "default_lan_dhcp", LastSeen: 11*time.Minute + 35*time.Second},
			{MAC: "C4:E7:AE:01:C0:89", Address: "12.0.20.249", Status: "bound", Dynamic: true,
				Server: "iot_lan_dhcp", LastSeen: 10*time.Minute + 58*time.Second},
		},
		DHCPServers: testServers,
		VLANs:       testVLANs,
		ARP: []routeros.ARPEntry{
			{MAC: "C4:E7:AE:01:C0:89", Address: "12.0.1.235", Interface: "lan_bridge", Status: "failed"},
			{MAC: "C4:E7:AE:01:C0:89", Address: "12.0.20.249", Interface: "vlan20", Status: "stale", Complete: true},
		},
		Hosts: []routeros.BridgeHost{{MAC: "C4:E7:AE:01:C0:89", Port: "ether3_ap", VID: 20}},
	}
}

func TestMergeClientsOneRowPerLease(t *testing.T) {
	got := merge(movedClient(), []string{"ether3_ap"}, nil)
	const mac = "C4:E7:AE:01:C0:89"
	want := []clientRow{
		{MAC: mac, IP: "12.0.1.235", Interface: "ether3_ap", Wireless: true, DHCP: true, Old: true},
		{MAC: mac, IP: "12.0.20.249", Interface: "ether3_ap", VLAN: 20, Wireless: true, DHCP: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got\n%+v\nwant\n%+v", got, want)
	}
}

func TestMergeClientsCurrentLease(t *testing.T) {
	lease := func(ip string, seen time.Duration) routeros.Lease {
		return routeros.Lease{MAC: "AA:01", Address: ip, Status: "bound", Server: "default_lan_dhcp", LastSeen: seen}
	}
	unk := routeros.Unknown
	tests := []struct {
		name    string
		leases  []routeros.Lease
		arp     []routeros.ARPEntry
		current string
	}{
		{"most recent last-seen", []routeros.Lease{lease("12.0.1.1", time.Hour), lease("12.0.1.2", time.Minute)}, nil, "12.0.1.2"},
		{"known beats unknown", []routeros.Lease{lease("12.0.1.1", unk), lease("12.0.1.2", time.Hour)}, nil, "12.0.1.2"},
		{"all unknown: first", []routeros.Lease{lease("12.0.1.1", unk), lease("12.0.1.2", unk)}, nil, "12.0.1.1"},
		{"tie: first", []routeros.Lease{lease("12.0.1.1", time.Minute), lease("12.0.1.2", time.Minute)}, nil, "12.0.1.1"},
		{"live arp beats last-seen", []routeros.Lease{lease("12.0.1.1", time.Hour), lease("12.0.1.2", time.Minute)},
			[]routeros.ARPEntry{{MAC: "aa:01", Address: "12.0.1.1", Status: "stale", Complete: true},
				{MAC: "AA:01", Address: "12.0.1.2", Status: "failed"}}, "12.0.1.1"},
	}
	for _, tc := range tests {
		rows := merge(routeros.ClientData{Leases: tc.leases, ARP: tc.arp, DHCPServers: testServers}, nil, nil)
		if len(rows) != 2 {
			t.Fatalf("%s: %+v", tc.name, rows)
		}
		for _, r := range rows {
			if r.Old == (r.IP == tc.current) {
				t.Errorf("%s: %s Old=%v, current is %s", tc.name, r.IP, r.Old, tc.current)
			}
		}
	}
}

func TestMergeClientsDuplicateLeaseOneRow(t *testing.T) {
	l := routeros.Lease{MAC: "AA:01", Address: "12.0.1.1", Status: "bound", Server: "default_lan_dhcp"}
	rows := merge(routeros.ClientData{Leases: []routeros.Lease{l, l}, DHCPServers: testServers}, nil, nil)
	if len(rows) != 1 || rows[0].Old {
		t.Fatalf("%+v", rows)
	}
}

// IPv6 neighbours go to the row of the lease whose DHCP server interface they
// are on; the rest to the current row.
func TestMergeClientsMovedIPv6(t *testing.T) {
	d := movedClient()
	d.IPv6 = []routeros.IPv6Neighbor{
		{MAC: "C4:E7:AE:01:C0:89", Address: "fe80::1", Interface: "lan_bridge", Status: "stale"},
		{MAC: "C4:E7:AE:01:C0:89", Address: "fe80::20", Interface: "vlan20", Status: "stale"},
		{MAC: "C4:E7:AE:01:C0:89", Address: "fe80::99", Interface: "other", Status: "stale"},
	}
	got := map[string][]string{}
	for _, r := range merge(d, nil, nil) {
		got[r.IP] = r.IPv6
	}
	want := map[string][]string{"12.0.1.235": {"fe80::1"}, "12.0.20.249": {"fe80::20", "fe80::99"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
}

// The old-lease row only uses its own address: traffic to it, a reachable ARP
// entry for it and its lease last-seen. Device-wide signals (Wi-Fi, IPv6,
// the stored last seen) and the live rates of the other address stay on the
// current row.
func TestClientsMovedActivityAndRates(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	data := func(n uint64) routeros.ClientData {
		d := movedClient()
		d.ARP[1].Status = "reachable"
		d.Conns = []routeros.Connection{conn("*1", "12.0.20.249", "1.1.1.1", 10*n, 100*n)}
		return d
	}
	e.c.setClients(data(1), nil)
	e.tick(t, 0) // baseline
	e.c.setClients(data(2), nil)
	s := e.tick(t, 10*time.Second)
	var old, cur ClientView
	for _, v := range s.Clients {
		switch v.IP {
		case "12.0.1.235":
			old = v
		case "12.0.20.249":
			cur = v
		}
	}
	if !cur.Active || !cur.LastSeen.Equal(e.now) || cur.RxBps != 80 || cur.TxBps != 8 {
		t.Fatalf("current %+v", cur)
	}
	if old.Active || !old.LastSeen.Equal(e.now.Add(-(11*time.Minute + 35*time.Second))) || old.RxBps != 0 || old.TxBps != 0 {
		t.Fatalf("old %+v", old)
	}
	if old.Rx30d != cur.Rx30d || cur.Rx30d != 100 {
		t.Fatalf("30d old %d cur %d", old.Rx30d, cur.Rx30d)
	}
	if got := e.st.Export().ClientLastSeen["C4:E7:AE:01:C0:89"]; got != e.now.Unix() {
		t.Fatalf("stored %d", got)
	}
}
