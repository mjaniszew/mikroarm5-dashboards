package stats

import (
	"reflect"
	"slices"
	"testing"
	"time"
)

// p95Ref is the nearest-rank 95th percentile over all values (reference).
func p95Ref(vals []uint64) uint64 {
	s := slices.Sorted(slices.Values(vals))
	r := (95*len(s) + 99) / 100 // ceil(0.95 n), 1-based
	return s[r-1]
}

func TestPeakP95NearestRank(t *testing.T) {
	for _, n := range []int{1, 2, 19, 20, 21, 60, 300, 319} {
		var o PeakOpen
		vals := make([]uint64, n)
		for i := range vals {
			vals[i] = uint64((i*7919)%1000 + 1) // shuffled, with repeats for large n
			o.add(vals[i], vals[i]*2)
		}
		if got, want := o.in(), p95Ref(vals); got != want {
			t.Errorf("n=%d in=%d want %d", n, got, want)
		}
		if got, want := o.out(), 2*p95Ref(vals); got != want {
			t.Errorf("n=%d out=%d want %d", n, got, want)
		}
		if len(o.In) > peakTopK || len(o.Out) > peakTopK || o.N != uint32(n) {
			t.Fatalf("n=%d open %+v", n, o)
		}
	}
}

func TestPeakP95Excludes(t *testing.T) {
	var o PeakOpen
	for i := 0; i < 57; i++ {
		o.add(10, 0)
	}
	o.add(1000, 0)
	o.add(2000, 0)
	o.add(3000, 0) // 60 samples: top 3 are excluded
	if o.in() != 10 {
		t.Fatalf("in=%d", o.in())
	}
	o.add(4000, 0) // 61 samples: ceil(57.95)=58 -> 4th largest
	if o.in() != 1000 {
		t.Fatalf("in=%d", o.in())
	}
}

func TestPeakTopKCap(t *testing.T) {
	var o PeakOpen
	for i := 1; i <= 1000; i++ {
		o.add(uint64(i), 0)
	}
	if len(o.In) != peakTopK || o.N != 1000 {
		t.Fatalf("%d %d", len(o.In), o.N)
	}
	if o.in() != 1000-peakTopK+1 { // beyond exact range: K-th largest
		t.Fatalf("in=%d", o.in())
	}
}

func TestPeakDailyBucket(t *testing.T) {
	h := NewTrafficHistory()
	h.SetGraphed([]string{"eth"})
	h.Add(at("2026-12-13T10:00:05Z"), "eth", 1000, 500, 5) // 1600 / 800 bit/s
	h.Add(at("2026-12-13T10:00:10Z"), "eth", 3000, 100, 5) // 4800 / 160 bit/s
	it := h.Ifaces["eth"]
	t0 := at("2026-12-13T10:00:00Z").Unix()
	if !reflect.DeepEqual(it.DailyPeak.Points, []PeakPoint{{T: t0, In: 4800, Out: 800}}) {
		t.Fatalf("%+v", it.DailyPeak.Points)
	}
	if it.Open == nil || it.Open.T != t0 || it.Open.N != 2 {
		t.Fatalf("open %+v", it.Open)
	}
	// next 5 min bucket starts a new accumulator; the old point stays
	h.Add(at("2026-12-13T10:05:05Z"), "eth", 10, 10, 5)
	if p := it.DailyPeak.Points; len(p) != 2 || p[0] != (PeakPoint{T: t0, In: 4800, Out: 800}) || p[1] != (PeakPoint{T: t0 + 300, In: 16, Out: 16}) {
		t.Fatalf("%+v", p)
	}
	if it.Open.T != t0+300 || it.Open.N != 1 {
		t.Fatalf("open %+v", it.Open)
	}
	if it.DailyPeak.Step != 300 || it.DailyPeak.Window != 86400 || it.MonthlyPeak.Step != 7200 || it.MonthlyPeak.Window != 30*86400 {
		t.Fatalf("%+v %+v", it.DailyPeak, it.MonthlyPeak)
	}
}

