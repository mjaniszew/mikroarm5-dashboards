// Package routeros is a minimal read-only client for the RouterOS v7 REST API.
package routeros

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrUnauthorized is returned when the router rejects the credentials.
var ErrUnauthorized = errors.New("routeros: unauthorized")

// Resource holds /system/resource data.
type Resource struct {
	CPULoad  int
	CPUCount int
	FreeMem  uint64
	TotalMem uint64
	FreeHDD  uint64
	TotalHDD uint64
	Uptime   time.Duration
	Version  string
	Board    string
	Arch     string
}

// Health holds /system/health data.
type Health struct {
	TemperatureC *float64 // nil when the device has no temperature sensor
}

// Interface holds /interface data. LastLinkUp and LastLinkDown are the raw
// router-local timestamps (see ParseTime); empty when never seen.
type Interface struct {
	Name         string
	Type         string
	Running      bool
	Disabled     bool
	RxBytes      uint64
	TxBytes      uint64
	LinkDowns    uint64
	LastLinkUp   string
	LastLinkDown string
}

// Route is one IPv4 default route (/ip/route dst-address=0.0.0.0/0).
// Inactive is true e.g. when check-gateway fails. Missing flags are false.
type Route struct {
	ID, Gateway, ImmediateGW, VRFInterface, RoutingTable string
	Active, Inactive, Disabled                           bool
}

// DHCPClient is one /ip/dhcp-client row. Status is the raw RouterOS value
// (e.g. "bound", "searching...").
type DHCPClient struct {
	Interface, Status string
	Disabled          bool
}

// WANData is the raw material for the WAN status view.
type WANData struct {
	Routes      []Route
	DHCPClients []DHCPClient
}

// GraphingRule is one /tool/graphing/interface row. Interface is a name or "all".
type GraphingRule struct {
	Interface string
	Disabled  bool
}

// Physical reports whether the interface is a physical port.
func (i Interface) Physical() bool {
	switch i.Type {
	case "ether", "wlan", "wifi", "lte":
		return true
	}
	return false
}

// HTTPError is returned for a non-200 response other than 401/403.
type HTTPError struct {
	Path   string
	Status int
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("routeros: GET %s: HTTP %d", e.Path, e.Status)
}

// Unknown marks a duration the router did not report: absent, "never" or
// unparsable.
const Unknown time.Duration = -1

// Lease is one /ip/dhcp-server/lease row. MAC, Address and Server prefer the
// active-* fields. MAC is upper case. Server is the DHCP server name.
type Lease struct {
	MAC, Address, HostName, Comment, Status, Server string
	Dynamic                                         bool          // false for a static lease (reservation)
	LastSeen                                        time.Duration // since the last DHCP message, or Unknown
}

// DHCPServer is one /ip/dhcp-server row: the server name and the interface
// it serves.
type DHCPServer struct{ Name, Interface string }

// ARPEntry is one /ip/arp row. Interface is the L3 interface.
type ARPEntry struct {
	MAC, Address, Interface, Status string
	Complete                        bool
	Static                          bool // set on the router (dynamic=false)
}

// BridgeHost is one /interface/bridge/host row.
type BridgeHost struct {
	MAC, Port string // Port = on-interface, falling back to interface
	VID       int    // 0 when absent
	Local     bool
}

// VLAN is one /interface/vlan row.
type VLAN struct {
	Name string
	ID   int
}

// WifiReg is one /interface/wifi/registration-table row.
type WifiReg struct {
	MAC, Interface, SSID string
	LastActivity         time.Duration // since the last frame from the client, or Unknown
}

// IPv6Neighbor is one /ipv6/neighbor row. MAC is upper case.
type IPv6Neighbor struct{ MAC, Address, Interface, Status string }

// Connection is one /ip/firewall/connection row.
type Connection struct {
	ID, Src, ReplySrc    string // IPs without port
	OrigBytes, ReplBytes uint64
}

// ClientData is the raw material for the connected-clients view.
type ClientData struct {
	Leases      []Lease
	DHCPServers []DHCPServer
	ARP         []ARPEntry
	Hosts       []BridgeHost
	VLANs       []VLAN
	Wifi        []WifiReg
	IPv6        []IPv6Neighbor
	Conns       []Connection
}

// Client reads data from a router.
type Client interface {
	Resource(ctx context.Context) (Resource, error)
	Health(ctx context.Context) (Health, error)
	Interfaces(ctx context.Context) ([]Interface, error)
	GraphingInterfaces(ctx context.Context) ([]GraphingRule, error)
	Identity(ctx context.Context) (string, error)
	Clients(ctx context.Context) (ClientData, error)
	WAN(ctx context.Context) (WANData, error)
	// Clock returns the router's current UTC offset as a fixed zone.
	Clock(ctx context.Context) (*time.Location, error)
}

// LogEntry is one /log row (memory buffer), in router order: oldest first.
// Time is the raw RouterOS timestamp, Topics the comma-split topics.
type LogEntry struct {
	ID, Time, Message string
	Topics            []string
}

// LogReader reads the router's system log. It is separate from Client
// because logs are fetched on demand by the web UI, not by the collector.
type LogReader interface {
	Logs(ctx context.Context) ([]LogEntry, error)
}
