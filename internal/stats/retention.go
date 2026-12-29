package stats

import "time"

// EnforceRetention deletes history older than the retention period measured
// against now, independent of polling: day buckets before the last keepDays
// calendar days (the cutoff the poll path uses) or dated after tomorrow (a
// clock jump), and graph buckets outside each series' window. The MAC- and
// interface-keyed maps are trimmed to their count caps. WAN outage history is
// aged by ageWAN. It returns the number of removed items (days, ports, capped
// keys, buckets, expired traffic interfaces, client traffic buckets and
// expired client histories) plus the number of changed WAN tracks. While the
// router clock is not set (see clockPlausible) it does nothing and returns 0.
// Clients and interfaces in the current snapshot are never evicted by the
// caps.
func (s *State) EnforceRetention(now time.Time) int {
	if !clockPlausible(now) {
		return 0
	}
	now = now.Local()
	cutoff := now.AddDate(0, 0, -(keepDays - 1)).Format(dayFormat)
	latest := now.AddDate(0, 0, 1).Format(dayFormat)
	s.mu.Lock()
	defer s.mu.Unlock()
	n := pruneDaily(s.p.Daily, cutoff, latest)
	n += pruneDaily(s.p.ClientDaily, cutoff, latest)
	n += pruneClientPorts(s.p.ClientPorts, cutoff, latest)
	n += pruneLastSeen(s.p.ClientLastSeen, now)
	// the caps keep what the last poll saw (nothing yet at start, so a
	// loaded oversized file is trimmed fully)
	ifaces := make(map[string]bool, len(s.snap.Interfaces))
	for _, v := range s.snap.Interfaces {
		ifaces[v.Name] = true
	}
	macs := make(map[string]bool, len(s.snap.Clients))
	for _, v := range s.snap.Clients {
		macs[v.MAC] = true
	}
	isMAC := func(mac string) bool { return macs[mac] }
	n += capDaily(s.p.Daily, maxDailyIfaces, func(name string) bool { return ifaces[name] })
	n += capDaily(s.p.ClientDaily, maxClientMACs, isMAC)
	n += capPorts(s.p.ClientPorts, maxClientPorts, isMAC)
	n += capLastSeen(s.p.ClientLastSeen, maxClientMACs, isMAC)
	u := now.Unix()
	if h := s.p.ResourceHistory; h != nil {
		for _, sr := range []*Series{&h.Daily, &h.Weekly, &h.Monthly} {
			n += pruneCount(&sr.Points, u-sr.Window)
		}
	}
	if th := s.p.TrafficHistory; th != nil {
		for _, it := range th.Ifaces { // never nil: Import sanitizes, Add creates
			n += pruneCount(&it.Daily.Points, u-it.Daily.Window)
			n += pruneCount(&it.Monthly.Points, u-it.Monthly.Window)
			n += pruneCount(&it.DailyPeak.Points, u-it.DailyPeak.Window)
			n += pruneCount(&it.MonthlyPeak.Points, u-it.MonthlyPeak.Window)
		}
		before := len(th.Ifaces)
		th.expire(now)
		n += before - len(th.Ifaces)
	}
	if ch := s.p.ClientHistory; ch != nil {
		n += pruneCount(&ch.Polled, u-monthlyWindow)
		n += ch.pruneMACs(u - monthlyWindow)
		n += capClientHist(ch, maxClientHistMACs, isMAC)
	}
	n += ageWAN(s.p.WANStatus, now.AddDate(0, 0, -keepDays))
	return n
}

// ageWAN forgets WAN outage history before cutoff. An online interface whose
// last outage started before cutoff gets no LastDown and 0 outages; an
// outage still going on since before cutoff keeps LastDown (it is the current
// state) and counts as 1. A LastUp before cutoff is cleared. Since and
// LinkDowns are current state and kept. It returns the number of tracks
// changed.
func ageWAN(m map[string]WANTrack, cutoff time.Time) int {
	n := 0
	for name, t := range m {
		old := t
		if !t.LastDown.IsZero() && t.LastDown.Before(cutoff) {
			if t.Online {
				t.LastDown, t.Outages = time.Time{}, 0
			} else {
				t.Outages = 1
			}
		}
		if !t.LastUp.IsZero() && t.LastUp.Before(cutoff) {
			t.LastUp = time.Time{}
		}
		if t != old {
			m[name] = t
			n++
		}
	}
	return n
}

// pruneCount prunes *pts with prune and returns the number of buckets dropped.
func pruneCount[P bucketed](pts *[]P, from int64) int {
	before := len(*pts)
	*pts = prune(*pts, from)
	return before - len(*pts)
}
