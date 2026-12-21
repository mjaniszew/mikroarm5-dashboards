package stats

import (
	"cmp"
	"net/netip"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros"
)

// clientRow is one connected client built from the router tables.
type clientRow struct {
	MAC, Name, IP, Interface string
	VLAN                     int // 0 = none
	SSID                     string
	Wireless                 bool
	DHCP                     bool     // from a bound DHCP lease; false = static IP (ARP only)
	StaticLease              bool     // DHCP from a static lease (reservation)
	IPv6                     []string // best first, see indexIPv6
}

// clientTables indexes the router tables by upper-case MAC.
type clientTables struct {
	names   map[string]routeros.Lease        // lease used for the name, bound first
	hosts   map[string][]routeros.BridgeHost // non-local, non-bridge ports only
	hostMAC []string                         // MACs of hosts in API order
	wifi    map[string]routeros.WifiReg
	vlans   map[string]int // interface name -> VLAN ID
	servers map[string]string
	bridges map[string]bool
	ipv6    map[string][]string

	// activity signals, see clientActivity
	arpReach  map[string]bool          // MAC has a reachable ARP entry
	ipv6Reach map[string]bool          // MAC has a reachable IPv6 neighbour entry
	leaseSeen map[string]time.Duration // smallest known lease last-seen per MAC
}

func indexClientTables(d routeros.ClientData, bridges []string) clientTables {
	t := clientTables{
		names:   map[string]routeros.Lease{},
		hosts:   map[string][]routeros.BridgeHost{},
		wifi:    map[string]routeros.WifiReg{},
		vlans:   make(map[string]int, len(d.VLANs)),
		servers: make(map[string]string, len(d.DHCPServers)),
		bridges: make(map[string]bool, len(bridges)),
		ipv6:    indexIPv6(d.IPv6),

		arpReach:  map[string]bool{},
		ipv6Reach: map[string]bool{},
		leaseSeen: map[string]time.Duration{},
	}
	for _, a := range d.ARP {
		if a.Status == "reachable" && a.MAC != "" {
			t.arpReach[strings.ToUpper(a.MAC)] = true
		}
	}
	for _, n := range d.IPv6 {
		if n.Status == "reachable" && n.MAC != "" {
			t.ipv6Reach[strings.ToUpper(n.MAC)] = true
		}
	}
	for _, b := range bridges {
		t.bridges[b] = true
	}
	for _, l := range d.Leases {
		m := strings.ToUpper(l.MAC)
		if prev, ok := t.names[m]; !ok || (prev.Status != "bound" && l.Status == "bound") {
			t.names[m] = l
		}
		if prev, ok := t.leaseSeen[m]; l.LastSeen >= 0 && (!ok || l.LastSeen < prev) {
			t.leaseSeen[m] = l.LastSeen
		}
	}
	for _, h := range d.Hosts {
		m := strings.ToUpper(h.MAC)
		if h.Local || m == "" || h.Port == "" || t.bridges[h.Port] {
			continue
		}
		if _, ok := t.hosts[m]; !ok {
			t.hostMAC = append(t.hostMAC, m)
		}
		t.hosts[m] = append(t.hosts[m], h)
	}
	for _, w := range d.Wifi {
		m := strings.ToUpper(w.MAC)
		if _, ok := t.wifi[m]; !ok {
			t.wifi[m] = w
		}
	}
	for _, v := range d.VLANs {
		t.vlans[v.Name] = v.ID
	}
	for _, s := range d.DHCPServers {
		t.servers[s.Name] = s.Interface
	}
	return t
}

// mergeClients builds the connected-client rows. Bound DHCP leases are the
// primary source; alive ARP entries add static-IP clients that are on a bridge
// port (current or remembered) or in the Wi-Fi registration table. The
// interface is the Wi-Fi interface, else the current bridge port, else the
// remembered port, else empty; it is never a bridge nor the ARP interface.
// bridges are the names of /interface entries of type bridge.
//
// It also returns the current bridge port of every MAC with a usable host
// entry, for the caller to remember. Named rows come first (by name,
// case-insensitive), then unnamed rows by IP.
func mergeClients(d routeros.ClientData, wireless, bridges []string,
	remembered map[string]PortSeen) ([]clientRow, map[string]string) {
	return mergeIndexed(d, indexClientTables(d, bridges), wireless, remembered)
}

