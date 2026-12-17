package stats

import (
	"strings"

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
