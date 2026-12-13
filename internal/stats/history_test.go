package stats

import (
	"reflect"
	"testing"
	"time"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros"
)

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestSeriesAddAveragesWithinBucket(t *testing.T) {
	s := newSeries(300, 86400)
	s.add(at("2026-12-13T10:00:05Z"), 10, 100, 1000)
	s.add(at("2026-12-13T10:04:55Z"), 30, 300, 3000)
	if len(s.Points) != 1 {
		t.Fatalf("points=%d", len(s.Points))
	}
	p := s.Points[0]
	if p.T != at("2026-12-13T10:00:00Z").Unix() || p.N != 2 {
		t.Fatalf("%+v", p)
	}
	v := s.view(at("2026-12-13T10:05:00Z"))
	if v[0].CPU != 20 || v[0].Mem != 200 || v[0].Disk != 2000 {
		t.Fatalf("%+v", v[0])
	}
}

func TestSeriesNewBucketAtBoundary(t *testing.T) {
	s := newSeries(300, 86400)
	s.add(at("2026-12-13T10:04:59Z"), 1, 1, 1)
	s.add(at("2026-12-13T10:05:00Z"), 1, 1, 1)
	if len(s.Points) != 2 {
		t.Fatalf("points=%d", len(s.Points))
	}
	if s.Points[0].T != at("2026-12-13T10:00:00Z").Unix() || s.Points[1].T != at("2026-12-13T10:05:00Z").Unix() {
		t.Fatalf("%+v", s.Points)
	}
}

func TestSeriesPrunesOutsideWindow(t *testing.T) {
	s := newSeries(300, 86400)
	s.add(at("2026-12-13T10:00:00Z"), 1, 1, 1)
	s.add(at("2026-12-14T10:05:00Z"), 2, 2, 2)
	if len(s.Points) != 1 || s.Points[0].T != at("2026-12-14T10:05:00Z").Unix() {
		t.Fatalf("%+v", s.Points)
	}
}

func TestSeriesIgnoresSampleBeforeLastBucket(t *testing.T) {
	s := newSeries(300, 86400)
	s.add(at("2026-12-13T10:10:00Z"), 1, 1, 1)
	s.add(at("2026-12-13T10:02:00Z"), 2, 2, 2)
	if len(s.Points) != 1 || s.Points[0].N != 1 {
		t.Fatalf("%+v", s.Points)
	}
}

func TestSeriesCPURoundsAverage(t *testing.T) {
	now := at("2026-12-13T10:01:00Z")
	s := newSeries(300, 86400)
	s.add(now, 1, 0, 0)
	s.add(now, 2, 0, 0)
	if v := s.view(now); v[0].CPU != 1.5 {
		t.Fatalf("cpu=%v", v[0].CPU)
	}
	s = newSeries(300, 86400)
	s.add(now, 1, 0, 0)
	s.add(now, 1, 0, 0)
	s.add(now, 2, 0, 0)
	if v := s.view(now); v[0].CPU != 1.3 {
		t.Fatalf("cpu=%v", v[0].CPU)
	}
}

func TestSeriesClockCorrectionDropsFuturePointsKeepsOlder(t *testing.T) {
	s := newSeries(300, 86400)
	for _, ts := range []string{"10:00", "10:05", "10:10", "10:15", "10:20"} {
		s.add(at("2026-12-13T"+ts+":00Z"), 1, 1, 1)
	}
	s.add(at("2026-12-13T10:05:30Z"), 9, 9, 9) // clock corrected back 15 min
	want := []Point{
		{T: at("2026-12-13T10:00:00Z").Unix(), N: 1, CPU: 1, Mem: 1, Disk: 1},
		{T: at("2026-12-13T10:05:00Z").Unix(), N: 1, CPU: 9, Mem: 9, Disk: 9},
	}
	if !reflect.DeepEqual(s.Points, want) {
		t.Fatalf("%+v", s.Points)
	}
	s.add(at("2026-12-13T10:10:00Z"), 2, 2, 2) // continues normally afterwards
	if len(s.Points) != 3 || s.Points[2].T != at("2026-12-13T10:10:00Z").Unix() {
		t.Fatalf("%+v", s.Points)
	}
}

func TestSeriesClockCorrectionLongJumpDoesNotStall(t *testing.T) {
	s := newSeries(7200, 30*86400)
	s.add(at("2026-12-10T00:00:00Z"), 1, 1, 1)
	s.add(at("2026-12-15T00:00:00Z"), 1, 1, 1) // clock jumped 2 days forward
	s.add(at("2026-12-13T10:00:00Z"), 5, 5, 5) // corrected: must be recorded
	want := []Point{
		{T: at("2026-12-10T00:00:00Z").Unix(), N: 1, CPU: 1, Mem: 1, Disk: 1},
		{T: at("2026-12-13T10:00:00Z").Unix(), N: 1, CPU: 5, Mem: 5, Disk: 5},
	}
	if !reflect.DeepEqual(s.Points, want) {
		t.Fatalf("%+v", s.Points)
	}
}

func TestSeriesClockCorrectionFarBeyondWindowDropsAllAhead(t *testing.T) {
	s := newSeries(300, 86400)
	s.add(at("2027-06-01T00:00:00Z"), 1, 1, 1)
	s.add(at("2027-06-01T00:05:00Z"), 1, 1, 1)
	s.add(at("2026-12-13T10:00:00Z"), 2, 2, 2)
	if len(s.Points) != 1 || s.Points[0].T != at("2026-12-13T10:00:00Z").Unix() || s.Points[0].CPU != 2 {
		t.Fatalf("%+v", s.Points)
	}
}

