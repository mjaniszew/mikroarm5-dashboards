package stats

import (
	"net/netip"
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
}

// clientTables indexes the router tables by upper-case MAC.
type clientTables struct {
	leases map[string][]routeros.Lease
	arp    map[string][]routeros.ARPEntry
	hosts  map[string][]routeros.BridgeHost
	wifi   map[string]routeros.WifiReg
	vlans  map[string]int
	order  []string // MACs in first-seen order
}

func indexClientTables(d routeros.ClientData) clientTables {
	t := clientTables{
		leases: map[string][]routeros.Lease{},
		arp:    map[string][]routeros.ARPEntry{},
		hosts:  map[string][]routeros.BridgeHost{},
		wifi:   map[string]routeros.WifiReg{},
		vlans:  make(map[string]int, len(d.VLANs)),
	}
	seen := map[string]bool{}
	add := func(mac string) string {
		mac = strings.ToUpper(mac)
		if mac != "" && !seen[mac] {
			seen[mac] = true
			t.order = append(t.order, mac)
		}
		return mac
	}
	for _, l := range d.Leases {
		m := add(l.MAC)
		t.leases[m] = append(t.leases[m], l)
	}
	for _, a := range d.ARP {
		m := add(a.MAC)
		t.arp[m] = append(t.arp[m], a)
	}
	for _, h := range d.Hosts {
		if h.Local {
			continue
		}
		m := add(h.MAC)
		t.hosts[m] = append(t.hosts[m], h)
	}
	for _, w := range d.Wifi {
		m := add(w.MAC)
		if _, ok := t.wifi[m]; !ok {
			t.wifi[m] = w
		}
	}
	for _, v := range d.VLANs {
		t.vlans[v.Name] = v.ID
	}
	return t
}

// mergeClients joins the router tables by MAC into connected-client rows.
// Named rows come first (by name, case-insensitive), then unnamed rows by IP.
func mergeClients(d routeros.ClientData, wireless []string) []clientRow {
	t := indexClientTables(d)
	isAP := make(map[string]bool, len(wireless))
	for _, n := range wireless {
		isAP[n] = true
	}
	rows := []clientRow{}
	for _, mac := range t.order {
		if r, ok := t.row(mac); ok {
			r.Wireless = r.Wireless || isAP[r.Interface]
			rows = append(rows, r)
		}
	}
	sortClientRows(rows)
	return rows
}

// row builds the row for mac, reporting false when it is not connected.
func (t clientTables) row(mac string) (clientRow, bool) {
	lease, haveLease := pickLease(t.leases[mac])
	ip := ""
	if haveLease && lease.Status == "bound" {
		ip = lease.Address
	}
	arp, haveARP := pickARP(t.arp[mac], ip)
	if ip == "" && haveARP {
		ip = arp.Address
	}
	if ip == "" {
		return clientRow{}, false
	}
	wifi, onWifi := t.wifi[mac]
	hosts := t.hosts[mac]
	if len(hosts) == 0 && !onWifi && !(haveLease && haveARP && arpAlive(arp)) {
		return clientRow{}, false
	}

	r := clientRow{MAC: mac, IP: ip, Name: lease.Comment}
	if r.Name == "" {
		r.Name = lease.HostName
	}
	if haveARP {
		r.VLAN = t.vlans[arp.Interface]
	}
	switch {
	case onWifi:
		r.Interface, r.SSID, r.Wireless = wifi.Interface, wifi.SSID, true
	case len(hosts) > 0:
		r.Interface = pickHost(hosts, r.VLAN).Port
	case haveARP:
		r.Interface = arp.Interface
	}
	return r, true
}

// pickLease prefers a bound lease, else the first one.
func pickLease(ls []routeros.Lease) (routeros.Lease, bool) {
	for _, l := range ls {
		if l.Status == "bound" {
			return l, true
		}
	}
	if len(ls) == 0 {
		return routeros.Lease{}, false
	}
	return ls[0], true
}

// pickARP prefers the entry for ip, else the first one.
func pickARP(as []routeros.ARPEntry, ip string) (routeros.ARPEntry, bool) {
	for _, a := range as {
		if ip != "" && a.Address == ip {
			return a, true
		}
	}
	if len(as) == 0 {
		return routeros.ARPEntry{}, false
	}
	return as[0], true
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
func (c *Collector) applyClients(now time.Time, cutoff string, cd routeros.ClientData) {
	st := c.st
	rows := mergeClients(cd, st.p.Settings.WirelessInterfaces)
	ipToMAC := make(map[string]string, len(rows))
	for _, r := range rows {
		ipToMAC[r.IP] = r.MAC
	}
	baseline := c.prevClientsTick.IsZero() || c.clientsReboot
	perMAC, next := attribute(cd.Conns, c.lastConns, baseline, ipToMAC)

	today := now.Format(dayFormat)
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
	pruneDaily(st.p.ClientDaily, cutoff)

	var elapsed float64
	if !baseline {
		elapsed = now.Sub(c.prevClientsTick).Seconds()
	}
	views := make([]ClientView, 0, len(rows))
	for _, r := range rows {
		v := ClientView{MAC: r.MAC, Name: r.Name, IP: r.IP, Interface: r.Interface,
			VLAN: r.VLAN, SSID: r.SSID, Wireless: r.Wireless}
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
