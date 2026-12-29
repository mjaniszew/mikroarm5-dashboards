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
	// Old marks a lease of a MAC that also has a more current one (a device
	// moved to another network keeps both leases bound until the old one
	// expires). Device-wide signals belong to the current row only.
	Old bool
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

	// per MAC and address (ipKey), to tell several leases of a MAC apart
	arpAliveIP  map[string]bool
	arpReachIP  map[string]bool
	leaseSeenIP map[string]time.Duration
	ipv6Of      map[string][]routeros.IPv6Neighbor // raw neighbours per MAC

	bound    map[string]bool // MAC has a bound DHCP lease
	staticIP map[string]bool // MAC has a static IP set on the router: static lease or static ARP entry
}

// ipKey keys the per-address tables: upper-case MAC and address.
func ipKey(mac, ip string) string { return mac + "|" + ip }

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

		arpAliveIP:  map[string]bool{},
		arpReachIP:  map[string]bool{},
		leaseSeenIP: map[string]time.Duration{},
		ipv6Of:      map[string][]routeros.IPv6Neighbor{},

		bound:    map[string]bool{},
		staticIP: map[string]bool{},
	}
	for _, a := range d.ARP {
		m := strings.ToUpper(a.MAC)
		if m == "" {
			continue
		}
		if a.Status == "reachable" {
			t.arpReach[m] = true
			t.arpReachIP[ipKey(m, a.Address)] = true
		}
		if arpAlive(a) {
			t.arpAliveIP[ipKey(m, a.Address)] = true
		}
		if a.Static {
			t.staticIP[m] = true
		}
	}
	for _, n := range d.IPv6 {
		m := strings.ToUpper(n.MAC)
		if m == "" {
			continue
		}
		if n.Status == "reachable" {
			t.ipv6Reach[m] = true
		}
		t.ipv6Of[m] = append(t.ipv6Of[m], n)
	}
	for _, b := range bridges {
		t.bridges[b] = true
	}
	for _, l := range d.Leases {
		m := strings.ToUpper(l.MAC)
		if prev, ok := t.names[m]; !ok || (prev.Status != "bound" && l.Status == "bound") {
			t.names[m] = l
		}
		if l.Status == "bound" && l.Address != "" {
			t.bound[m] = true
		}
		if !l.Dynamic {
			t.staticIP[m] = true
		}
		if prev, ok := t.leaseSeen[m]; l.LastSeen >= 0 && (!ok || l.LastSeen < prev) {
			t.leaseSeen[m] = l.LastSeen
		}
		if k := ipKey(m, l.Address); l.Status == "bound" && l.LastSeen >= 0 {
			if prev, ok := t.leaseSeenIP[k]; !ok || l.LastSeen < prev {
				t.leaseSeenIP[k] = l.LastSeen
			}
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
// primary source, one row per lease: a MAC with several bound leases (moved
// to another network, the old lease not expired yet) gets several rows, all
// but the current one (see currentLeases) marked Old; alive ARP entries add static-IP clients that are on a bridge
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
	leaseRow := map[string]bool{} // ipKey of the leases with a row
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
		if !r.Old {
			vlanOf[r.MAC] = r.VLAN
		}
		rows = append(rows, r)
	}

	for _, l := range d.Leases {
		if l.Status == "bound" && l.Address != "" {
			leaseIP[l.Address] = true
		}
	}
	current, multi := currentLeases(d.Leases, t)
	rowIface := map[int]string{} // row index -> DHCP server interface, MACs with several rows only
	for _, l := range d.Leases {
		mac := strings.ToUpper(l.MAC)
		k := ipKey(mac, l.Address)
		if l.Status != "bound" || l.Address == "" || mac == "" || leaseRow[k] {
			continue
		}
		leaseRow[k] = true
		if multi[mac] {
			rowIface[len(rows)] = t.servers[l.Server]
		}
		add(clientRow{MAC: mac, IP: l.Address, Name: leaseName(l), VLAN: t.vlans[t.servers[l.Server]],
			DHCP: true, StaticLease: !l.Dynamic, Old: d.Leases[current[mac]].Address != l.Address})
	}
	splitIPv6(rows, rowIface, t)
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

// currentLeases returns, per MAC, the index in leases of its current bound
// lease: the one whose address has a live ARP entry, else the most recent
// known last-seen, else the first. multi marks MACs with bound leases on
// more than one address.
func currentLeases(leases []routeros.Lease, t clientTables) (current map[string]int, multi map[string]bool) {
	current, multi = map[string]int{}, map[string]bool{}
	better := func(a, b routeros.Lease, mac string) bool { // a more current than b
		aa, ba := t.arpAliveIP[ipKey(mac, a.Address)], t.arpAliveIP[ipKey(mac, b.Address)]
		if aa != ba {
			return aa
		}
		if (a.LastSeen >= 0) != (b.LastSeen >= 0) {
			return a.LastSeen >= 0
		}
		return a.LastSeen < b.LastSeen
	}
	for i, l := range leases {
		mac := strings.ToUpper(l.MAC)
		if l.Status != "bound" || l.Address == "" || mac == "" {
			continue
		}
		j, ok := current[mac]
		if !ok {
			current[mac] = i
			continue
		}
		if leases[j].Address != l.Address {
			multi[mac] = true
		}
		if better(l, leases[j], mac) {
			current[mac] = i
		}
	}
	return current, multi
}

// splitIPv6 gives each row of a MAC with several leases (rowIface: row index
// -> DHCP server interface) the IPv6 neighbours on its server interface; the
// current row also gets those on interfaces of no old row.
func splitIPv6(rows []clientRow, rowIface map[int]string, t clientTables) {
	oldIface := map[string]map[string]bool{} // MAC -> interfaces of its old rows
	for i, ifc := range rowIface {
		if rows[i].Old {
			if oldIface[rows[i].MAC] == nil {
				oldIface[rows[i].MAC] = map[string]bool{}
			}
			oldIface[rows[i].MAC][ifc] = true
		}
	}
	for i, ifc := range rowIface {
		r := &rows[i]
		var ns []routeros.IPv6Neighbor
		for _, n := range t.ipv6Of[r.MAC] {
			if n.Interface == ifc || (!r.Old && !oldIface[r.MAC][n.Interface]) {
				ns = append(ns, n)
			}
		}
		r.IPv6 = indexIPv6(ns)[r.MAC]
	}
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

// oldLeaseActivity is clientActivity for an Old row: only signals of its own
// address count, traffic (ipTraffic) and a reachable ARP entry now, else its
// lease last-seen.
func oldLeaseActivity(r clientRow, t clientTables, ipTraffic Bytes, now time.Time) time.Time {
	k := ipKey(r.MAC, r.IP)
	if ipTraffic.Rx > 0 || ipTraffic.Tx > 0 || t.arpReachIP[k] {
		return now
	}
	if d, ok := t.leaseSeenIP[k]; ok {
		return now.Add(-d)
	}
	return time.Time{}
}

// updateLastSeen returns the last activity of each row (by index): the
// latest of this poll's signals and the stored time, clamped to now. With
// record set it also stores it; while the router clock is not set (record
// false) only this poll's signals are used, as stored times cannot be
// compared with now. Old rows use only their own address (oldLeaseActivity)
// and are not stored: the stored time is the device's, on its current row.
// Must be called with c.st.mu held.
func (c *Collector) updateLastSeen(rows []clientRow, t clientTables, perMAC, perIP map[string]Bytes,
	now time.Time, record bool) []time.Time {
	stored := c.st.p.ClientLastSeen
	out := make([]time.Time, len(rows))
	for i, r := range rows {
		if r.Old {
			last := oldLeaseActivity(r, t, perIP[r.IP], now)
			if record && !last.IsZero() {
				last = last.Truncate(time.Second)
			}
			out[i] = last
			continue
		}
		last := clientActivity(r.MAC, t, perMAC[r.MAC], now)
		if !record {
			out[i] = last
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
		out[i] = last
	}
	return out
}

// goneAfter is how long a client without any DHCP lease must have been
// inactive to be gone: not listed, and its per-client data deleted.
const goneAfter = 24 * time.Hour

// isHidden reports whether mac is not listed and its per-client data is
// deleted, given its last activity (zero: never seen). A static IP set on
// the router (static lease or static ARP entry) always keeps it. Otherwise
// it is hidden when it is gone: no DHCP lease in any state and last active
// more than goneAfter ago; or never seen: no bound lease and no activity.
func isHidden(mac string, last time.Time, t clientTables, now time.Time) bool {
	if t.staticIP[mac] {
		return false
	}
	if last.IsZero() {
		return !t.bound[mac]
	}
	_, hasLease := t.names[mac]
	return !hasLease && now.Sub(last) > goneAfter
}

// dropHidden removes the rows of hidden clients (see isHidden), keeping
// lastSeen aligned with rows.
func dropHidden(rows []clientRow, lastSeen []time.Time, t clientTables, now time.Time) ([]clientRow, []time.Time) {
	keptRows, keptSeen := rows[:0], lastSeen[:0]
	for i, r := range rows {
		if !isHidden(r.MAC, lastSeen[i], t, now) {
			keptRows, keptSeen = append(keptRows, r), append(keptSeen, lastSeen[i])
		}
	}
	return keptRows, keptSeen
}

// forgetHidden deletes the 30-day traffic, remembered port and traffic
// history of every hidden client (see isHidden; last activity from
// clientLastSeen), listed or not: they are used only by the Clients page.
// Must run after this poll's last seen times are stored. The last seen time
// itself is kept (pruned after 30 days) so a leftover ARP entry does not
// list a gone client again as never seen. Returns how many MACs had data
// deleted.
func forgetHidden(p *Persisted, t clientTables, now time.Time) int {
	n := 0
	forget := func(mac string) {
		var last time.Time
		if u, ok := p.ClientLastSeen[mac]; ok {
			last = time.Unix(u, 0)
		}
		if isHidden(mac, last, t, now) {
			delete(p.ClientDaily, mac)
			delete(p.ClientPorts, mac)
			if p.ClientHistory != nil {
				delete(p.ClientHistory.MACs, mac)
			}
			n++
		}
	}
	for mac := range p.ClientDaily {
		forget(mac)
	}
	for mac := range p.ClientPorts {
		forget(mac)
	}
	if p.ClientHistory != nil {
		for mac := range p.ClientHistory.MACs {
			forget(mac)
		}
	}
	return n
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

// arpAlive reports whether an ARP entry shows a connected client: a static
// entry set on the router, or a complete one in a live state.
func arpAlive(a routeros.ARPEntry) bool {
	if a.Static {
		return true
	}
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
	var ipToIP map[string]string // only when a MAC has several rows (Old ones)
	multi := map[string]bool{}
	for _, r := range rows {
		ipToMAC[r.IP] = r.MAC
		if r.Old {
			multi[r.MAC] = true
			ipToIP = map[string]string{}
		}
	}
	baseline := c.prevClientsTick.IsZero() || c.clientsReboot
	perMAC, next := attribute(cd.Conns, c.lastConns, baseline, ipToMAC)
	var elapsed float64
	if !baseline {
		elapsed = now.Sub(c.prevClientsTick).Seconds()
	}
	// live rates of MACs with several rows are per address, so the device's
	// traffic is not shown on each of its rows
	var perIP map[string]Bytes
	if ipToIP != nil {
		for _, r := range rows {
			if multi[r.MAC] {
				ipToIP[r.IP] = r.IP
			}
		}
		perIP, _ = attribute(cd.Conns, c.lastConns, baseline, ipToIP)
	}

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
	ch := st.p.ClientHistory
	if record { // baseline: elapsed 0, nothing recorded
		ch.Add(now, perMAC, elapsed)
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
	lastSeen := c.updateLastSeen(rows, tables, perMAC, perIP, now, record)
	if record { // gone needs a stored last seen comparable with now
		rows, lastSeen = dropHidden(rows, lastSeen, tables, now)
		forgetHidden(&st.p, tables, now)
	}
	pruneLastSeen(st.p.ClientLastSeen, now)
	capLastSeen(st.p.ClientLastSeen, maxClientMACs, isCurrent)
	capClientHist(ch, maxClientHistMACs, isCurrent)

	views := make([]ClientView, 0, len(rows))
	for i, r := range rows {
		v := ClientView{MAC: r.MAC, Name: r.Name, IP: r.IP, Interface: r.Interface,
			VLAN: r.VLAN, SSID: r.SSID, Wireless: r.Wireless,
			IPv6: r.IPv6, DHCP: r.DHCP, StaticLease: r.StaticLease,
			LastSeen: lastSeen[i], Active: isActive(lastSeen[i], now), Old: r.Old}
		b := perMAC[r.MAC]
		if multi[r.MAC] {
			b = perIP[r.IP]
		}
		if elapsed > 0 {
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
