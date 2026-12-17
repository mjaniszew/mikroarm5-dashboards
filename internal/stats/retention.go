package stats

import "time"

// EnforceRetention deletes history older than the retention period measured
// against now, independent of polling: day buckets before the last keepDays
// calendar days (the cutoff the poll path uses) and graph buckets outside
// each series' window. It returns the number of removed items (days, ports,
// buckets and expired traffic interfaces).
func (s *State) EnforceRetention(now time.Time) int {
	now = now.Local()
	cutoff := now.AddDate(0, 0, -(keepDays - 1)).Format(dayFormat)
	s.mu.Lock()
	defer s.mu.Unlock()
	n := pruneDaily(s.p.Daily, cutoff)
	n += pruneDaily(s.p.ClientDaily, cutoff)
	n += pruneClientPorts(s.p.ClientPorts, cutoff)
	u := now.Unix()
	if h := s.p.ResourceHistory; h != nil {
		for _, sr := range []*Series{&h.Daily, &h.Weekly, &h.Monthly} {
			n += pruneCount(&sr.Points, u-sr.Window)
		}
	}
	if th := s.p.TrafficHistory; th != nil {
		for _, it := range th.Ifaces {
			if it == nil {
				continue
			}
			n += pruneCount(&it.Daily.Points, u-it.Daily.Window)
			n += pruneCount(&it.Monthly.Points, u-it.Monthly.Window)
		}
		before := len(th.Ifaces)
		th.expire(now)
		n += before - len(th.Ifaces)
	}
	return n
}

// pruneCount prunes *pts with prune and returns the number of buckets dropped.
func pruneCount[P bucketed](pts *[]P, from int64) int {
	before := len(*pts)
	*pts = prune(*pts, from)
	return before - len(*pts)
}
