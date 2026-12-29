package stats

import (
	"testing"
	"time"
)

var chT0 = time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC) // bucket start 10:00 (2 h aligned)

func TestClientHistoryAddAndView(t *testing.T) {
	h := NewClientHistory()
	// 2 polls of 5 s in the 10:00 bucket; A has traffic in both, B only in the first
	h.Add(chT0.Add(5*time.Second), map[string]Bytes{"A": {Rx: 1000, Tx: 500}, "B": {Rx: 10}}, 5)
	h.Add(chT0.Add(10*time.Second), map[string]Bytes{"A": {Rx: 1000, Tx: 500}, "B": {}}, 5)
	// a poll in the 12:00 bucket without traffic for anyone
	h.Add(chT0.Add(2*time.Hour+5*time.Second), map[string]Bytes{}, 5)

	if len(h.Polled) != 2 || h.Polled[0].Ms != 10000 {
		t.Fatalf("polled %+v", h.Polled)
	}
	if got := h.MACs["B"]; len(got) != 1 || got[0].Rx != 10 {
		t.Fatalf("B %+v", got)
	}
	v := h.view(chT0.Add(3*time.Hour), "A")
	// 2000 B in 10 s = 1600 bps; 1000 B -> 800 bps; 12:00 bucket polled, no traffic -> 0
	want := []ClientPointView{{T: chT0.Unix(), Rx: 1600, Tx: 800}, {T: chT0.Unix() + 7200, Rx: 0, Tx: 0}}
	if !equalViews(v, want) {
		t.Fatalf("view %+v want %+v", v, want)
	}
	if v := h.view(chT0.Add(3*time.Hour), "NONE"); v == nil || len(v) != 0 {
		t.Fatalf("unknown MAC view %v, want empty non-nil", v)
	}
}

// buckets before the client's first traffic are not drawn
func TestClientHistoryViewStartsAtFirstTraffic(t *testing.T) {
	h := NewClientHistory()
	h.Add(chT0.Add(5*time.Second), map[string]Bytes{}, 5)
	h.Add(chT0.Add(2*time.Hour+5*time.Second), map[string]Bytes{"A": {Rx: 1}}, 5)
	if v := h.view(chT0.Add(3*time.Hour), "A"); len(v) != 1 || v[0].T != chT0.Unix()+7200 {
		t.Fatalf("view %+v", v)
	}
}

func TestClientHistoryAddSkipsGaps(t *testing.T) {
	h := NewClientHistory()
	h.Add(chT0, map[string]Bytes{"A": {Rx: 1}}, 0)
	h.Add(chT0, map[string]Bytes{"A": {Rx: 1}}, trafficMaxGap+1)
	if len(h.Polled) != 0 || len(h.MACs) != 0 {
		t.Fatalf("recorded %+v", h)
	}
}

func TestClientHistoryWindow(t *testing.T) {
	h := NewClientHistory()
	h.Add(chT0, map[string]Bytes{"A": {Rx: 1}}, 5)
	later := chT0.Add(31 * 24 * time.Hour)
	h.Add(later, map[string]Bytes{"B": {Rx: 1}}, 5)
	if len(h.Polled) != 1 || h.Polled[0].T != later.Unix()-later.Unix()%monthlyStep {
		t.Fatalf("old polled bucket kept %+v", h.Polled)
	}
	if _, ok := h.MACs["A"]; ok { // A idle: pruned when the new bucket opened
		t.Fatalf("idle MAC with only old buckets kept: %v", h.MACs)
	}
	if len(h.MACs["B"]) != 1 {
		t.Fatalf("B %v", h.MACs["B"])
	}
}

func equalViews(a, b []ClientPointView) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestClientHistoryClone(t *testing.T) {
	if (*ClientHistory)(nil).clone() != nil {
		t.Fatal("nil clone not nil")
	}
	h := NewClientHistory()
	h.Add(chT0.Add(5*time.Second), map[string]Bytes{"A": {Rx: 1, Tx: 2}}, 5)
	c := h.clone()
	c.Polled[0].Ms = 99
	c.MACs["A"][0].Rx = 99
	c.MACs["B"] = nil
	if h.Polled[0].Ms != 5000 || h.MACs["A"][0].Rx != 1 || len(h.MACs) != 1 {
		t.Fatalf("original changed %+v", h)
	}
}