// mergeIndexed is mergeClients with the tables already indexed.
func mergeIndexed(d routeros.ClientData, t clientTables, wireless []string,
	remembered map[string]PortSeen) ([]clientRow, map[string]string) {
	isAP := make(map[string]bool, len(wireless))
	for _, n := range wireless {
		isAP[n] = true
	}
	rows := []clientRow{}
	vlanOf := map[string]int{}
	listed := map[string]bool{}
	leaseIP := map[string]bool{}
	add := func(r clientRow) {
		if wifi, ok := t.wifi[r.MAC]; ok {
			r.Interface, r.SSID, r.Wireless = wifi.Interface, wifi.SSID, true
		} else if hs := t.hosts[r.MAC]; len(hs) > 0 {
			r.Interface = pickHost(hs, r.VLAN).Port
		} else if p, ok := remembered[r.MAC]; ok && !t.bridges[p.Port] {
			r.Interface = p.Port
		}
		r.Wireless = r.Wireless || isAP[r.Interface]
		r.IPv6 = t.ipv6[r.MAC]
		listed[r.MAC] = true
		vlanOf[r.MAC] = r.VLAN
		rows = append(rows, r)
	}

	for _, l := range d.Leases {
		if l.Status == "bound" && l.Address != "" {
			leaseIP[l.Address] = true
		}
	}
	for _, l := range d.Leases {
		mac := strings.ToUpper(l.MAC)
		if l.Status != "bound" || l.Address == "" || mac == "" || listed[mac] {
			continue
		}
		add(clientRow{MAC: mac, IP: l.Address, Name: leaseName(l), VLAN: t.vlans[t.servers[l.Server]],
			DHCP: true, StaticLease: !l.Dynamic})
	}
	for _, a := range d.ARP {
		mac := strings.ToUpper(a.MAC)
		if mac == "" || listed[mac] || leaseIP[a.Address] || a.Address == "" || !arpAlive(a) {
			continue
		}
		_, onWifi := t.wifi[mac]
		p, haveRemembered := remembered[mac]
		haveRemembered = haveRemembered && p.Port != "" && !t.bridges[p.Port]
		if !onWifi && len(t.hosts[mac]) == 0 && !haveRemembered {
			continue
		}
		add(clientRow{MAC: mac, IP: a.Address, Name: leaseName(t.names[mac]), VLAN: t.vlans[a.Interface]})
	}
	sortClientRows(rows)

	ports := make(map[string]string, len(t.hostMAC))
	for _, mac := range t.hostMAC {
		ports[mac] = pickHost(t.hosts[mac], vlanOf[mac]).Port
	}
	return rows, ports
}

// activeWindow is how recent the last activity of an Active client is.
const activeWindow = 60 * time.Second

// clientActivity is the time of the latest activity of mac seen in this
// poll, or zero with no signal: now for traffic since the previous poll or a
// reachable ARP or IPv6 neighbour entry, now minus the Wi-Fi last-activity,
// and now minus the DHCP lease last-seen.
func clientActivity(mac string, t clientTables, traffic Bytes, now time.Time) time.Time {
	if traffic.Rx > 0 || traffic.Tx > 0 || t.arpReach[mac] || t.ipv6Reach[mac] {
		return now
	}
	var last time.Time
	if w, ok := t.wifi[mac]; ok && w.LastActivity >= 0 {
		last = now.Add(-w.LastActivity)
	}
	if d, ok := t.leaseSeen[mac]; ok {
		if at := now.Add(-d); at.After(last) {
			last = at
		}
	}
	return last
}

// updateLastSeen returns the last activity of each row: the latest of this
// poll's signals and the stored time, clamped to now. With record set it
// also stores it; while the router clock is not set (record false) only this
// poll's signals are used, as stored times cannot be compared with now.
// Must be called with c.st.mu held.
func (c *Collector) updateLastSeen(rows []clientRow, t clientTables, perMAC map[string]Bytes,
	now time.Time, record bool) map[string]time.Time {
	stored := c.st.p.ClientLastSeen
	out := make(map[string]time.Time, len(rows))
	for _, r := range rows {
		last := clientActivity(r.MAC, t, perMAC[r.MAC], now)
		if !record {
			out[r.MAC] = last
			continue
		}
		if u, ok := stored[r.MAC]; ok {
			if at := time.Unix(u, 0).In(now.Location()); at.After(last) {
				last = at
			}
		}
		if last.After(now) {
			last = now
		}
		if !last.IsZero() {
			last = last.Truncate(time.Second)
			stored[r.MAC] = last.Unix()
		}
		out[r.MAC] = last
	}
	return out
}

