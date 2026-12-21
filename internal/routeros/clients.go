package routeros

import (
	"context"
	"errors"
	"strings"
	"time"
)

const (
	pathLeases = "/ip/dhcp-server/lease?.proplist=mac-address,active-mac-address,address,active-address,host-name,comment,status,server,active-server,disabled,dynamic,last-seen"
	pathDHCP   = "/ip/dhcp-server?.proplist=name,interface"
	pathARP    = "/ip/arp?.proplist=address,mac-address,interface,status,complete,dynamic,invalid,disabled"
	pathHosts  = "/interface/bridge/host?.proplist=mac-address,on-interface,interface,vid,local,invalid,disabled"
	pathVLANs  = "/interface/vlan?.proplist=name,vlan-id"
	pathWifi   = "/interface/wifi/registration-table?.proplist=mac-address,interface,ssid,last-activity"
	pathIPv6   = "/ipv6/neighbor?.proplist=address,mac-address,interface,status,invalid,disabled"
	pathConns  = "/ip/firewall/connection?.proplist=.id,src-address,reply-src-address,orig-bytes,repl-bytes"
)

// Clients implements Client. A 4xx (other than 401/403) from the Wi-Fi
// registration table (e.g. the wifi package is missing) or the IPv6 neighbor
// table yields an empty list; any other error fails the whole call.
func (c *HTTPClient) Clients(ctx context.Context) (ClientData, error) {
	var d ClientData
	var leases, servers, arp, hosts, vlans, wifi, ipv6, conns []map[string]string
	for _, g := range []struct {
		path string
		dst  *[]map[string]string
	}{{pathLeases, &leases}, {pathDHCP, &servers}, {pathARP, &arp}, {pathHosts, &hosts}, {pathVLANs, &vlans}, {pathConns, &conns}} {
		if err := c.get(ctx, g.path, g.dst); err != nil {
			return ClientData{}, err
		}
	}
	for _, g := range []struct {
		path string
		dst  *[]map[string]string
	}{{pathWifi, &wifi}, {pathIPv6, &ipv6}} {
		if err := c.getOptional(ctx, g.path, g.dst); err != nil {
			return ClientData{}, err
		}
	}

	d.Leases = make([]Lease, 0, len(leases))
	for _, m := range leases {
		if m["disabled"] == "true" {
			continue
		}
		d.Leases = append(d.Leases, Lease{
			MAC:      normMAC(firstNonEmpty(m["active-mac-address"], m["mac-address"])),
			Address:  firstNonEmpty(m["active-address"], m["address"]),
			HostName: m["host-name"], Comment: m["comment"], Status: m["status"],
			Server:  firstNonEmpty(m["active-server"], m["server"]),
			Dynamic: m["dynamic"] == "true", LastSeen: optDuration(m["last-seen"]),
		})
	}
	d.DHCPServers = make([]DHCPServer, 0, len(servers))
	for _, m := range servers {
		d.DHCPServers = append(d.DHCPServers, DHCPServer{Name: m["name"], Interface: m["interface"]})
	}
	d.ARP = make([]ARPEntry, 0, len(arp))
	for _, m := range arp {
		if skipRow(m) {
			continue
		}
		d.ARP = append(d.ARP, ARPEntry{
			MAC: normMAC(m["mac-address"]), Address: m["address"], Interface: m["interface"],
			Status: m["status"], Complete: m["complete"] == "true", Static: m["dynamic"] == "false",
		})
	}
	d.Hosts = make([]BridgeHost, 0, len(hosts))
	for _, m := range hosts {
		if skipRow(m) {
			continue
		}
		vid, err := parseUint(m, "vid")
		if err != nil {
			return ClientData{}, err
		}
		d.Hosts = append(d.Hosts, BridgeHost{
			MAC: normMAC(m["mac-address"]), Port: firstNonEmpty(m["on-interface"], m["interface"]),
			VID: int(vid), Local: m["local"] == "true",
		})
	}
	d.VLANs = make([]VLAN, 0, len(vlans))
	for _, m := range vlans {
		id, err := parseUint(m, "vlan-id")
		if err != nil {
			return ClientData{}, err
		}
		d.VLANs = append(d.VLANs, VLAN{Name: m["name"], ID: int(id)})
	}
	d.Wifi = make([]WifiReg, 0, len(wifi))
	for _, m := range wifi {
		d.Wifi = append(d.Wifi, WifiReg{MAC: normMAC(m["mac-address"]), Interface: m["interface"], SSID: m["ssid"],
			LastActivity: optDuration(m["last-activity"])})
	}
	d.IPv6 = make([]IPv6Neighbor, 0, len(ipv6))
	for _, m := range ipv6 {
		if skipRow(m) {
			continue
		}
		d.IPv6 = append(d.IPv6, IPv6Neighbor{MAC: normMAC(m["mac-address"]), Address: m["address"],
			Interface: m["interface"], Status: m["status"]})
	}
	d.Conns = make([]Connection, 0, len(conns))
	for _, m := range conns {
		orig, err := parseUint(m, "orig-bytes")
		if err != nil {
			return ClientData{}, err
		}
		repl, err := parseUint(m, "repl-bytes")
		if err != nil {
			return ClientData{}, err
		}
		d.Conns = append(d.Conns, Connection{
			ID: m[".id"], Src: stripPort(m["src-address"]), ReplySrc: stripPort(m["reply-src-address"]),
			OrigBytes: orig, ReplBytes: repl,
		})
	}
	return d, nil
}

// getOptional is get for a table that may be missing: a 4xx other than
// 401/403 (which get turns into ErrUnauthorized) leaves *dst nil.
func (c *HTTPClient) getOptional(ctx context.Context, path string, dst *[]map[string]string) error {
	err := c.get(ctx, path, dst)
	var he *HTTPError
	if err != nil && errors.As(err, &he) && he.Status >= 400 && he.Status < 500 {
		*dst = nil
		return nil
	}
	return err
}

// optDuration parses an optional RouterOS duration. "", "never" and bad
// values yield Unknown, so one odd row never fails the whole poll.
func optDuration(s string) time.Duration {
	if s == "" || s == "never" {
		return Unknown
	}
	d, err := parseUptime(s)
	if err != nil {
		return Unknown
	}
	return d
}

func skipRow(m map[string]string) bool { return m["invalid"] == "true" || m["disabled"] == "true" }

func normMAC(s string) string { return strings.ToUpper(s) }

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// stripPort removes ":port" from an IPv4 "ip:port" address. Strings with no
// colon or several colons (IPv6) are returned unchanged.
func stripPort(s string) string {
	if strings.Count(s, ":") != 1 {
		return s
	}
	return s[:strings.IndexByte(s, ':')]
}
