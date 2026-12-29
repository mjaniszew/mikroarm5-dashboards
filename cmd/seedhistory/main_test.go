package main

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/stats"
)

func near(n, want int) bool { return n >= want-2 && n <= want+2 }

func TestSeedFillsAllSeries(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	h := seed(now, 30, 5*time.Second)
	if h.MemTotal != 536870912 || h.DiskTotal != 134217728 {
		t.Errorf("totals = %d / %d", h.MemTotal, h.DiskTotal)
	}
	for _, c := range []struct {
		name string
		s    stats.Series
		want int
	}{{"daily", h.Daily, 288}, {"weekly", h.Weekly, 336 - 6}, {"monthly", h.Monthly, 360 - 1}} {
		if !near(len(c.s.Points), c.want) {
			t.Errorf("%s: %d points; want ~%d", c.name, len(c.s.Points), c.want)
		}
	}
	last := h.Daily.Points[len(h.Daily.Points)-1].T
	if d := now.Unix() - last; d < 0 || d >= 300 {
		t.Errorf("last daily bucket %d s before now", d)
	}
}

func TestSeedHasGapFourDaysAgo(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	h := seed(now, 30, 5*time.Second)
	at := now.Add(-4 * 24 * time.Hour).Unix()
	found := false
	pts := h.Weekly.Points
	for i := 1; i < len(pts); i++ {
		if gap := pts[i].T - pts[i-1].T; gap >= 3*3600 && pts[i-1].T <= at && pts[i].T >= at-3*3600 {
			found = true
		} else if gap > h.Weekly.Step && !(pts[i-1].T <= at && pts[i].T >= at-3*3600) {
			t.Errorf("unexpected gap of %d s at %d", gap, pts[i-1].T)
		}
	}
	if !found {
		t.Error("no 3 h gap about 4 days ago in weekly series")
	}
}

func TestSeedValuesInRange(t *testing.T) {
	h := seed(time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC), 2, time.Minute)
	cmin, cmax := uint64(1<<62), uint64(0)
	for _, p := range h.Daily.Points {
		c := p.CPU / uint64(p.N)
		cmin, cmax = min(cmin, c), max(cmax, c)
		if c > 100 || p.Mem/uint64(p.N) > h.MemTotal || p.Disk/uint64(p.N) > h.DiskTotal {
			t.Fatalf("out of range: %+v", p)
		}
	}
	if cmax-cmin < 10 {
		t.Errorf("cpu barely varies: %d..%d; want a daily cycle", cmin, cmax)
	}
}

func TestSeedTraffic(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	h := seedTraffic(now, 30, 5*time.Second)
	want := []string{"lan_bridge", "lte1", "vlan10", "vlan20", "wan_eth1"}
	if !reflect.DeepEqual(h.Graphed, want) || len(h.Ifaces) != 5 {
		t.Fatalf("%v %d", h.Graphed, len(h.Ifaces))
	}
	for _, f := range seedIfaces {
		it := h.Ifaces[f.name]
		if !near(len(it.Daily.Points), 288) || len(it.Monthly.Points) < 356 || len(it.Monthly.Points) > 361 {
			t.Errorf("%s: %d/%d points", f.name, len(it.Daily.Points), len(it.Monthly.Points))
		}
		for _, p := range it.Daily.Points {
			if in := float64(p.Rx) * 8000 / float64(p.Ms); in > f.in*1.01 || in <= 0 {
				t.Fatalf("%s: rate %v outside (0, %v]", f.name, in, f.in)
			}
		}
	}
}

func TestSeedTrafficPeaks(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	h := seedTraffic(now, 30, 5*time.Second)
	for _, f := range seedIfaces {
		it := h.Ifaces[f.name]
		if len(it.DailyPeak.Points) != len(it.Daily.Points) || len(it.MonthlyPeak.Points) != len(it.Monthly.Points) {
			t.Fatalf("%s: peak %d/%d, average %d/%d points", f.name, len(it.DailyPeak.Points), len(it.MonthlyPeak.Points), len(it.Daily.Points), len(it.Monthly.Points))
		}
		above := 0 // 5 min peaks well above the average: the seeded bursts
		for i, p := range it.DailyPeak.Points {
			a := it.Daily.Points[i]
			avg := float64(a.Rx) * 8000 / float64(a.Ms)
			if p.T != a.T || p.In == 0 || float64(p.In) > f.in*1.01 || float64(p.Out) > f.out*1.01 {
				t.Fatalf("%s: peak %+v (max %v/%v)", f.name, p, f.in, f.out)
			}
			if float64(p.In) > 1.5*avg {
				above++
			}
		}
		if above == 0 {
			t.Errorf("%s: no burst visible in the 24 h peak graph", f.name)
		}
		// a 2 h peak fully inside the 24 h window is the max of its 5 min peaks
		checked := 0
		for i, m := range it.MonthlyPeak.Points {
			if m.T != it.Monthly.Points[i].T {
				t.Fatalf("%s: monthly peak %+v vs average %+v", f.name, m, it.Monthly.Points[i])
			}
			if m.T <= it.DailyPeak.Points[0].T || m.T+7200 > now.Unix() {
				continue
			}
			var in, out uint64
			for _, p := range it.DailyPeak.Points {
				if p.T >= m.T && p.T < m.T+7200 {
					in, out = max(in, p.In), max(out, p.Out)
				}
			}
			if m.In != in || m.Out != out {
				t.Fatalf("%s: monthly peak %+v, want max %d/%d", f.name, m, in, out)
			}
			checked++
		}
		if checked < 10 {
			t.Errorf("%s: only %d monthly peaks checked", f.name, checked)
		}
	}
}

func TestSeedClients(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	h := seedClients(now, 30, 5*time.Second)
	if n := len(h.Polled); n > 360 || n < 350 {
		t.Errorf("%d polled buckets; want 350..360", n)
	}
	// the same 3 h gap 4 days ago as the other seeds: one missing 2 h bucket
	at := now.Add(-4 * 24 * time.Hour).Unix()
	gaps := 0
	for i := 1; i < len(h.Polled); i++ {
		if d := h.Polled[i].T - h.Polled[i-1].T; d != 7200 {
			gaps++
			if d < 3*3600 || h.Polled[i-1].T > at || h.Polled[i].T < at-3*3600 {
				t.Errorf("unexpected gap of %d s at %d", d, h.Polled[i-1].T)
			}
		}
	}
	if gaps != 1 {
		t.Errorf("%d gaps; want 1", gaps)
	}
	if len(h.MACs) != len(seedClientsTbl) {
		t.Errorf("%d MACs; want %d", len(h.MACs), len(seedClientsTbl))
	}
	for i := 1; i <= 8; i++ {
		mac := fmt.Sprintf("02:00:00:00:00:%02X", i)
		if len(h.MACs[mac]) == 0 {
			t.Errorf("%s: no buckets", mac)
		}
	}
	s := stats.NewState()
	s.Import(stats.Persisted{Version: 1, ClientHistory: h})
	for _, c := range seedClientsTbl {
		v := s.ClientHistory(now, c.mac)
		if len(v.Points) < 300 {
			t.Fatalf("%s: %d view points", c.mac, len(v.Points))
		}
		peak := 0.0
		for _, p := range v.Points {
			if p.Rx > c.in*1.01 || p.Tx > c.out*1.01 {
				t.Fatalf("%s: %+v above max %v/%v", c.mac, p, c.in, c.out)
			}
			peak = max(peak, p.Rx)
		}
		if peak <= 0 {
			t.Errorf("%s: no download", c.mac)
		}
	}
}