func TestSeriesSmallBackwardJitterIgnored(t *testing.T) {
	s := newSeries(300, 86400)
	for _, ts := range []string{"10:00", "10:05", "10:10"} {
		s.add(at("2026-12-13T"+ts+":00Z"), 1, 1, 1)
	}
	before := append([]Point{}, s.Points...)
	s.add(at("2026-12-13T10:09:59Z"), 9, 9, 9) // 1 step back
	s.add(at("2026-12-13T10:00:01Z"), 9, 9, 9) // 2 steps back
	if !reflect.DeepEqual(s.Points, before) {
		t.Fatalf("%+v", s.Points)
	}
}

func TestSeriesZeroStepIsNoop(t *testing.T) {
	var s Series
	s.add(at("2026-12-13T10:00:00Z"), 1, 1, 1)
	if len(s.Points) != 0 {
		t.Fatalf("%+v", s.Points)
	}
}

func TestSeriesViewFiltersOutsideWindow(t *testing.T) {
	s := newSeries(300, 86400)
	s.add(at("2026-12-13T10:00:00Z"), 1, 1, 1)
	v := s.view(at("2026-12-13T10:00:00Z").Add(25 * time.Hour))
	if v == nil || len(v) != 0 {
		t.Fatalf("%#v", v)
	}
}

func TestSeriesViewSkipsZeroCount(t *testing.T) {
	s := newSeries(300, 86400)
	s.Points = []Point{{T: at("2026-12-13T10:00:00Z").Unix(), N: 0}}
	if v := s.view(at("2026-12-13T10:01:00Z")); v == nil || len(v) != 0 {
		t.Fatalf("%#v", v)
	}
}

func TestHistoryAddFeedsAllSeries(t *testing.T) {
	h := NewHistory()
	h.Add(at("2026-12-13T10:00:00Z"), routeros.Resource{CPULoad: 5, FreeMem: 40, TotalMem: 100, FreeHDD: 10, TotalHDD: 50})
	for _, s := range []Series{h.Daily, h.Weekly, h.Monthly} {
		if len(s.Points) != 1 {
			t.Fatalf("step %d: %+v", s.Step, s.Points)
		}
		if p := s.Points[0]; p.N != 1 || p.CPU != 5 || p.Mem != 60 || p.Disk != 40 {
			t.Fatalf("step %d: %+v", s.Step, p)
		}
	}
	if h.MemTotal != 100 || h.DiskTotal != 50 {
		t.Fatalf("totals %d %d", h.MemTotal, h.DiskTotal)
	}
}

func TestHistoryAddFreeAboveTotalIsZeroUsed(t *testing.T) {
	h := NewHistory()
	h.Add(at("2026-12-13T10:00:00Z"), routeros.Resource{CPULoad: -1, FreeMem: 200, TotalMem: 100, FreeHDD: 60, TotalHDD: 50})
	if p := h.Daily.Points[0]; p.Mem != 0 || p.Disk != 0 || p.CPU != 0 {
		t.Fatalf("%+v", p)
	}
}

func TestHistoryRangesMatchRouterOS(t *testing.T) {
	h := NewHistory()
	got := [][2]int64{{h.Daily.Step, h.Daily.Window}, {h.Weekly.Step, h.Weekly.Window}, {h.Monthly.Step, h.Monthly.Window}}
	want := [][2]int64{{300, 86400}, {1800, 604800}, {7200, 2592000}}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("series %d: got %v want %v", i, got[i], want[i])
		}
	}
}

func TestHistoryLongRunBounded(t *testing.T) {
	h := NewHistory()
	start := at("2026-11-01T00:00:00Z")
	for d := time.Duration(0); d < 31*24*time.Hour; d += 5 * time.Minute {
		h.Add(start.Add(d), routeros.Resource{CPULoad: 1, TotalMem: 1, TotalHDD: 1})
	}
	if len(h.Daily.Points) > 288 || len(h.Weekly.Points) > 336 || len(h.Monthly.Points) > 360 {
		t.Fatalf("lens %d %d %d", len(h.Daily.Points), len(h.Weekly.Points), len(h.Monthly.Points))
	}
	if len(h.Daily.Points) < 287 || len(h.Monthly.Points) < 359 {
		t.Fatalf("too few: %d %d", len(h.Daily.Points), len(h.Monthly.Points))
	}
}

func TestHistoryAddClampsCPU(t *testing.T) {
	h := NewHistory()
	h.Add(at("2026-12-13T10:00:00Z"), routeros.Resource{CPULoad: 250, TotalMem: 1, TotalHDD: 1})
	for _, s := range []Series{h.Daily, h.Weekly, h.Monthly} {
		if s.Points[0].CPU != 100 {
			t.Fatalf("step %d: %+v", s.Step, s.Points[0])
		}
	}
}

func TestSeriesViewSkipsFuturePoints(t *testing.T) {
	s := newSeries(300, 86400)
	now := at("2026-12-13T10:01:00Z")
	s.Points = []Point{
		{T: at("2026-12-13T10:00:00Z").Unix(), N: 1, CPU: 1},
		{T: at("2026-12-13T10:05:00Z").Unix(), N: 1, CPU: 2}, // after now: skipped
	}
	v := s.view(now)
	if len(v) != 1 || v[0].T != at("2026-12-13T10:00:00Z").Unix() {
		t.Fatalf("%#v", v)
	}
}
