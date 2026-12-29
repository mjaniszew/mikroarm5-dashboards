package stats

import (
	"reflect"
	"slices"
	"testing"
	"time"
)

// newEnv starts at 12:00 local, a 2 h boundary in whole-hour UTC offsets, so
// the 5 s ticks below stay inside one bucket.
func TestClientHistoryRecorded(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	e.c.setClients(clientA(0, 0), nil)
	e.tick(t, 0) // baseline: nothing recorded
	if p := e.st.Export(); len(p.ClientHistory.Polled) != 0 || len(p.ClientHistory.MACs) != 0 {
		t.Fatalf("baseline recorded %+v", p.ClientHistory)
	}
	e.c.setClients(clientA(500, 1000), nil)
	e.tick(t, 5*time.Second)
	e.c.setClients(clientA(1000, 2000), nil)
	s := e.tick(t, 5*time.Second)

	h := e.st.Export().ClientHistory
	if len(h.Polled) != 1 || h.Polled[0].Ms != 10000 {
		t.Fatalf("polled %+v", h.Polled)
	}
	pts := h.MACs["AA:01"]
	if len(pts) != 1 || pts[0].Rx != 2000 || pts[0].Tx != 1000 || pts[0].T != h.Polled[0].T {
		t.Fatalf("AA:01 %+v", pts)
	}
	v := findClient(t, s, "AA:01")
	if v.Rx30d != pts[0].Rx || v.Tx30d != pts[0].Tx {
		t.Fatalf("history %+v != 30-day totals %d/%d", pts[0], v.Rx30d, v.Tx30d)
	}
}

func TestClientHistoryNotRecordedWithoutClock(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	e.now = unsetClock
	e.c.setClients(clientA(0, 0), nil)
	e.tick(t, 0)
	e.c.setClients(clientA(500, 1000), nil)
	e.tick(t, 5*time.Second)
	if h := e.st.Export().ClientHistory; len(h.Polled) != 0 || len(h.MACs) != 0 {
		t.Fatalf("recorded %+v", h)
	}
}

func recentHistory(now time.Time, macs ...string) *ClientHistory {
	t := now.Unix() - now.Unix()%monthlyStep - monthlyStep
	h := &ClientHistory{Polled: []PolledPoint{{T: t, Ms: 5000}}, MACs: map[string][]ClientPoint{}}
	for _, mac := range macs {
		h.MACs[mac] = []ClientPoint{{T: t, Rx: 1, Tx: 1}}
	}
	return h
}

// a hidden client loses its history with its 30-day totals; HX:01 has only
// history (never seen, not on the router)
func TestClientHistoryForgottenWhenHidden(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	p := goneState(e.now, 24*time.Hour+time.Minute)
	p.ClientHistory = recentHistory(e.now, "AA:01", "WT:01", "ST:01", "GN:01", "HX:01")
	e.st.Import(p)
	e.c.setClients(goneClients(), nil)
	e.tick(t, 0)
	h := e.st.Export().ClientHistory
	for _, mac := range []string{"ST:01", "GN:01", "HX:01"} {
		if _, ok := h.MACs[mac]; ok {
			t.Errorf("%s history kept", mac)
		}
	}
	for _, mac := range []string{"AA:01", "WT:01"} {
		if _, ok := h.MACs[mac]; !ok {
			t.Errorf("%s history dropped", mac)
		}
	}
}

