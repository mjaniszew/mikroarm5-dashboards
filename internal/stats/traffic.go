package stats

import (
	"math"
	"slices"
	"time"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros"
)

// Per-interface traffic history for the Network page graphs: bytes per
// 5 min bucket over 24 h and per 2 h bucket over 30 days, like RouterOS
// Graphing daily/monthly graphs.

const (
	trafficMaxIfaces = 16  // bounds memory and state.json size
	trafficMaxGap    = 600 // seconds; longer gaps between polls are not recorded
)

// TrafficPoint is one bucket: bytes counted while Ms milliseconds of polling.
// Rx is IN (received by the router), Tx is OUT.
type TrafficPoint struct {
	T  int64  `json:"t"`
	Ms uint32 `json:"ms"`
	Rx uint64 `json:"r"`
	Tx uint64 `json:"x"`
}

func (p TrafficPoint) start() int64 { return p.T }

// TrafficSeries is a list of buckets of Step seconds kept for Window seconds.
type TrafficSeries struct {
	Step   int64          `json:"step"`
	Window int64          `json:"window"`
	Points []TrafficPoint `json:"points"`
}

// IfaceTraffic is the history of one interface: average series (byte sums)
// and peak series (see peak.go) with the open 5 min peak accumulator.
type IfaceTraffic struct {
	Daily       TrafficSeries `json:"daily"`
	Monthly     TrafficSeries `json:"monthly"`
	DailyPeak   PeakSeries    `json:"dailyPeak"`
	MonthlyPeak PeakSeries    `json:"monthlyPeak"`
	Open        *PeakOpen     `json:"peakOpen,omitempty"`
}

// TrafficHistory is the traffic history persisted in state.json. Graphed is
// the current selection (sorted); Ifaces holds data only for graphed names.
type TrafficHistory struct {
	Graphed []string                 `json:"graphed"`
	Ifaces  map[string]*IfaceTraffic `json:"ifaces"`
}

// NewTrafficHistory returns an empty history.
func NewTrafficHistory() *TrafficHistory {
	return &TrafficHistory{Ifaces: map[string]*IfaceTraffic{}}
}

func newIfaceTraffic() *IfaceTraffic {
	return &IfaceTraffic{
		Daily:   TrafficSeries{Step: dailyStep, Window: dailyWindow},
		Monthly: TrafficSeries{Step: monthlyStep, Window: monthlyWindow},

		DailyPeak:   PeakSeries{Step: dailyStep, Window: dailyWindow},
		MonthlyPeak: PeakSeries{Step: monthlyStep, Window: monthlyWindow},
	}
}

func (s *TrafficSeries) add(now time.Time, rx, tx uint64, ms uint32) {
	if s.Step <= 0 {
		return
	}
	u := now.Unix()
	pts, t, same, ok := place(s.Points, u, s.Step)
	s.Points = pts
	if !ok {
		return
	}
	if same {
		last := &s.Points[len(s.Points)-1]
		last.Ms += ms
		last.Rx += rx
		last.Tx += tx
		return
	}
	s.Points = prune(append(s.Points, TrafficPoint{T: t, Ms: ms, Rx: rx, Tx: tx}), u-s.Window)
}

// Add records rx/tx bytes counted over secs seconds ending at now. The whole
// delta goes to the bucket of now. Gaps of 0 or more than trafficMaxGap
// seconds are skipped, and no entry is created beyond trafficMaxIfaces.
func (h *TrafficHistory) Add(now time.Time, name string, rx, tx uint64, secs float64) {
	if !(secs > 0) || secs > trafficMaxGap {
		return
	}
	it := h.Ifaces[name]
	if it == nil {
		if len(h.Ifaces) >= trafficMaxIfaces {
			return
		}
		it = newIfaceTraffic()
		h.Ifaces[name] = it
	}
	ms := uint32(max(1, math.Round(secs*1000)))
	it.Daily.add(now, rx, tx, ms)
	it.Monthly.add(now, rx, tx, ms)
	it.addPeak(now, rx, tx, secs)
}

// SetGraphed stores the selection (sorted, deduplicated, at most
// trafficMaxIfaces) and deletes the data of names outside it.
func (h *TrafficHistory) SetGraphed(names []string) {
	names = slices.Compact(slices.Sorted(slices.Values(names)))
	if len(names) > trafficMaxIfaces {
		names = names[:trafficMaxIfaces]
	}
	h.Graphed = names
	for n := range h.Ifaces {
		if !slices.Contains(names, n) {
			delete(h.Ifaces, n)
		}
	}
}

// expire deletes entries with no bucket inside the monthly window.
func (h *TrafficHistory) expire(now time.Time) {
	from := now.Unix() - monthlyWindow
	for n, it := range h.Ifaces {
		if p := it.Monthly.Points; len(p) == 0 || p[len(p)-1].T <= from {
			delete(h.Ifaces, n)
		}
	}
}

// graphedNames selects interfaces like RouterOS Graphing: names of enabled
// rules; with an enabled "all" rule or no enabled rule (fallback) every
// polled interface except loopback. Names are unsorted and may repeat;
// SetGraphed normalises them.
func graphedNames(rules []routeros.GraphingRule, ifaces []routeros.Interface) (names []string, fallback bool) {
	for _, r := range rules {
		if r.Disabled || r.Interface == "" {
			continue
		}
		if r.Interface == "all" {
			names, fallback = nil, true
			break
		}
		names = append(names, r.Interface)
	}
	if len(names) == 0 {
		fallback = true
		for _, i := range ifaces {
			if i.Type != "loopback" {
				names = append(names, i.Name)
			}
		}
	}
	return names, fallback
}

