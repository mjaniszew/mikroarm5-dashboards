package stats

import (
	"fmt"
	"reflect"
	"sort"
	"testing"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros"
)

func names(v TrafficSeriesView) []string {
	out := []string{}
	for _, s := range v.Series {
		out = append(out, s.Name)
	}
	return out
}

func TestTrafficAddRate(t *testing.T) {
	h := NewTrafficHistory()
	h.SetGraphed([]string{"eth"})
	h.Add(at("2026-12-13T10:00:05Z"), "eth", 1000, 500, 5)
	h.Add(at("2026-12-13T10:00:10Z"), "eth", 3000, 1500, 5)
	d := h.Ifaces["eth"].Daily
	if len(d.Points) != 1 || d.Points[0] != (TrafficPoint{T: at("2026-12-13T10:00:00Z").Unix(), Ms: 10000, Rx: 4000, Tx: 2000}) {
		t.Fatalf("%+v", d.Points)
	}
	v := h.view(at("2026-12-13T10:05:00Z"), nil)
	p := v.Daily.Series[0].Points[0]
	if p.In != 3200 || p.Out != 1600 { // 4000 B * 8 / 10 s
		t.Fatalf("%+v", p)
	}
	if m := h.Ifaces["eth"].Monthly; m.Step != 7200 || len(m.Points) != 1 || m.Points[0].T != at("2026-12-13T10:00:00Z").Unix() {
		t.Fatalf("monthly %+v", m)
	}
}

func TestTrafficAddKeepsMilliseconds(t *testing.T) {
	h := NewTrafficHistory()
	h.SetGraphed([]string{"eth"})
	h.Add(at("2026-12-13T10:00:05Z"), "eth", 1000, 0, 4.9)
	if ms := h.Ifaces["eth"].Daily.Points[0].Ms; ms != 4900 {
		t.Fatalf("ms=%d", ms)
	}
	if in := h.view(at("2026-12-13T10:01:00Z"), nil).Daily.Series[0].Points[0].In; in != 1632.7 {
		t.Fatalf("in=%v", in) // 8000 bits / 4.9 s, 1 decimal
	}
}

func TestTrafficAddSkipsBadElapsed(t *testing.T) {
	h := NewTrafficHistory()
	h.SetGraphed([]string{"eth"})
	for _, s := range []float64{0, -1, 600.5} {
		h.Add(at("2026-12-13T10:00:05Z"), "eth", 1, 1, s)
	}
	if len(h.Ifaces) != 0 {
		t.Fatalf("%+v", h.Ifaces)
	}
	h.Add(at("2026-12-13T10:00:05Z"), "eth", 1, 1, 600)
	if len(h.Ifaces) != 1 {
		t.Fatal("600 s gap must be recorded")
	}
}

func TestTrafficClockRewind(t *testing.T) {
	h := NewTrafficHistory()
	h.SetGraphed([]string{"eth"})
	h.Add(at("2026-12-13T12:00:00Z"), "eth", 1, 1, 5)
	h.Add(at("2026-12-13T10:00:00Z"), "eth", 2, 2, 5)
	if p := h.Ifaces["eth"].Daily.Points; len(p) != 1 || p[0].T != at("2026-12-13T10:00:00Z").Unix() {
		t.Fatalf("%+v", p)
	}
}

func TestSetGraphedSortsCapsAndDrops(t *testing.T) {
	h := NewTrafficHistory()
	var many []string
	for i := 0; i < 20; i++ {
		many = append(many, fmt.Sprintf("if%02d", 19-i))
	}
	h.SetGraphed(append(many, "if00"))
	if len(h.Graphed) != 16 || h.Graphed[0] != "if00" || h.Graphed[15] != "if15" {
		t.Fatalf("%v", h.Graphed)
	}
	h.SetGraphed([]string{"a", "b"})
	h.Add(at("2026-12-13T10:00:05Z"), "a", 1, 1, 5)
	h.Add(at("2026-12-13T10:00:05Z"), "b", 1, 1, 5)
	h.SetGraphed([]string{"b"})
	if _, ok := h.Ifaces["a"]; ok || h.Ifaces["b"] == nil {
		t.Fatalf("%v", h.Ifaces)
	}
}

func TestTrafficAddCapsEntries(t *testing.T) {
	h := NewTrafficHistory()
	for i := 0; i < 20; i++ {
		h.Add(at("2026-12-13T10:00:05Z"), fmt.Sprintf("if%02d", i), 1, 1, 5)
	}
	if len(h.Ifaces) != trafficMaxIfaces {
		t.Fatalf("%d", len(h.Ifaces))
	}
}

func TestTrafficExpire(t *testing.T) {
	h := NewTrafficHistory()
	h.SetGraphed([]string{"old", "new"})
	h.Add(at("2026-11-01T10:00:00Z"), "old", 1, 1, 5)
	h.Add(at("2026-12-13T10:00:00Z"), "new", 1, 1, 5)
	h.expire(at("2026-12-13T10:00:00Z"))
	if _, ok := h.Ifaces["old"]; ok || h.Ifaces["new"] == nil {
		t.Fatalf("%v", h.Ifaces)
	}
}

func TestTrafficViewOrderAndPresence(t *testing.T) {
	h := NewTrafficHistory()
	h.SetGraphed([]string{"c", "a", "b"})
	h.Add(at("2026-12-13T10:00:05Z"), "a", 1, 1, 5)
	v := h.view(at("2026-12-13T10:01:00Z"), map[string]bool{"b": true})
	if !reflect.DeepEqual(names(v.Daily), []string{"a", "b"}) || !reflect.DeepEqual(names(v.Monthly), []string{"a", "b"}) {
		t.Fatalf("%v %v", names(v.Daily), names(v.Monthly))
	}
	if v.Daily.Step != 300 || v.Daily.Window != 86400 || v.Monthly.Step != 7200 || v.Monthly.Window != 30*86400 {
		t.Fatalf("%+v", v)
	}
	if v.Daily.Series[1].Points == nil || len(v.Daily.Series[1].Points) != 0 {
		t.Fatal("present iface without data must have empty, non-nil points")
	}
	if e := NewTrafficHistory().view(at("2026-12-13T10:01:00Z"), nil); e.Daily.Series == nil || e.Monthly.Series == nil {
		t.Fatal("series must be non-nil")
	}
}

func TestGraphedNames(t *testing.T) {
	ifs := []routeros.Interface{{Name: "wan", Type: "ether"}, {Name: "lo", Type: "loopback"},
		{Name: "br", Type: "bridge"}, {Name: "v10", Type: "vlan"}}
	r := func(name string, off bool) routeros.GraphingRule {
		return routeros.GraphingRule{Interface: name, Disabled: off}
	}
	cases := []struct {
		name     string
		rules    []routeros.GraphingRule
		want     []string
		fallback bool
	}{
		{"explicit", []routeros.GraphingRule{r("all", true), r("wan", false), r("v10", false), r("gone", false), r("br", true)},
			[]string{"gone", "v10", "wan"}, false},
		{"all enabled", []routeros.GraphingRule{r("wan", false), r("all", false)}, []string{"br", "v10", "wan"}, true},
		{"no rules", nil, []string{"br", "v10", "wan"}, true},
		{"only disabled", []routeros.GraphingRule{r("wan", true)}, []string{"br", "v10", "wan"}, true},
	}
	for _, c := range cases {
		got, fb := graphedNames(c.rules, ifs)
		sort.Strings(got)
		if !reflect.DeepEqual(got, c.want) || fb != c.fallback {
			t.Errorf("%s: %v %v", c.name, got, fb)
		}
	}
}
