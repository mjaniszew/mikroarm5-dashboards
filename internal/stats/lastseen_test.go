package stats

import (
	"reflect"
	"testing"
	"time"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros"
)

// activityClients: AA:01 has a lease last seen 2 h ago, a stale ARP entry and
// one connection; ST:01 has a static IP with a reachable ARP entry.
func activityClients(orig, repl uint64) routeros.ClientData {
	return routeros.ClientData{
		Leases: []routeros.Lease{{MAC: "AA:01", Address: "12.0.1.10", HostName: "laptop", Status: "bound",
			Dynamic: true, LastSeen: 2 * time.Hour}},
		ARP: []routeros.ARPEntry{
			{MAC: "AA:01", Address: "12.0.1.10", Interface: "lan_bridge", Status: "stale", Complete: true},
			{MAC: "ST:01", Address: "12.0.1.20", Interface: "lan_bridge", Status: "reachable", Complete: true},
		},
		IPv6:  []routeros.IPv6Neighbor{{MAC: "AA:01", Address: "2001:db8::10", Status: "stale"}},
		Hosts: []routeros.BridgeHost{{MAC: "AA:01", Port: "ether2", VID: 1}, {MAC: "ST:01", Port: "ether5", VID: 1}},
		Conns: []routeros.Connection{conn("*1", "12.0.1.10", "1.1.1.1", orig, repl)},
	}
}

func TestClientsActivityAndLastSeen(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	e.c.setClients(activityClients(100, 1000), nil)
	s := e.tick(t, 0) // baseline: no traffic credited
	t0 := e.now
	a := findClient(t, s, "AA:01")
	if a.Active || !a.LastSeen.Equal(t0.Add(-2*time.Hour)) || !a.DHCP || a.StaticLease ||
		!reflect.DeepEqual(a.IPv6, []string{"2001:db8::10"}) {
		t.Fatalf("baseline AA:01 %+v", a)
	}
	st := findClient(t, s, "ST:01")
	if !st.Active || !st.LastSeen.Equal(t0) || st.DHCP || st.IPv6 != nil {
		t.Fatalf("baseline ST:01 %+v", st)
	}

	e.c.setClients(activityClients(200, 2000), nil)
	s = e.tick(t, 10*time.Second)
	t1 := e.now
	if a := findClient(t, s, "AA:01"); !a.Active || !a.LastSeen.Equal(t1) {
		t.Fatalf("traffic AA:01 %+v", a)
	}

	// no traffic for 61 s: inactive, last seen stays at t1, not the lease's 2 h
	s = e.tick(t, 61*time.Second)
	if a := findClient(t, s, "AA:01"); a.Active || !a.LastSeen.Equal(t1) {
		t.Fatalf("idle AA:01 %+v", a)
	}
	p := e.st.Export()
	if p.ClientLastSeen["AA:01"] != t1.Unix() || p.ClientLastSeen["ST:01"] != e.now.Unix() {
		t.Fatalf("persisted %v", p.ClientLastSeen)
	}

	// a restarted process keeps the stored last seen (first tick is baseline)
	e2 := newEnv(t, eth(0, 0))
	e2.now = e.now
	e2.st.Import(p)
	e2.c.setClients(activityClients(200, 2000), nil)
	if a := findClient(t, e2.tick(t, 5*time.Second), "AA:01"); a.Active || !a.LastSeen.Equal(t1) {
		t.Fatalf("after restart AA:01 %+v", a)
	}
}

// A stored last seen in the near future (clock stepped back) is clamped to now.
func TestClientsLastSeenFutureClamped(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	e.st.Import(Persisted{ClientLastSeen: map[string]int64{"AA:01": e.now.Add(time.Hour).Unix()}})
	e.c.setClients(activityClients(100, 1000), nil)
	if a := findClient(t, e.tick(t, 0), "AA:01"); !a.LastSeen.Equal(e.now) {
		t.Fatalf("%+v", a)
	}
}

// While the router clock is not set nothing is stored and Active comes only
// from the current poll.
func TestClientsLastSeenClockUnset(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	stored := e.now.Add(-time.Minute).Unix()
	e.st.Import(Persisted{ClientLastSeen: map[string]int64{"AA:01": stored}})
	e.now = unsetClock
	e.c.setClients(activityClients(100, 1000), nil)
	s := e.tick(t, 0)
	if st := findClient(t, s, "ST:01"); !st.Active {
		t.Fatalf("ST:01 %+v", st)
	}
	if a := findClient(t, s, "AA:01"); a.Active {
		t.Fatalf("AA:01 %+v", a)
	}
	if p := e.st.Export(); !reflect.DeepEqual(p.ClientLastSeen, map[string]int64{"AA:01": stored}) {
		t.Fatalf("persisted %v", p.ClientLastSeen)
	}
}

func TestExportImportClientLastSeen(t *testing.T) {
	st := NewState()
	in := map[string]int64{"AA:01": 1_800_000_000}
	st.Import(Persisted{ClientLastSeen: in})
	in["AA:01"] = 1
	p := st.Export()
	if p.ClientLastSeen["AA:01"] != 1_800_000_000 {
		t.Fatalf("aliased with import: %v", p.ClientLastSeen)
	}
	p.ClientLastSeen["AA:01"] = 2
	if st.Export().ClientLastSeen["AA:01"] != 1_800_000_000 {
		t.Fatal("aliased with export")
	}
	st.Import(Persisted{})
	if m := st.Export().ClientLastSeen; m == nil || len(m) != 0 {
		t.Fatalf("nil import: %v", m)
	}
}

func TestEnforceRetentionClientLastSeen(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.Local)
	st := NewState()
	st.Import(Persisted{ClientLastSeen: map[string]int64{
		"OLD":    now.AddDate(0, 0, -31).Unix(),
		"RECENT": now.AddDate(0, 0, -29).Unix(),
		"FUTURE": now.AddDate(0, 0, 2).Unix(),
		"SOON":   now.Add(time.Hour).Unix(),
	}})
	if n := st.EnforceRetention(now); n != 2 {
		t.Fatalf("removed %d", n)
	}
	got := st.Export().ClientLastSeen
	if _, ok := got["RECENT"]; !ok || len(got) != 2 {
		t.Fatalf("%v", got)
	}
}

func TestCapLastSeen(t *testing.T) {
	m := map[string]int64{"A": 30, "B": 10, "C": 20, "D": 5}
	if n := capLastSeen(m, 2, func(k string) bool { return k == "D" }); n != 2 {
		t.Fatalf("evicted %d", n)
	}
	if !reflect.DeepEqual(m, map[string]int64{"A": 30, "D": 5}) {
		t.Fatalf("%v", m)
	}
}