func TestClientHistorySanitize(t *testing.T) {
	b := chT0.Unix()
	h := &ClientHistory{
		Polled: []PolledPoint{
			{T: b - 31*86400, Ms: 1000},            // older than newest-30 d
			{T: b - 7200, Ms: 0},                   // empty
			{T: b + 1, Ms: 1000},                   // misaligned
			{T: b, Ms: 1000},                       // ok
			{T: b - 7200, Ms: 1000},                // out of order
			{T: b + 7200, Ms: (7200 + 601) * 1000}, // impossible polling time
			{T: b + 14400, Ms: 2000},               // ok
		},
	}
	h.sanitize()
	if h.MACs == nil {
		t.Fatal("nil MACs")
	}
	if len(h.Polled) != 2 || h.Polled[0].T != b || h.Polled[1].T != b+14400 {
		t.Fatalf("polled %+v", h.Polled)
	}
	h.MACs = map[string][]ClientPoint{
		"EMPTY": {},
		"ZERO":  {{T: b}},
		"A": {
			{T: b - 31*86400, Rx: 1},
			{T: b + 1, Rx: 1},
			{T: b, Rx: 1},
			{T: b - 7200, Tx: 1},
			{T: b + 7200, Tx: 2},
		},
	}
	h.sanitize()
	if _, ok := h.MACs["EMPTY"]; ok {
		t.Fatal("empty MAC kept")
	}
	if _, ok := h.MACs["ZERO"]; ok {
		t.Fatal("MAC with only zero buckets kept")
	}
	if a := h.MACs["A"]; len(a) != 2 || a[0].T != b || a[1].T != b+7200 {
		t.Fatalf("A %+v", a)
	}
}

func TestCapClientHistory(t *testing.T) {
	lowerCap(t, &maxClientHistMACs, 2)
	b := chT0.Unix()
	h := &ClientHistory{MACs: map[string][]ClientPoint{
		"A": {{T: b, Rx: 1}},
		"B": {{T: b + 7200, Rx: 1}},
		"C": {{T: b + 14400, Rx: 1}},
	}}
	n := capClientHist(h, maxClientHistMACs, func(mac string) bool { return mac == "A" })
	if n != 1 || len(h.MACs) != 2 || h.MACs["A"] == nil || h.MACs["C"] == nil {
		t.Fatalf("evicted %d, left %v", n, h.MACs)
	}
}

// A clock set back by more than 2 buckets drops the "future" polled buckets
// and the MACs' buckets from then on, idle MACs included.
func TestClientHistoryClockBack(t *testing.T) {
	h := NewClientHistory()
	h.Add(chT0.Add(5*time.Second), map[string]Bytes{"A": {Rx: 1}, "B": {Rx: 1}}, 5)
	h.Add(chT0.Add(2*time.Hour+5*time.Second), map[string]Bytes{"A": {Rx: 1}}, 5)
	back := chT0.Add(-10 * time.Hour)
	h.Add(back, map[string]Bytes{"C": {Rx: 1}}, 5)
	if len(h.Polled) != 1 || h.Polled[0].T != back.Unix() {
		t.Fatalf("polled %+v", h.Polled)
	}
	if len(h.MACs) != 1 || len(h.MACs["C"]) != 1 {
		t.Fatalf("MACs %+v", h.MACs)
	}
}

// the graph starts at the first traffic inside the window, not at an older
// bucket still stored
func TestClientHistoryViewIgnoresBucketsOutsideWindow(t *testing.T) {
	b := chT0.Unix()
	h := &ClientHistory{
		Polled: []PolledPoint{{T: b, Ms: 5000}, {T: b + 7200, Ms: 5000}, {T: b + 14400, Ms: 5000}},
		MACs:   map[string][]ClientPoint{"A": {{T: b, Rx: 1}, {T: b + 14400, Rx: 1}}, "B": {{T: b, Rx: 1}}},
	}
	now := chT0.Add(30*24*time.Hour + time.Hour) // window starts after b
	if v := h.view(now, "A"); len(v) != 1 || v[0].T != b+14400 {
		t.Fatalf("A view %+v", v)
	}
	if v := h.view(now, "B"); v == nil || len(v) != 0 {
		t.Fatalf("B view %+v", v)
	}
}
