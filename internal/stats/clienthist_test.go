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
