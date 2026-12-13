package stats

import (
	"math"
	"time"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros"
)

// Resource history like RouterOS Graphing: 5 min / 30 min / 2 h averages
// over 24 h / 7 d / 30 d. Each series accumulates independently.

const (
	dailyStep, dailyWindow     = 300, 86400
	weeklyStep, weeklyWindow   = 1800, 7 * 86400
	monthlyStep, monthlyWindow = 7200, 30 * 86400
)

// Point is one bucket: sample count and sums, so open buckets average exactly.
type Point struct {
	T    int64  `json:"t"` // bucket start, unix seconds
	N    uint32 `json:"n"`
	CPU  uint64 `json:"c"` // sum of cpu-load %
	Mem  uint64 `json:"m"` // sum of used memory bytes
	Disk uint64 `json:"d"` // sum of used disk bytes
}

// Series is a list of buckets of Step seconds kept for Window seconds.
// Create it with newSeries; Step must be > 0.
type Series struct {
	Step   int64   `json:"step"`
	Window int64   `json:"window"`
	Points []Point `json:"points"`
}

// History is the resource history persisted in state.json.
type History struct {
	Daily     Series `json:"daily"`
	Weekly    Series `json:"weekly"`
	Monthly   Series `json:"monthly"`
	MemTotal  uint64 `json:"memTotal"`
	DiskTotal uint64 `json:"diskTotal"`
}

func newSeries(step, window int64) Series { return Series{Step: step, Window: window} }

// NewHistory returns an empty history with the RouterOS ranges.
func NewHistory() *History {
	return &History{
		Daily:   newSeries(dailyStep, dailyWindow),
		Weekly:  newSeries(weeklyStep, weeklyWindow),
		Monthly: newSeries(monthlyStep, monthlyWindow),
	}
}

// add records one sample. The series must come from newSeries (Step > 0);
// a zero Series is left untouched.
func (s *Series) add(now time.Time, cpu, mem, disk uint64) {
	if s.Step <= 0 {
		return
	}
	u := now.Unix()
	t := u - u%s.Step
	if n := len(s.Points); n > 0 && s.Points[n-1].T-t > 2*s.Step {
		// Clock corrected back (NTP/RTC fix): drop buckets from the "future",
		// keep older history and record the sample normally.
		i := n
		for i > 0 && s.Points[i-1].T >= t {
			i--
		}
		s.Points = s.Points[:i]
	}
	if n := len(s.Points); n > 0 {
		last := &s.Points[n-1]
		if t < last.T {
			return // small backward jitter (<= 2 steps): ignore the sample
		}
		if t == last.T {
			last.N++
			last.CPU += cpu
			last.Mem += mem
			last.Disk += disk
			return
		}
	}
	s.Points = append(s.Points, Point{T: t, N: 1, CPU: cpu, Mem: mem, Disk: disk})
	cut := 0
	for cut < len(s.Points) && s.Points[cut].T <= u-s.Window {
		cut++
	}
	if cut > 0 {
		s.Points = append(s.Points[:0], s.Points[cut:]...)
	}
}

// Add records one /system/resource sample in every series.
func (h *History) Add(now time.Time, r routeros.Resource) {
	mem, disk := used(r.FreeMem, r.TotalMem), used(r.FreeHDD, r.TotalHDD)
	h.MemTotal, h.DiskTotal = r.TotalMem, r.TotalHDD
	cpu := uint64(min(max(r.CPULoad, 0), 100))
	for _, s := range []*Series{&h.Daily, &h.Weekly, &h.Monthly} {
		s.add(now, cpu, mem, disk)
	}
}

func used(free, total uint64) uint64 {
	if free > total {
		return 0
	}
	return total - free
}

// PointView is an averaged bucket for the API.
type PointView struct {
	T    int64   `json:"t"`
	CPU  float64 `json:"cpu"`
	Mem  uint64  `json:"mem"`
	Disk uint64  `json:"disk"`
}

// view returns averaged points inside (now-Window, now]; never nil.
func (s Series) view(now time.Time) []PointView {
	out := make([]PointView, 0, len(s.Points))
	to := now.Unix()
	from := to - s.Window
	for _, p := range s.Points {
		if p.T <= from || p.T > to || p.N == 0 {
			continue
		}
		n := uint64(p.N)
		out = append(out, PointView{
			T:    p.T,
			CPU:  math.Round(float64(p.CPU)/float64(n)*10) / 10,
			Mem:  p.Mem / n,
			Disk: p.Disk / n,
		})
	}
	return out
}

// clone returns a deep copy; nil stays nil.
func (h *History) clone() *History {
	if h == nil {
		return nil
	}
	out := *h
	for _, s := range []*Series{&out.Daily, &out.Weekly, &out.Monthly} {
		if s.Points != nil {
			s.Points = append([]Point{}, s.Points...)
		}
	}
	return &out
}

// sanitize fixes loaded data: a series with other ranges than this version
// uses is reset, and empty, misaligned or out of order buckets are dropped,
// as are buckets at or before newest - Window. At most Window/Step buckets
// (the newest) are kept.
func (h *History) sanitize() {
	fix := func(s *Series, step, window int64) {
		if s.Step != step || s.Window != window {
			*s = newSeries(step, window)
			return
		}
		kept := s.Points[:0]
		for _, p := range s.Points {
			if p.N == 0 || p.T%step != 0 || (len(kept) > 0 && p.T <= kept[len(kept)-1].T) {
				continue
			}
			kept = append(kept, p)
		}
		if n := len(kept); n > 0 {
			from := kept[n-1].T - window
			cut := 0
			for cut < n && kept[cut].T <= from {
				cut++
			}
			cut = max(cut, n-int(window/step))
			kept = kept[cut:]
		}
		s.Points = kept
	}
	fix(&h.Daily, dailyStep, dailyWindow)
	fix(&h.Weekly, weeklyStep, weeklyWindow)
	fix(&h.Monthly, monthlyStep, monthlyWindow)
}
