package stats

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros"
)

// unseenClients: every client has a live (stale) ARP entry and a bridge port
// but no activity and no stored last seen. BL:01 has a bound lease, SL:01 a
// static lease that is waiting, WT:01 only a waiting dynamic lease, SA:01 a
// static ARP entry set on the router, NO:01 nothing.
func unseenClients() routeros.ClientData {
	return routeros.ClientData{
		Leases: []routeros.Lease{
			{MAC: "BL:01", Address: "12.0.1.10", Status: "bound", Dynamic: true, LastSeen: routeros.Unknown},
			{MAC: "SL:01", Address: "12.0.1.11", Status: "waiting", LastSeen: routeros.Unknown},
			{MAC: "WT:01", Address: "12.0.1.12", Status: "waiting", Dynamic: true, LastSeen: routeros.Unknown},
		},
		ARP: []routeros.ARPEntry{
			{MAC: "BL:01", Address: "12.0.1.10", Interface: "lan_bridge", Status: "stale", Complete: true},
			{MAC: "SL:01", Address: "12.0.1.11", Interface: "lan_bridge", Status: "stale", Complete: true},
			{MAC: "WT:01", Address: "12.0.1.12", Interface: "lan_bridge", Status: "stale", Complete: true},
			{MAC: "SA:01", Address: "12.0.1.13", Interface: "lan_bridge", Status: "permanent", Complete: true, Static: true},
			{MAC: "NO:01", Address: "12.0.1.14", Interface: "lan_bridge", Status: "stale", Complete: true},
		},
		Hosts: []routeros.BridgeHost{{MAC: "BL:01", Port: "ether2"}, {MAC: "SL:01", Port: "ether2"},
			{MAC: "WT:01", Port: "ether2"}, {MAC: "SA:01", Port: "ether2"}, {MAC: "NO:01", Port: "ether2"},
			{MAC: "SW:01", Port: "ether5"}}, // a switch: bridge port, no IP
	}
}

// A client with no bound lease and no static IP set on the router (static
// lease or static ARP entry) that was never seen active is not listed and
// its per-client data is deleted, also for MACs that are only in the data.
func TestClientsNeverSeenHiddenAndForgotten(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	day := e.now.Format(dayFormat)
	p := Persisted{ClientDaily: map[string]map[string]Bytes{}, ClientPorts: map[string]PortSeen{}}
	for _, mac := range []string{"BL:01", "SL:01", "WT:01", "SA:01", "NO:01", "OLD:01", "SEEN:01"} {
		p.ClientDaily[mac] = map[string]Bytes{day: {Rx: 1}}
		p.ClientPorts[mac] = PortSeen{Port: "ether9", Day: day}
	}
	p.ClientLastSeen = map[string]int64{"SEEN:01": e.now.Add(-time.Hour).Unix()}
	e.st.Import(p)
	e.c.setClients(unseenClients(), nil)
	s := e.tick(t, 0)
	if got := listed(s); !reflect.DeepEqual(got, []string{"BL:01", "SA:01", "SL:01"}) {
		t.Fatalf("listed %v", got)
	}
	got := e.st.Export()
	want := []string{"BL:01", "SA:01", "SEEN:01", "SL:01"} // bound lease, static ARP, seen, static lease
	if k := keys(got.ClientDaily); !reflect.DeepEqual(k, want) {
		t.Errorf("clientDaily %v want %v", k, want)
	}
	if k := keys(got.ClientPorts); !reflect.DeepEqual(k, want) {
		t.Errorf("clientPorts %v want %v", k, want)
	}

	// activity lists it (and records last seen); the next quiet poll keeps it
	d := unseenClients()
	d.ARP[4].Status = "reachable" // NO:01
	e.c.setClients(d, nil)
	if c := findClient(t, e.tick(t, 10*time.Second), "NO:01"); !c.Active {
		t.Fatalf("%+v", c)
	}
	e.c.setClients(unseenClients(), nil)
	if c := findClient(t, e.tick(t, 61*time.Second), "NO:01"); c.Active || c.LastSeen.IsZero() {
		t.Fatalf("%+v", c)
	}
}

// A static IP set on the router (static lease or static ARP entry) also
// keeps a client from being gone after 24 h without activity.
func TestClientsStaticIPNotGone(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	old := e.now.Add(-48 * time.Hour).Unix()
	e.st.Import(Persisted{ClientLastSeen: map[string]int64{"SA:01": old, "NO:01": old}})
	e.c.setClients(unseenClients(), nil)
	if got := listed(e.tick(t, 0)); !reflect.DeepEqual(got, []string{"BL:01", "SA:01", "SL:01"}) {
		t.Fatalf("listed %v", got)
	}
}

// While the router clock is not set nothing is hidden nor deleted.
func TestClientsNeverSeenClockUnset(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	e.st.Import(Persisted{ClientDaily: map[string]map[string]Bytes{"NO:01": {"2026-12-11": {Rx: 1}}}})
	e.now = unsetClock
	e.c.setClients(unseenClients(), nil)
	if got := listed(e.tick(t, 0)); !reflect.DeepEqual(got, []string{"BL:01", "NO:01", "SA:01", "SL:01", "WT:01"}) {
		t.Fatalf("listed %v", got)
	}
	if _, ok := e.st.Export().ClientDaily["NO:01"]; !ok {
		t.Fatal("deleted while the clock is not set")
	}
}

func keys[V any](m map[string]V) []string {
	k := make([]string, 0, len(m))
	for x := range m {
		k = append(k, x)
	}
	slices.Sort(k)
	return k
}
