package stats

import (
	"cmp"
	"math"
	"slices"
	"sort"
	"time"
)

// Peak traffic history for the Network page peak graphs, next to the
// average graphs of traffic.go:
//   - daily: per 5 min bucket the 95th percentile (nearest rank) of the
//     per-poll IN/OUT bit rates, so short momentary peaks are excluded;
//   - monthly: per 2 h bucket the highest of those 5 min values, IN and OUT
//     separately.
//
// Only the open 5 min bucket needs samples: its peakTopK highest rates per
// direction, which is enough for an exact 95th percentile of up to 319
// samples (POLL_INTERVAL >= ~1 s). With more samples the K-th highest rate
// is used, which is slightly above the 95th percentile.

const peakTopK = 16

// PeakPoint is one bucket of a peak series, in bit/s.
type PeakPoint struct {
	T   int64  `json:"t"`
	In  uint64 `json:"i"`
	Out uint64 `json:"o"`
}

func (p PeakPoint) start() int64 { return p.T }

// PeakSeries is a list of peak buckets of Step seconds kept for Window seconds.
type PeakSeries struct {
	Step   int64       `json:"step"`
	Window int64       `json:"window"`
	Points []PeakPoint `json:"points"`
}

// PeakOpen accumulates the open 5 min bucket starting at T: the number of
// samples N and the highest rates (bit/s, descending, at most peakTopK).
type PeakOpen struct {
	T   int64    `json:"t"`
	N   uint32   `json:"n"`
	In  []uint64 `json:"i"`
	Out []uint64 `json:"o"`
}

func insertTop(s []uint64, v uint64) []uint64 {
	i := sort.Search(len(s), func(i int) bool { return s[i] < v })
	if i >= peakTopK {
		return s
	}
	s = slices.Insert(s, i, v)
	if len(s) > peakTopK {
		s = s[:peakTopK]
	}
	return s
}

func (o *PeakOpen) add(in, out uint64) {
	o.N++
	o.In = insertTop(o.In, in)
	o.Out = insertTop(o.Out, out)
}

// pick returns the nearest-rank 95th percentile of n samples whose highest
// values are top: the k-th highest with k = n - ceil(0.95 n) + 1.
func pick(top []uint64, n uint32) uint64 {
	if len(top) == 0 || n == 0 {
		return 0
	}
	k := int(n) - int((95*uint64(n)+99)/100) + 1
	return top[min(k, len(top))-1]
}

func (o *PeakOpen) in() uint64  { return pick(o.In, o.N) }
func (o *PeakOpen) out() uint64 { return pick(o.Out, o.N) }

// upsert sets the bucket of unix time u to p (p.T is set here), appending a
// new bucket when needed. It returns false when the sample must be ignored
// (small backward clock jitter, see place).
func (s *PeakSeries) upsert(u int64, val func(t int64) (in, out uint64)) bool {
	pts, t, same, ok := place(s.Points, u, s.Step)
	s.Points = pts
	if !ok {
		return false
	}
	in, out := val(t)
	if same {
		last := &s.Points[len(s.Points)-1]
		last.In, last.Out = in, out
		return true
	}
	s.Points = prune(append(s.Points, PeakPoint{T: t, In: in, Out: out}), u-s.Window)
	return true
}

// addPeak records one poll: rx/tx bytes over secs seconds ending at now.
// The caller (TrafficHistory.Add) already skipped bad elapsed times.
func (it *IfaceTraffic) addPeak(now time.Time, rx, tx uint64, secs float64) {
	if it.DailyPeak.Step <= 0 || it.MonthlyPeak.Step <= 0 {
		return
	}
	bps := func(b uint64) uint64 { return uint64(math.Round(float64(b) * bitsPerB / secs)) }
	u := now.Unix()
	ok := it.DailyPeak.upsert(u, func(t int64) (uint64, uint64) {
		if it.Open == nil || it.Open.T != t {
			it.Open = &PeakOpen{T: t}
		}
		it.Open.add(bps(rx), bps(tx))
		return it.Open.in(), it.Open.out()
	})
	if !ok {
		return
	}
	// The open bucket's value can go down as samples arrive, so the 2 h
	// bucket is recomputed from its 5 min buckets rather than kept as a max.
	it.MonthlyPeak.upsert(u, func(t int64) (in, out uint64) {
		for _, p := range it.DailyPeak.Points {
			if p.T >= t && p.T < t+it.MonthlyPeak.Step {
				in, out = max(in, p.In), max(out, p.Out)
			}
		}
		return in, out
	})
}

func (s PeakSeries) view(now time.Time) []TrafficPointView {
	out := make([]TrafficPointView, 0, len(s.Points))
	to := now.Unix()
	from := to - s.Window
	for _, p := range s.Points {
		if p.T <= from || p.T > to {
			continue
		}
		out = append(out, TrafficPointView{T: p.T, In: float64(p.In), Out: float64(p.Out)})
	}
	return out
}

func (o *PeakOpen) clone() *PeakOpen {
	if o == nil {
		return nil
	}
	c := *o
	c.In, c.Out = slices.Clone(o.In), slices.Clone(o.Out)
	return &c
}

// sanitize fixes a loaded series: a wrong step/window resets it (files from
// before the peak graphs load with empty peak series); misaligned, out of
// order and out of window points are dropped like in the other series.
func (s *PeakSeries) sanitize(step, window int64) {
	if s.Step != step || s.Window != window {
		*s = PeakSeries{Step: step, Window: window}
		return
	}
	s.Points = clean(s.Points, step, window, func(PeakPoint) bool { return false })
}

// valid reports whether a loaded accumulator can continue: it belongs to the
// last daily peak bucket and holds 1..peakTopK descending rates per direction,
// no more than its sample count.
func (o *PeakOpen) valid(daily []PeakPoint) bool {
	if o == nil || len(daily) == 0 || o.T != daily[len(daily)-1].T || o.T%dailyStep != 0 {
		return false
	}
	ok := func(s []uint64) bool {
		return len(s) > 0 && len(s) <= peakTopK && len(s) <= int(o.N) &&
			slices.IsSortedFunc(s, func(a, b uint64) int { return cmp.Compare(b, a) }) // descending
	}
	return ok(o.In) && ok(o.Out)
}
