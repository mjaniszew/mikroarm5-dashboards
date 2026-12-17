package stats

import (
	"strings"
	"time"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros"
)

// Offline reasons reported for a WAN interface.
const (
	ReasonDisabled = "disabled"
	ReasonLinkDown = "link down"
	ReasonNoLease  = "no DHCP lease"
	ReasonGateway  = "gateway unreachable"
)

// routeIface returns the interface a default route goes out of, or "" when
// it cannot be determined. ifaces holds the names of all router interfaces.
func routeIface(r routeros.Route, ifaces map[string]bool) string {
	for _, gw := range []string{r.ImmediateGW, r.Gateway} {
		if i := strings.LastIndexByte(gw, '%'); i >= 0 && ifaces[gw[i+1:]] {
			return gw[i+1:]
		}
		if ifaces[gw] {
			return gw
		}
	}
	if ifaces[r.VRFInterface] {
		return r.VRFInterface
	}
	return ""
}

// routeMemory remembers the interface of each default route by route ID, so
// a route whose immediate-gw became empty (unresolved, inactive) still counts
// against its interface.
type routeMemory map[string]string

// resolve groups enabled routes by interface. Unmappable routes are dropped
// and IDs no longer present are forgotten.
func (m routeMemory) resolve(routes []routeros.Route, ifaces map[string]bool) map[string][]routeros.Route {
	out := map[string][]routeros.Route{}
	seen := map[string]bool{}
	for _, r := range routes {
		seen[r.ID] = true
		if r.Disabled {
			continue
		}
		ifc := routeIface(r, ifaces)
		if ifc != "" {
			m[r.ID] = ifc
		} else {
			ifc = m[r.ID]
		}
		if ifc == "" {
			continue
		}
		out[ifc] = append(out[ifc], r)
	}
	for id := range m {
		if !seen[id] {
			delete(m, id)
		}
	}
	return out
}

// evalWAN decides whether a WAN interface is online. dhcp is every DHCP
// client on the router, routes are this interface's default routes. When
// extra is false (route/DHCP data unavailable) only the link is checked.
func evalWAN(ifc routeros.Interface, dhcp []routeros.DHCPClient, routes []routeros.Route, extra bool) (bool, string) {
	if ifc.Disabled {
		return false, ReasonDisabled
	}
	if !ifc.Running {
		return false, ReasonLinkDown
	}
	if !extra {
		return true, ""
	}
	for _, d := range dhcp {
		if d.Disabled || d.Interface != ifc.Name {
			continue
		}
		switch strings.TrimRight(d.Status, ".") {
		case "searching", "requesting", "stopped", "error":
			return false, ReasonNoLease
		}
	}
	n := 0
	for _, r := range routes {
		if r.Disabled {
			continue
		}
		if !r.Inactive {
			return true, ""
		}
		n++
	}
	if n > 0 {
		return false, ReasonGateway
	}
	return true, ""
}

// WANTrack is the persisted online/offline history of one WAN interface.
type WANTrack struct {
	Online    bool      `json:"online"`
	Since     time.Time `json:"since"`             // start of current state
	LastDown  time.Time `json:"lastDown,omitzero"` // start of most recent outage
	LastUp    time.Time `json:"lastUp,omitzero"`   // last moment seen online (end of last up period)
	Outages   int       `json:"outages"`           // cumulative count since tracking started
	LinkDowns uint64    `json:"linkDowns"`         // router link-downs counter at last poll
}

// wanObs is one poll's observation of a WAN interface. LinkUp and LinkDown
// are the parsed router last-link-up/down times, zero when unknown.
type wanObs struct {
	Online           bool
	Reason           string
	LinkDowns        uint64
	LinkUp, LinkDown time.Time
}

// trackWAN advances a WAN record by one observation. prev is nil on first
// sight. prevPoll is the previous successful poll (zero if none); rebootAt
// is the approximate boot time when the router rebooted since prevPoll.
func trackWAN(prev *WANTrack, o wanObs, now, prevPoll, rebootAt time.Time) WANTrack {
	if o.LinkUp.After(now) {
		o.LinkUp = now
	}
	if o.LinkDown.After(now) {
		o.LinkDown = now
	}
	or := func(t, def time.Time) time.Time {
		if t.IsZero() {
			return def
		}
		return t
	}
	linkCause := o.Reason == ReasonLinkDown || o.Reason == ReasonDisabled
	var delta uint64 // link-downs since last poll; 0 after a counter reset
	if prev != nil && o.LinkDowns >= prev.LinkDowns {
		delta = o.LinkDowns - prev.LinkDowns
	}
	var t WANTrack
	switch {
	case prev == nil:
		t = WANTrack{Outages: int(o.LinkDowns), LastDown: o.LinkDown}
		switch {
		case o.Online:
			t.Since = or(o.LinkUp, now)
		case linkCause && !o.LinkDown.IsZero():
			t.Since, t.LastUp, t.LastDown = o.LinkDown, o.LinkDown, o.LinkDown
		default:
			t.Since, t.LastDown, t.LastUp = now, now, time.Time{}
			if !linkCause {
				t.Outages++
			}
		}
	case prev.Online && o.Online:
		t = *prev
		switch {
		case !rebootAt.IsZero():
			t.Outages++
			t.LastDown, t.LastUp = rebootAt, rebootAt
			t.Since = now
			if o.LinkUp.After(rebootAt) {
				t.Since = o.LinkUp
			}
		case delta > 0:
			t.Outages += int(delta)
			t.LastDown = or(o.LinkDown, now)
			t.LastUp = t.LastDown
			t.Since = or(o.LinkUp, now)
		}
	case prev.Online:
		t = *prev
		t.Outages += max(1, int(delta))
		start := now
		if linkCause && !o.LinkDown.IsZero() && (prevPoll.IsZero() || o.LinkDown.After(prevPoll)) {
			start = o.LinkDown
		}
		if !rebootAt.IsZero() {
			start = rebootAt
		}
		t.Since, t.LastDown, t.LastUp = start, start, start
	case o.Online:
		t = *prev
		t.Since = now
		if o.LinkUp.After(prev.Since) {
			t.Since = o.LinkUp
		}
	default:
		t = *prev
	}
	t.Online, t.LinkDowns = o.Online, o.LinkDowns
	return t
}