// The current client AA:01 has the older history (no traffic now) and still
// survives the cap; OLD:01 (not on the router, seen 1 h ago so not hidden)
// has the newer bucket and is evicted.
func TestClientHistoryCapKeepsCurrent(t *testing.T) {
	for _, tc := range []struct {
		cap  int
		want []string
	}{{1, []string{"AA:01"}}, {2, []string{"AA:01", "OLD:01"}}} {
		lowerCap(t, &maxClientHistMACs, tc.cap)
		e := newEnv(t, eth(0, 0))
		h := recentHistory(e.now, "OLD:01")
		older := e.now.Add(-48 * time.Hour).Unix()
		older -= older % monthlyStep
		h.MACs["AA:01"] = []ClientPoint{{T: older, Rx: 1, Tx: 1}}
		e.st.Import(Persisted{ClientLastSeen: map[string]int64{"OLD:01": e.now.Add(-time.Hour).Unix()},
			ClientHistory: h})
		e.c.setClients(clientA(0, 0), nil)
		e.tick(t, 0)
		e.tick(t, 5*time.Second)
		var got []string
		for mac := range e.st.Export().ClientHistory.MACs {
			got = append(got, mac)
		}
		slices.Sort(got)
		if !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("cap %d: MACs %v want %v", tc.cap, got, tc.want)
		}
	}
}

func TestClientHistoryExportImport(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	st := NewState()
	if h := st.Export().ClientHistory; h == nil || h.MACs == nil {
		t.Fatalf("new state history %+v", h)
	}
	st.Import(Persisted{})
	if h := st.Export().ClientHistory; h == nil || h.MACs == nil {
		t.Fatalf("imported nil history %+v", h)
	}
	in := recentHistory(now, "A")
	st.Import(Persisted{ClientHistory: in})
	in.MACs["A"][0].Rx = 99 // not aliased with the caller
	st2 := NewState()
	st2.Import(st.Export())
	if got := st2.Export().ClientHistory; !reflect.DeepEqual(got, recentHistory(now, "A")) {
		t.Fatalf("round trip %+v", got)
	}
}

func TestStateClient(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	st := NewState()
	p := emptyPersisted()
	p.ClientHistory = recentHistory(now, "HI:01")
	p.ClientDaily["DY:01"] = map[string]Bytes{now.Format(dayFormat): {Rx: 1}}
	st.Import(p)
	st.snap.Clients = []ClientView{
		{MAC: "MV:01", IP: "10.0.0.5", Old: true},
		{MAC: "MV:01", IP: "10.0.1.5"},
		{MAC: "AA:01", IP: "10.0.0.7"},
	}
	st.snap.ClientsAt, st.snap.ClientsError = now, "conn table down"

	d, ok := st.Client("MV:01")
	if !ok || d.Client == nil || d.Client.IP != "10.0.1.5" || d.Client.Old {
		t.Fatalf("moved device %v %+v", ok, d.Client)
	}
	if !d.Stale || d.Error != "conn table down" || d.UpdatedAt != now {
		t.Fatalf("detail %+v", d)
	}
	d.Client.IP = "changed" // a copy
	if st.snap.Clients[1].IP != "10.0.1.5" {
		t.Fatal("snapshot aliased")
	}
	if d, ok := st.Client("HI:01"); !ok || d.Client != nil {
		t.Fatalf("history only %v %+v", ok, d)
	}
	if d, ok := st.Client("DY:01"); !ok || d.Client != nil {
		t.Fatalf("30-day totals only %v %+v", ok, d)
	}
	if _, ok := st.Client("NO:01"); ok {
		t.Fatal("unknown MAC found")
	}
}

func TestStateClientHistory(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	st := NewState()
	p := emptyPersisted()
	p.ClientHistory = recentHistory(now, "A")
	st.Import(p)
	st.snap.ClientsAt, st.snap.ClientsError = now, "down"
	v := st.ClientHistory(now, "A")
	// 1 B in 5 s = 1.6 bps, in the bucket 2 h before now
	want := []ClientPointView{{T: now.Unix() - 7200, Rx: 1.6, Tx: 1.6}}
	if v.Step != 7200 || v.Window != 2592000 || !equalViews(v.Points, want) {
		t.Fatalf("view %+v want points %+v", v, want)
	}
	if !v.Stale || v.UpdatedAt != now {
		t.Fatalf("stale/updated %+v", v)
	}
	if v := st.ClientHistory(now, "NONE"); v.Points == nil || len(v.Points) != 0 {
		t.Fatalf("unknown MAC %+v", v)
	}
}