// TrafficPointView is a bucket as average bit rates.
type TrafficPointView struct {
	T   int64   `json:"t"`
	In  float64 `json:"in"`
	Out float64 `json:"out"`
}

// IfaceSeriesView is one interface in a graph.
type IfaceSeriesView struct {
	Name   string             `json:"name"`
	Points []TrafficPointView `json:"points"`
}

// TrafficSeriesView is one graph (daily or monthly) for the API.
type TrafficSeriesView struct {
	Step   int64             `json:"step"`
	Window int64             `json:"window"`
	Series []IfaceSeriesView `json:"series"`
}

// TrafficView is the network history for the API: average and peak graphs.
type TrafficView struct {
	Daily       TrafficSeriesView `json:"daily"`
	Monthly     TrafficSeriesView `json:"monthly"`
	DailyPeak   TrafficSeriesView `json:"dailyPeak"`
	MonthlyPeak TrafficSeriesView `json:"monthlyPeak"`
	// Stale and UpdatedAt mirror the snapshot; the web layer formats them.
	Stale     bool      `json:"-"`
	UpdatedAt time.Time `json:"-"`
}

func rate(bytes uint64, ms uint32) float64 {
	return math.Round(float64(bytes)*bitsPerB*1000/float64(ms)*10) / 10
}

func (s TrafficSeries) view(now time.Time) []TrafficPointView {
	out := make([]TrafficPointView, 0, len(s.Points))
	to := now.Unix()
	from := to - s.Window
	for _, p := range s.Points {
		if p.T <= from || p.T > to || p.Ms == 0 {
			continue
		}
		out = append(out, TrafficPointView{T: p.T, In: rate(p.Rx, p.Ms), Out: rate(p.Tx, p.Ms)})
	}
	return out
}

// view lists graphed names that have data or are present, in Graphed order.
func (h *TrafficHistory) view(now time.Time, present map[string]bool) TrafficView {
	v := TrafficView{
		Daily:   TrafficSeriesView{Step: dailyStep, Window: dailyWindow, Series: []IfaceSeriesView{}},
		Monthly: TrafficSeriesView{Step: monthlyStep, Window: monthlyWindow, Series: []IfaceSeriesView{}},

		DailyPeak:   TrafficSeriesView{Step: dailyStep, Window: dailyWindow, Series: []IfaceSeriesView{}},
		MonthlyPeak: TrafficSeriesView{Step: monthlyStep, Window: monthlyWindow, Series: []IfaceSeriesView{}},
	}
	for _, n := range h.Graphed {
		it := h.Ifaces[n]
		if it == nil {
			if !present[n] {
				continue
			}
			it = newIfaceTraffic()
		}
		v.Daily.Series = append(v.Daily.Series, IfaceSeriesView{Name: n, Points: it.Daily.view(now)})
		v.Monthly.Series = append(v.Monthly.Series, IfaceSeriesView{Name: n, Points: it.Monthly.view(now)})
		v.DailyPeak.Series = append(v.DailyPeak.Series, IfaceSeriesView{Name: n, Points: it.DailyPeak.view(now)})
		v.MonthlyPeak.Series = append(v.MonthlyPeak.Series, IfaceSeriesView{Name: n, Points: it.MonthlyPeak.view(now)})
	}
	return v
}

// clone returns a deep copy; nil stays nil.
func (h *TrafficHistory) clone() *TrafficHistory {
	if h == nil {
		return nil
	}
	out := &TrafficHistory{Graphed: copyStrings(h.Graphed), Ifaces: make(map[string]*IfaceTraffic, len(h.Ifaces))}
	for n, it := range h.Ifaces {
		if it == nil {
			out.Ifaces[n] = nil
			continue
		}
		c := *it
		for _, s := range []*TrafficSeries{&c.Daily, &c.Monthly} {
			if s.Points != nil {
				s.Points = append([]TrafficPoint{}, s.Points...)
			}
		}
		for _, s := range []*PeakSeries{&c.DailyPeak, &c.MonthlyPeak} {
			if s.Points != nil {
				s.Points = append([]PeakPoint{}, s.Points...)
			}
		}
		c.Open = it.Open.clone()
		out.Ifaces[n] = &c
	}
	return out
}

// sanitize fixes loaded data like History.sanitize, drops nil entries,
// points with impossible Ms and broken peak data (see PeakSeries.sanitize), and normalises the selection (which drops data of names outside it).
func (h *TrafficHistory) sanitize() {
	if h.Ifaces == nil {
		h.Ifaces = map[string]*IfaceTraffic{}
	}
	fix := func(s *TrafficSeries, step, window int64) {
		if s.Step != step || s.Window != window {
			*s = TrafficSeries{Step: step, Window: window}
			return
		}
		maxMs := uint32((step + trafficMaxGap) * 1000) // a bucket cannot hold more polling time
		s.Points = clean(s.Points, step, window, func(p TrafficPoint) bool { return p.Ms == 0 || p.Ms > maxMs })
	}
	for n, it := range h.Ifaces {
		if it == nil {
			delete(h.Ifaces, n)
			continue
		}
		fix(&it.Daily, dailyStep, dailyWindow)
		fix(&it.Monthly, monthlyStep, monthlyWindow)
		it.DailyPeak.sanitize(dailyStep, dailyWindow)
		it.MonthlyPeak.sanitize(monthlyStep, monthlyWindow)
		if !it.Open.valid(it.DailyPeak.Points) {
			it.Open = nil
		}
	}
	h.SetGraphed(h.Graphed)
}
