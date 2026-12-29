package stats

import (
	"math"
	"time"
)

// Per-client traffic history for the client stats page: 2 h buckets over 30
// days, like the monthly Network graph. Polling time is kept once for all
// clients (Polled); per MAC only buckets with traffic are stored, so idle
// clients cost nothing. A polled bucket without an entry is 0 bps, a bucket
// without polling time (app down) is a gap.

// PolledPoint is the polling time of all clients in one 2 h bucket.
type PolledPoint struct {
	T  int64  `json:"t"`
	Ms uint32 `json:"ms"`
}

// ClientPoint is one client's bytes in one 2 h bucket, from the client's
// point of view (Rx = received by the client).
type ClientPoint struct {
	T  int64  `json:"t"`
	Rx uint64 `json:"r"`
	Tx uint64 `json:"x"`
}

func (p PolledPoint) start() int64 { return p.T }
func (p ClientPoint) start() int64 { return p.T }

// ClientHistory is the per-client history persisted in state.json.
type ClientHistory struct {
	Polled []PolledPoint            `json:"polled"`
	MACs   map[string][]ClientPoint `json:"macs"`
}

// NewClientHistory returns an empty history.
func NewClientHistory() *ClientHistory { return &ClientHistory{MACs: map[string][]ClientPoint{}} }

// Add records one clients fetch: secs seconds of polling ending at now and
// the bytes of each MAC in that time. Gaps of 0 or more than trafficMaxGap
// seconds are skipped (like TrafficHistory.Add).
func (h *ClientHistory) Add(now time.Time, perMAC map[string]Bytes, secs float64) {
	if !(secs > 0) || secs > trafficMaxGap {
		return
	}
	u, from := now.Unix(), now.Unix()-monthlyWindow
	pts, t, same, ok := place(h.Polled, u, monthlyStep)
	if len(pts) < len(h.Polled) { // clock set back: drop the "future" of every MAC
		h.dropFrom(t)
	}
	h.Polled = pts
	if !ok {
		return
	}
	ms := uint32(max(1, math.Round(secs*1000)))
	if same {
		h.Polled[len(h.Polled)-1].Ms += ms
	} else { // new 2 h bucket: drop everything older than the window, idle MACs included
		h.Polled = prune(append(h.Polled, PolledPoint{T: t, Ms: ms}), from)
		h.pruneMACs(from)
	}
	for mac, b := range perMAC {
		if b.Rx == 0 && b.Tx == 0 {
			continue
		}
		cp, _, same, ok := place(h.MACs[mac], u, monthlyStep)
		switch {
		case !ok:
		case same:
			cp[len(cp)-1].Rx += b.Rx
			cp[len(cp)-1].Tx += b.Tx
		default:
			cp = prune(append(cp, ClientPoint{T: t, Rx: b.Rx, Tx: b.Tx}), from)
		}
		h.MACs[mac] = cp
	}
}

// pruneMACs drops buckets at or before from in every MAC, deletes MACs left
// empty and returns the number of buckets plus MACs removed.
func (h *ClientHistory) pruneMACs(from int64) int {
	n := 0
	for mac, p := range h.MACs {
		n += pruneCount(&p, from)
		if len(p) == 0 {
			delete(h.MACs, mac)
			n++
			continue
		}
		h.MACs[mac] = p
	}
	return n
}

// dropFrom drops buckets starting at or after t in every MAC and deletes
// MACs left empty.
func (h *ClientHistory) dropFrom(t int64) {
	for mac, p := range h.MACs {
		i := len(p)
		for i > 0 && p[i-1].T >= t {
			i--
		}
		if i == 0 {
			delete(h.MACs, mac)
			continue
		}
		h.MACs[mac] = p[:i]
	}
}

// ClientPointView is a bucket as average bit rates for the API.
type ClientPointView struct {
	T  int64   `json:"t"`
	Rx float64 `json:"rx"`
	Tx float64 `json:"tx"`
}

// view returns mac's average rates in (now-window, now], one per polled
// bucket from its first bucket with traffic on; never nil.
func (h *ClientHistory) view(now time.Time, mac string) []ClientPointView {
	out := []ClientPointView{}
	to, from, i := now.Unix(), now.Unix()-monthlyWindow, 0
	pts := h.MACs[mac]
	for len(pts) > 0 && pts[0].T <= from { // the graph starts at traffic inside the window
		pts = pts[1:]
	}
	if len(pts) == 0 {
		return out
	}
	for _, p := range h.Polled {
		if p.T <= from || p.T > to || p.Ms == 0 || p.T < pts[0].T {
			continue
		}
		for i < len(pts) && pts[i].T < p.T {
			i++
		}
		v := ClientPointView{T: p.T}
		if i < len(pts) && pts[i].T == p.T {
			v.Rx, v.Tx = rate(pts[i].Rx, p.Ms), rate(pts[i].Tx, p.Ms)
		}
		out = append(out, v)
	}
	return out
}

// clone returns a deep copy; nil stays nil.
func (h *ClientHistory) clone() *ClientHistory {
	if h == nil {
		return nil
	}
	out := &ClientHistory{MACs: make(map[string][]ClientPoint, len(h.MACs))}
	if h.Polled != nil {
		out.Polled = append([]PolledPoint{}, h.Polled...)
	}
	for mac, p := range h.MACs {
		out.MACs[mac] = append([]ClientPoint{}, p...)
	}
	return out
}

// sanitize fixes loaded data like TrafficHistory.sanitize: empty, misaligned
// or out of order buckets, polled buckets with impossible polling time and
// buckets outside the window are dropped, as are MACs left without buckets.
func (h *ClientHistory) sanitize() {
	if h.MACs == nil {
		h.MACs = map[string][]ClientPoint{}
	}
	maxMs := uint32((monthlyStep + trafficMaxGap) * 1000) // a bucket cannot hold more polling time
	h.Polled = clean(h.Polled, monthlyStep, monthlyWindow, func(p PolledPoint) bool { return p.Ms == 0 || p.Ms > maxMs })
	for mac, p := range h.MACs {
		p = clean(p, monthlyStep, monthlyWindow, func(c ClientPoint) bool { return c.Rx == 0 && c.Tx == 0 })
		if len(p) == 0 {
			delete(h.MACs, mac)
			continue
		}
		h.MACs[mac] = p
	}
}

// capClientHist evicts the MACs with the oldest last bucket until at most n
// are left (see capBy), never those for which keep is true, and returns the
// number evicted.
func capClientHist(h *ClientHistory, n int, keep func(string) bool) int {
	return capBy(h.MACs, n, keep, func(p []ClientPoint) int64 {
		if len(p) == 0 {
			return 0
		}
		return p[len(p)-1].T
	})
}
