package stats

import (
	"cmp"
	"slices"
)

// Count caps for the maps whose keys come and go with the network: rotating
// or private Wi-Fi MACs and dynamic per-session interfaces would otherwise
// grow them without bound within the 30-day window (about 3 KB per MAC).
// Keys of current clients and interfaces are never evicted, so the effective
// bound is the cap plus the size of the router's current host or interface
// table. Variables so tests can lower them.
var (
	maxClientMACs  = 2048 // ClientDaily, ClientLastSeen
	maxClientPorts = 4096 // ClientPorts
	maxDailyIfaces = 256  // Daily

	maxClientHistMACs = 256 // ClientHistory.MACs (about 9 KB per MAC at most)
)

// capDaily evicts the keys of m with the oldest last-seen day (ties by key)
// until at most n are left, never evicting a key for which keep (if not nil)
// is true; m may then stay above n by the number of kept keys. It does no
// work when len(m) <= n and returns the number of keys evicted.
func capDaily(m map[string]map[string]Bytes, n int, keep func(string) bool) int {
	return capBy(m, n, keep, func(days map[string]Bytes) string {
		last := ""
		for d := range days {
			last = max(last, d)
		}
		return last
	})
}

// capPorts is capDaily for the remembered client ports, by their Day.
func capPorts(m map[string]PortSeen, n int, keep func(string) bool) int {
	return capBy(m, n, keep, func(p PortSeen) string { return p.Day })
}

// capLastSeen is capDaily for the client last-seen times.
func capLastSeen(m map[string]int64, n int, keep func(string) bool) int {
	return capBy(m, n, keep, func(u int64) int64 { return u })
}

func capBy[V any, L cmp.Ordered](m map[string]V, n int, keep func(string) bool, lastSeen func(V) L) int {
	if len(m) <= n {
		return 0
	}
	type cand struct {
		key  string
		last L
	}
	cands := make([]cand, 0, len(m))
	for k, v := range m {
		if keep == nil || !keep(k) {
			cands = append(cands, cand{k, lastSeen(v)})
		}
	}
	slices.SortFunc(cands, func(a, b cand) int {
		return cmp.Or(cmp.Compare(a.last, b.last), cmp.Compare(a.key, b.key))
	})
	evicted := 0
	for _, c := range cands {
		if len(m) <= n {
			break
		}
		delete(m, c.key)
		evicted++
	}
	return evicted
}