func TestPeakRateRounding(t *testing.T) {
	h := NewTrafficHistory()
	h.SetGraphed([]string{"eth"})
	h.Add(at("2026-12-13T10:00:05Z"), "eth", 1000, 1, 4.9) // 1632.65 / 1.63 bit/s
	if p := h.Ifaces["eth"].DailyPeak.Points[0]; p.In != 1633 || p.Out != 2 {
		t.Fatalf("%+v", p)
	}
}

func TestPeakMonthlyMaxOfFiveMinutes(t *testing.T) {
	h := NewTrafficHistory()
	h.SetGraphed([]string{"eth"})
	add := func(ts string, rx, tx uint64) { h.Add(at(ts), "eth", rx, tx, 1) } // bytes/s -> 8x bit/s
	add("2026-12-13T10:00:01Z", 100, 900)                                     // IN low, OUT high in the first 5 min
	add("2026-12-13T10:05:01Z", 700, 50)                                      // IN high, OUT low in the second
	add("2026-12-13T11:55:01Z", 300, 300)
	m := h.Ifaces["eth"].MonthlyPeak.Points
	t0 := at("2026-12-13T10:00:00Z").Unix()
	if !reflect.DeepEqual(m, []PeakPoint{{T: t0, In: 5600, Out: 7200}}) {
		t.Fatalf("%+v", m)
	}
	add("2026-12-13T12:00:01Z", 1, 1) // next 2 h bucket
	m = h.Ifaces["eth"].MonthlyPeak.Points
	if len(m) != 2 || m[0] != (PeakPoint{T: t0, In: 5600, Out: 7200}) || m[1] != (PeakPoint{T: t0 + 7200, In: 8, Out: 8}) {
		t.Fatalf("%+v", m)
	}
}

func TestPeakMonthlyFollowsOpenP95Down(t *testing.T) {
	h := NewTrafficHistory()
	h.SetGraphed([]string{"eth"})
	h.Add(at("2026-12-13T10:00:01Z"), "eth", 1000, 0, 1) // single sample: p95 = 8000
	if m := h.Ifaces["eth"].MonthlyPeak.Points[0]; m.In != 8000 {
		t.Fatalf("%+v", m)
	}
	for i := 2; i <= 40; i++ { // many low samples: the single burst is excluded
		h.Add(at("2026-12-13T10:00:00Z").Add(time.Duration(i)*time.Second), "eth", 10, 0, 1)
	}
	if d := h.Ifaces["eth"].DailyPeak.Points[0]; d.In != 80 {
		t.Fatalf("daily %+v", d)
	}
	if m := h.Ifaces["eth"].MonthlyPeak.Points[0]; m.In != 80 {
		t.Fatalf("monthly must follow the open bucket down: %+v", m)
	}
}

func TestPeakSkipsBadElapsed(t *testing.T) {
	h := NewTrafficHistory()
	h.SetGraphed([]string{"eth"})
	h.Add(at("2026-12-13T10:00:05Z"), "eth", 1, 1, 5)
	for _, s := range []float64{0, -1, 600.5} {
		h.Add(at("2026-12-13T10:00:10Z"), "eth", 1e9, 1e9, s)
	}
	if it := h.Ifaces["eth"]; it.Open.N != 1 || it.DailyPeak.Points[0].In != 2 {
		t.Fatalf("%+v %+v", it.Open, it.DailyPeak.Points)
	}
}

func TestPeakClockJitterAndRewind(t *testing.T) {
	h := NewTrafficHistory()
	h.SetGraphed([]string{"eth"})
	h.Add(at("2026-12-13T12:00:05Z"), "eth", 100, 100, 1)
	h.Add(at("2026-12-13T11:55:05Z"), "eth", 1e6, 1e6, 1) // jitter <= 2 steps: ignored
	it := h.Ifaces["eth"]
	if len(it.DailyPeak.Points) != 1 || it.DailyPeak.Points[0].In != 800 || it.Open.N != 1 {
		t.Fatalf("%+v %+v", it.DailyPeak.Points, it.Open)
	}
	h.Add(at("2026-12-13T05:00:05Z"), "eth", 5, 5, 1) // rewind > 2 steps of both series: future buckets dropped
	t0, m0 := at("2026-12-13T05:00:00Z").Unix(), at("2026-12-13T04:00:00Z").Unix()
	if !reflect.DeepEqual(it.DailyPeak.Points, []PeakPoint{{T: t0, In: 40, Out: 40}}) || it.Open.T != t0 || it.Open.N != 1 {
		t.Fatalf("%+v %+v", it.DailyPeak.Points, it.Open)
	}
	if !reflect.DeepEqual(it.MonthlyPeak.Points, []PeakPoint{{T: m0, In: 40, Out: 40}}) {
		t.Fatalf("monthly %+v", it.MonthlyPeak.Points)
	}
}

