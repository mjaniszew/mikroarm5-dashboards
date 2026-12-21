package stats

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros"
)

// goneClients: AA:01 has a bound lease, WT:01 only a waiting (static) lease,
// ST:01 and NW:01 no lease at all; all of them have a live (stale) ARP entry
// and a bridge port. NW:01 was never seen, so it is never listed (see
// unseen_test.go). GN:01 is not on the router.
func goneClients() routeros.ClientData {
	return routeros.ClientData{
		Leases: []routeros.Lease{
			{MAC: "AA:01", Address: "12.0.1.10", Status: "bound", Dynamic: true, LastSeen: 30 * time.Hour},
			{MAC: "WT:01", Address: "12.0.1.30", Status: "waiting", LastSeen: 30 * time.Hour},
		},
		ARP: []routeros.ARPEntry{
			{MAC: "AA:01", Address: "12.0.1.10", Interface: "lan_bridge", Status: "stale", Complete: true},
			{MAC: "WT:01", Address: "12.0.1.30", Interface: "lan_bridge", Status: "stale", Complete: true},
			{MAC: "ST:01", Address: "12.0.1.20", Interface: "lan_bridge", Status: "stale", Complete: true},
			{MAC: "NW:01", Address: "12.0.1.40", Interface: "lan_bridge", Status: "stale", Complete: true},
		},
		Hosts: []routeros.BridgeHost{{MAC: "AA:01", Port: "ether2"}, {MAC: "WT:01", Port: "ether2"},
			{MAC: "ST:01", Port: "ether5"}, {MAC: "NW:01", Port: "ether5"}},
	}
}

func goneState(now time.Time, ago time.Duration) Persisted {
	day := now.Format(dayFormat)
	p := Persisted{ClientLastSeen: map[string]int64{}, ClientDaily: map[string]map[string]Bytes{},
		ClientPorts: map[string]PortSeen{}}
	for _, mac := range []string{"AA:01", "WT:01", "ST:01", "GN:01"} {
		p.ClientLastSeen[mac] = now.Add(-ago).Unix()
		p.ClientDaily[mac] = map[string]Bytes{day: {Rx: 1, Tx: 1}}
		p.ClientPorts[mac] = PortSeen{Port: "ether9", Day: day}
	}
	return p
}

func listed(s Snapshot) []string {
	var macs []string
	for _, c := range s.Clients {
		macs = append(macs, c.MAC)
	}
	slices.Sort(macs)
	return macs
}

// A client without any DHCP lease (bound or not) whose last activity is
// more than 24 h ago is not listed and its per-client data is deleted; its
// last seen time stays until the 30-day pruning, so a leftover ARP entry
// does not bring it back as a never-seen client.
func TestClientsGoneAfter24h(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	e.st.Import(goneState(e.now, 24*time.Hour+time.Minute))
	e.c.setClients(goneClients(), nil)
	s := e.tick(t, 0)
	if got := listed(s); !reflect.DeepEqual(got, []string{"AA:01", "WT:01"}) {
		t.Fatalf("listed %v", got)
	}
	p := e.st.Export()
	for _, mac := range []string{"ST:01", "GN:01"} {
		if _, ok := p.ClientDaily[mac]; ok {
			t.Errorf("%s daily kept", mac)
		}
		if _, ok := p.ClientPorts[mac]; ok {
			t.Errorf("%s port kept", mac)
		}
		if _, ok := p.ClientLastSeen[mac]; !ok {
			t.Errorf("%s last seen dropped", mac)
		}
	}
	for _, mac := range []string{"AA:01", "WT:01"} { // have a lease: kept
		if _, ok := p.ClientDaily[mac]; !ok {
			t.Errorf("%s daily dropped", mac)
		}
		if _, ok := p.ClientPorts[mac]; !ok {
			t.Errorf("%s port dropped", mac)
		}
	}
	// still gone on the next poll
	if got := listed(e.tick(t, 10*time.Second)); !reflect.DeepEqual(got, []string{"AA:01", "WT:01"}) {
		t.Fatalf("second poll listed %v", got)
	}
}

func TestClientsNotGoneWithin24h(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	in := goneState(e.now, 23*time.Hour)
	e.st.Import(in)
	e.c.setClients(goneClients(), nil)
	if got := listed(e.tick(t, 0)); !reflect.DeepEqual(got, []string{"AA:01", "ST:01", "WT:01"}) {
		t.Fatalf("listed %v", got)
	}
	if p := e.st.Export(); len(p.ClientDaily) != 4 || len(p.ClientPorts) != 4 { // NW:01's current port forgotten
		t.Fatalf("daily %v ports %v", p.ClientDaily, p.ClientPorts)
	}
}

// A gone client that shows activity again is listed again.
func TestClientsGoneComesBack(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	e.st.Import(goneState(e.now, 48*time.Hour))
	d := goneClients()
	d.ARP[2].Status = "reachable" // ST:01
	e.c.setClients(d, nil)
	if c := findClient(t, e.tick(t, 0), "ST:01"); !c.Active {
		t.Fatalf("%+v", c)
	}
}

// While the router clock is not set nothing is hidden nor deleted.
func TestClientsGoneClockUnset(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	e.st.Import(goneState(e.now, 48*time.Hour))
	e.now = unsetClock
	e.c.setClients(goneClients(), nil)
	if got := listed(e.tick(t, 0)); !reflect.DeepEqual(got, []string{"AA:01", "NW:01", "ST:01", "WT:01"}) {
		t.Fatalf("listed %v", got)
	}
	if p := e.st.Export(); len(p.ClientDaily) != 4 || len(p.ClientPorts) != 4 {
		t.Fatalf("daily %v ports %v", p.ClientDaily, p.ClientPorts)
	}
}
