package stats

// Shared bucket mechanics for the resource and traffic histories.

// bucketed is a history bucket with a start time (unix seconds).
type bucketed interface{ start() int64 }

func (p Point) start() int64 { return p.T }

// place prepares pts for a sample at unix time u with buckets of step seconds.
// A clock corrected back (NTP/RTC fix) by more than 2 steps drops buckets from
// the "future". It returns the points, the bucket start t, same=true when t is
// the last bucket, and ok=false when the sample must be ignored (small
// backward jitter of at most 2 steps).
func place[P bucketed](pts []P, u, step int64) (out []P, t int64, same, ok bool) {
	t = u - u%step
	if n := len(pts); n > 0 && pts[n-1].start()-t > 2*step {
		i := n
		for i > 0 && pts[i-1].start() >= t {
			i--
		}
		pts = pts[:i]
	}
	if n := len(pts); n > 0 {
		last := pts[n-1].start()
		if t < last {
			return pts, t, false, false
		}
		return pts, t, t == last, true
	}
	return pts, t, false, true
}

// prune drops buckets starting at or before from.
func prune[P bucketed](pts []P, from int64) []P {
	cut := 0
	for cut < len(pts) && pts[cut].start() <= from {
		cut++
	}
	if cut > 0 {
		pts = append(pts[:0], pts[cut:]...)
	}
	return pts
}

// clean fixes loaded buckets: empty, misaligned or out of order buckets are
// dropped, as are buckets at or before newest-window; at most window/step
// (the newest) are kept.
func clean[P bucketed](pts []P, step, window int64, empty func(P) bool) []P {
	kept := pts[:0]
	for _, p := range pts {
		if empty(p) || p.start()%step != 0 || (len(kept) > 0 && p.start() <= kept[len(kept)-1].start()) {
			continue
		}
		kept = append(kept, p)
	}
	if n := len(kept); n > 0 {
		from := kept[n-1].start() - window
		cut := 0
		for cut < n && kept[cut].start() <= from {
			cut++
		}
		cut = max(cut, n-int(window/step))
		kept = kept[cut:]
	}
	return kept
}