// pruneLastSeen drops last-seen times older than keepDays or more than a day
// ahead of now (a clock jump) and returns how many. It does nothing while
// the router clock is not set.
func pruneLastSeen(m map[string]int64, now time.Time) int {
	if !clockPlausible(now) {
		return 0
	}
	oldest, newest := now.AddDate(0, 0, -keepDays).Unix(), now.AddDate(0, 0, 1).Unix()
	n := 0
	for mac, u := range m {
		if u < oldest || u > newest {
			delete(m, mac)
			n++
		}
	}
	return n
}

// isActive reports whether last is within activeWindow of now.
func isActive(last, now time.Time) bool {
	return !last.IsZero() && now.Sub(last) <= activeWindow
}

// indexIPv6 maps upper-case MAC to its IPv6 neighbour addresses, without
// failed/incomplete entries, unparsable addresses and duplicates: global
// addresses first, then unique local (fc00::/7), then link-local, each group
// in numeric order.
func indexIPv6(ns []routeros.IPv6Neighbor) map[string][]string {
	byMAC := map[string][]netip.Addr{}
	for _, n := range ns {
		mac := strings.ToUpper(n.MAC)
		if mac == "" || n.Status == "failed" || n.Status == "incomplete" {
			continue
		}
		a, err := netip.ParseAddr(n.Address)
		if err != nil || !a.Is6() || a.Is4In6() || slices.Contains(byMAC[mac], a) {
			continue
		}
		byMAC[mac] = append(byMAC[mac], a)
	}
	rank := func(a netip.Addr) int {
		switch {
		case a.IsLinkLocalUnicast():
			return 2
		case a.IsPrivate(): // fc00::/7
			return 1
		}
		return 0
	}
	out := make(map[string][]string, len(byMAC))
	for mac, as := range byMAC {
		slices.SortFunc(as, func(a, b netip.Addr) int {
			return cmp.Or(cmp.Compare(rank(a), rank(b)), a.Compare(b))
		})
		ss := make([]string, len(as))
		for i, a := range as {
			ss[i] = a.String()
		}
		out[mac] = ss
	}
	return out
}

// leaseName is the lease comment, else its host name.
func leaseName(l routeros.Lease) string {
	if l.Comment != "" {
		return l.Comment
	}
	return l.HostName
}

// updateClientPorts records the current bridge ports as seen today and drops
// entries last seen before cutoff or after latest.
func updateClientPorts(ports map[string]PortSeen, cur map[string]string, today, cutoff, latest string) {
	for mac, p := range cur {
		ports[mac] = PortSeen{Port: p, Day: today}
	}
	pruneClientPorts(ports, cutoff, latest)
}

// pruneClientPorts drops ports last seen before cutoff or after latest
// (future-dated after a clock jump) and returns how many.
func pruneClientPorts(ports map[string]PortSeen, cutoff, latest string) int {
	n := 0
	for mac, p := range ports {
		if p.Day < cutoff || p.Day > latest {
			delete(ports, mac)
			n++
		}
	}
	return n
}

func arpAlive(a routeros.ARPEntry) bool {
	if !a.Complete {
		return false
	}
	switch a.Status {
	case "reachable", "delay", "probe", "stale":
		return true
	}
	return false
}

// pickHost prefers the entry on vlan, else the lowest VID, else the first.
func pickHost(hs []routeros.BridgeHost, vlan int) routeros.BridgeHost {
	best := hs[0]
	for _, h := range hs {
		if vlan != 0 && h.VID == vlan {
			return h
		}
		if h.VID < best.VID {
			best = h
		}
	}
	return best
}

func sortClientRows(rows []clientRow) {
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if (a.Name == "") != (b.Name == "") {
			return a.Name != ""
		}
		if la, lb := strings.ToLower(a.Name), strings.ToLower(b.Name); la != lb {
			return la < lb
		}
		return ipLess(a.IP, b.IP)
	})
}

// ipLess compares IPs numerically; unparsable addresses sort last.
func ipLess(a, b string) bool {
	pa, errA := netip.ParseAddr(a)
	pb, errB := netip.ParseAddr(b)
	switch {
	case errA == nil && errB == nil:
		return pa.Less(pb)
	case errA == nil:
		return true
	case errB == nil:
		return false
	}
	return a < b
}

// connKey identifies a tracked connection. RouterOS reuses .id values, so the
// endpoints are part of the key: a reused id with new endpoints is new.
func connKey(c routeros.Connection) string {
	return c.ID + "|" + c.Src + "|" + c.ReplySrc
}