func TestPeakBoundedOverLongRun(t *testing.T) {
	h := NewTrafficHistory()
	h.SetGraphed([]string{"eth"})
	start := at("2026-11-01T00:00:00Z")
	for ts := start; ts.Before(start.Add(40 * 24 * time.Hour)); ts = ts.Add(time.Minute) {
		h.Add(ts, "eth", 100, 100, 60)
	}
	it := h.Ifaces["eth"]
	if n := len(it.DailyPeak.Points); n != 288 {
		t.Fatalf("daily %d", n)
	}
	if n := len(it.MonthlyPeak.Points); n != 360 {
		t.Fatalf("monthly %d", n)
	}
}

func TestPeakView(t *testing.T) {
	h := NewTrafficHistory()
	h.SetGraphed([]string{"a", "b"})
	h.Add(at("2026-12-13T10:00:05Z"), "a", 1000, 2000, 5)
	v := h.view(at("2026-12-13T10:01:00Z"), map[string]bool{"b": true})
	if v.DailyPeak.Step != 300 || v.DailyPeak.Window != 86400 || v.MonthlyPeak.Step != 7200 || v.MonthlyPeak.Window != 30*86400 {
		t.Fatalf("%+v %+v", v.DailyPeak, v.MonthlyPeak)
	}
	if !reflect.DeepEqual(names(v.DailyPeak), []string{"a", "b"}) || !reflect.DeepEqual(names(v.MonthlyPeak), []string{"a", "b"}) {
		t.Fatalf("%v %v", names(v.DailyPeak), names(v.MonthlyPeak))
	}
	t0 := at("2026-12-13T10:00:00Z").Unix()
	if p := v.DailyPeak.Series[0].Points; len(p) != 1 || p[0] != (TrafficPointView{T: t0, In: 1600, Out: 3200}) {
		t.Fatalf("%+v", p)
	}
	if p := v.MonthlyPeak.Series[0].Points; len(p) != 1 || p[0] != (TrafficPointView{T: t0, In: 1600, Out: 3200}) {
		t.Fatalf("%+v", p)
	}
	if p := v.DailyPeak.Series[1].Points; p == nil || len(p) != 0 {
		t.Fatal("present iface without data must have empty, non-nil points")
	}
	// outside the window
	if p := h.view(at("2026-12-14T10:00:01Z"), nil).DailyPeak.Series[0].Points; len(p) != 0 {
		t.Fatalf("%+v", p)
	}
}

func TestPeakClone(t *testing.T) {
	h := NewTrafficHistory()
	h.SetGraphed([]string{"eth"})
	h.Add(at("2026-12-13T10:00:05Z"), "eth", 1000, 1000, 5)
	c := h.clone()
	h.Add(at("2026-12-13T10:00:10Z"), "eth", 9000, 9000, 5)
	h.Add(at("2026-12-13T10:05:10Z"), "eth", 9000, 9000, 5)
	it := c.Ifaces["eth"]
	if len(it.DailyPeak.Points) != 1 || it.DailyPeak.Points[0].In != 1600 || len(it.MonthlyPeak.Points) != 1 || it.MonthlyPeak.Points[0].In != 1600 {
		t.Fatalf("%+v %+v", it.DailyPeak.Points, it.MonthlyPeak.Points)
	}
	if it.Open.N != 1 || !reflect.DeepEqual(it.Open.In, []uint64{1600}) {
		t.Fatalf("open aliased: %+v", it.Open)
	}
}
