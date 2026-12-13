package main

import (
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