// attribute turns connection-tracking counters into per-MAC byte deltas from
// the client's point of view (Rx = download). last and next hold the raw
// counters per connKey as {Rx: repl, Tx: orig}. With baseline set nothing is
// credited and only next is built.
func attribute(conns []routeros.Connection, last map[string]Bytes, baseline bool,
	ipToMAC map[string]string) (perMAC map[string]Bytes, next map[string]Bytes) {
	perMAC = map[string]Bytes{}
	next = make(map[string]Bytes, len(conns))
	credit := func(mac string, rx, tx uint64) {
		b := perMAC[mac]
		b.Rx += rx
		b.Tx += tx
		perMAC[mac] = b
	}
	for _, c := range conns {
		k := connKey(c)
		cur := Bytes{Rx: c.ReplBytes, Tx: c.OrigBytes}
		prev, seen := last[k]
		next[k] = cur
		if baseline {
			continue
		}
		if !seen {
			prev = Bytes{}
		}
		dRepl, dOrig := delta(cur.Rx, prev.Rx), delta(cur.Tx, prev.Tx)
		if dRepl == 0 && dOrig == 0 {
			continue
		}
		src, srcOK := ipToMAC[c.Src]
		dst, dstOK := ipToMAC[c.ReplySrc]
		if srcOK {
			credit(src, dRepl, dOrig)
		}
		if dstOK && (!srcOK || dst != src) {
			credit(dst, dOrig, dRepl)
		}
	}
	return perMAC, next
}

// applyClients merges the client tables, credits connection deltas to the
// clients' daily buckets and stores the client views in the snapshot. The
// first fetch after start and the first after a router reboot are baseline
// only. Must be called with c.st.mu held.
func (c *Collector) applyClients(now time.Time, cutoff, latest string, cd routeros.ClientData, bridges []string, record bool) {
	st := c.st
	pruneClientPorts(st.p.ClientPorts, cutoff, latest) // an expired port is not used
	tables := indexClientTables(cd, bridges)
	rows, ports := mergeIndexed(cd, tables, st.p.Settings.WirelessInterfaces, st.p.ClientPorts)
	if record { // no 1970 days while the router clock is not set
		updateClientPorts(st.p.ClientPorts, ports, now.Format(dayFormat), cutoff, latest)
	}
	ipToMAC := make(map[string]string, len(rows))
	for _, r := range rows {
		ipToMAC[r.IP] = r.MAC
	}
	baseline := c.prevClientsTick.IsZero() || c.clientsReboot
	perMAC, next := attribute(cd.Conns, c.lastConns, baseline, ipToMAC)

	today := now.Format(dayFormat)
	if record { // rates only while the router clock is not set
		for mac, b := range perMAC {
			days := st.p.ClientDaily[mac]
			if days == nil {
				days = map[string]Bytes{}
				st.p.ClientDaily[mac] = days
			}
			d := days[today]
			d.Rx += b.Rx
			d.Tx += b.Tx
			days[today] = d
		}
	}
	pruneDaily(st.p.ClientDaily, cutoff, latest)
	// the caps never evict current clients (rows) or current bridge hosts
	current := make(map[string]bool, len(rows)+len(ports))
	for _, r := range rows {
		current[r.MAC] = true
	}
	for mac := range ports {
		current[mac] = true
	}
	isCurrent := func(mac string) bool { return current[mac] }
	capDaily(st.p.ClientDaily, maxClientMACs, isCurrent)
	capPorts(st.p.ClientPorts, maxClientPorts, isCurrent)
	lastSeen := c.updateLastSeen(rows, tables, perMAC, now, record)
	pruneLastSeen(st.p.ClientLastSeen, now)
	capLastSeen(st.p.ClientLastSeen, maxClientMACs, isCurrent)

	var elapsed float64
	if !baseline {
		elapsed = now.Sub(c.prevClientsTick).Seconds()
	}
	views := make([]ClientView, 0, len(rows))
	for _, r := range rows {
		v := ClientView{MAC: r.MAC, Name: r.Name, IP: r.IP, Interface: r.Interface,
			VLAN: r.VLAN, SSID: r.SSID, Wireless: r.Wireless,
			IPv6: r.IPv6, DHCP: r.DHCP, StaticLease: r.StaticLease,
			LastSeen: lastSeen[r.MAC], Active: isActive(lastSeen[r.MAC], now)}
		if b := perMAC[r.MAC]; elapsed > 0 {
			v.RxBps = float64(b.Rx) * bitsPerB / elapsed
			v.TxBps = float64(b.Tx) * bitsPerB / elapsed
		}
		for _, b := range st.p.ClientDaily[r.MAC] {
			v.Rx30d += b.Rx
			v.Tx30d += b.Tx
		}
		views = append(views, v)
	}
	st.snap.Clients = views
	st.snap.ClientsAt = now

	c.lastConns = next
	c.prevClientsTick = now
	c.clientsReboot = false
}
