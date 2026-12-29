// Package stats keeps router statistics in memory and persists them.
package stats

import (
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros"
)

// Bytes is a pair of receive/transmit byte counts.
type Bytes struct {
	Rx uint64 `json:"rx"`
	Tx uint64 `json:"tx"`
}

// Settings are user-editable settings.
type Settings struct {
	WANInterfaces      []string `json:"wanInterfaces"`
	WirelessInterfaces []string `json:"wirelessInterfaces,omitempty"`
}

func (s Settings) clone() Settings {
	return Settings{
		WANInterfaces:      copyStrings(s.WANInterfaces),
		WirelessInterfaces: copyStrings(s.WirelessInterfaces),
	}
}

// SettingsInput carries raw comma separated lists; nil leaves a field unchanged.
type SettingsInput struct{ WAN, Wireless *string }

// Persisted is the data saved to the data volume.
type Persisted struct {
	Version      int                         `json:"version"`
	Settings     Settings                    `json:"settings"`
	Daily        map[string]map[string]Bytes `json:"daily"`        // iface -> "2006-01-02" -> bytes
	LastCounters map[string]Bytes            `json:"lastCounters"` // raw counters seen at last poll

	// ClientDaily is per-client traffic: MAC -> "2006-01-02" -> bytes, from
	// the client's point of view (Rx = download to the client).
	ClientDaily map[string]map[string]Bytes `json:"clientDaily,omitempty"`

	// ClientPorts is the last bridge port seen per client MAC. It keeps the
	// interface of an idle client whose bridge host entry has aged out.
	ClientPorts map[string]PortSeen `json:"clientPorts,omitempty"`

	// ClientLastSeen is the last time (unix seconds) each client MAC showed
	// activity, so Last seen on the clients page survives restarts.
	ClientLastSeen map[string]int64 `json:"clientLastSeen,omitempty"`

	// LastUptimeSeconds is the router uptime at the last poll and CountersAt
	// the time LastCounters was recorded; together they let a restarted
	// process detect that the router rebooted while it was down.
	LastUptimeSeconds int64     `json:"lastUptimeSeconds,omitempty"`
	CountersAt        time.Time `json:"countersAt,omitempty"`

	// ResourceHistory is the CPU/memory/disk history of the System page.
	ResourceHistory *History `json:"resourceHistory,omitempty"`

	// TrafficHistory is the per-interface traffic history of the Network page.
	TrafficHistory *TrafficHistory `json:"trafficHistory,omitempty"`

	// ClientHistory is the per-client 2 h traffic history of the client
	// stats page. Never nil after NewState or Import (applyClients relies
	// on it).
	ClientHistory *ClientHistory `json:"clientHistory,omitempty"`

	// WANStatus is the online/offline history per configured WAN interface.
	WANStatus map[string]WANTrack `json:"wanStatus,omitempty"`
}

// PortSeen is a bridge port and the day ("2006-01-02") it was last seen.
type PortSeen struct {
	Port string `json:"port"`
	Day  string `json:"day"`
}

// IfaceView is one row of the network page.
type IfaceView struct {
	Name     string
	Type     string
	Running  bool
	Physical bool
	RxBps    float64 // bits per second
	TxBps    float64
	Rx30d    uint64
	Tx30d    uint64
}

// WANView aggregates the user-defined WAN interfaces.
type WANView struct {
	RxBps      float64
	TxBps      float64
	Interfaces []string        // matched names
	Unknown    []string        // configured names not present on the router
	Status     []WANStatusView // one per configured name, in setting order
}

// WAN status states.
const (
	WANOnline  = "online"
	WANOffline = "offline"
	WANUnknown = "unknown"
)

// ReasonNotFound is the reason of a configured WAN name not on the router.
const ReasonNotFound = "not found"

// WANStatusView is the online/offline state of one configured WAN interface.
type WANStatusView struct {
	Name, State, Reason     string // State is WANOnline, WANOffline or WANUnknown
	Since, LastDown, LastUp time.Time
	Outages                 int
}

// ClientView is one row of the clients page. Rx is download to the client.
type ClientView struct {
	MAC, Name, IP, Interface string
	VLAN                     int // 0 = none
	SSID                     string
	Wireless                 bool
	RxBps, TxBps             float64 // bits per second
	Rx30d, Tx30d             uint64
	IPv6                     []string  // best first; nil = none
	DHCP                     bool      // bound DHCP lease; false = static IP
	StaticLease              bool      // DHCP from a static lease (reservation)
	Active                   bool      // activity within the last 60 s
	LastSeen                 time.Time // last activity; zero = unknown
	Old                      bool      // older lease of a device with several; the device-wide data belongs to its current row
}

// Snapshot is the latest view of the router state.
type Snapshot struct {
	Identity     string
	Resource     routeros.Resource
	TemperatureC *float64
	TotalRxBps   float64  // physical interfaces only
	TotalTxBps   float64  // physical interfaces only
	WAN          *WANView // nil when WAN list is empty
	Interfaces   []IfaceView
	UpdatedAt    time.Time
	Stale        bool
	LastError    string

	Clients      []ClientView
	ClientsError string    // last clients fetch error; Clients is then the previous list
	ClientsAt    time.Time // time Clients was built
}

// State is the mutex-guarded in-memory state.
type State struct {
	mu   sync.Mutex
	p    Persisted
	snap Snapshot
	seen []string // interface names seen at last successful poll
}

// NewState returns an empty state.
func NewState() *State {
	s := &State{}
	s.p = emptyPersisted()
	return s
}

func emptyPersisted() Persisted {
	return Persisted{
		Version:      1,
		Daily:        map[string]map[string]Bytes{},
		LastCounters: map[string]Bytes{},
		ClientDaily:  map[string]map[string]Bytes{},
		ClientPorts:  map[string]PortSeen{},
		WANStatus:    map[string]WANTrack{},

		ClientLastSeen:  map[string]int64{},
		ResourceHistory: NewHistory(),
		TrafficHistory:  NewTrafficHistory(),
		ClientHistory:   NewClientHistory(),
	}
}

func copyStrings(in []string) []string {
	if in == nil {
		return nil
	}
	return append([]string{}, in...)
}

// Snapshot returns a copy of the latest snapshot.
func (s *State) Snapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return copySnapshot(s.snap)
}

func copySnapshot(in Snapshot) Snapshot {
	out := in
	if in.TemperatureC != nil {
		t := *in.TemperatureC
		out.TemperatureC = &t
	}
	if in.WAN != nil {
		w := *in.WAN
		w.Interfaces = copyStrings(in.WAN.Interfaces)
		w.Unknown = copyStrings(in.WAN.Unknown)
		if in.WAN.Status != nil {
			w.Status = append([]WANStatusView{}, in.WAN.Status...)
		}
		out.WAN = &w
	}
	if in.Interfaces != nil {
		out.Interfaces = append([]IfaceView{}, in.Interfaces...)
	}
	if in.Clients != nil {
		out.Clients = append([]ClientView{}, in.Clients...)
	}
	return out
}

// Settings returns a copy of the current settings.
func (s *State) Settings() Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.p.Settings.clone()
}

// SetSettings stores the lists present in in and returns the normalised
// settings plus the WAN and wireless names not present in the last seen
// interfaces.
func (s *State) SetSettings(in SettingsInput) (set Settings, unknownWAN, unknownWireless []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if in.WAN != nil {
		s.p.Settings.WANInterfaces = parseList(*in.WAN)
	}
	if in.Wireless != nil {
		s.p.Settings.WirelessInterfaces = parseList(*in.Wireless)
	}
	return s.p.Settings.clone(),
		unknownNames(s.p.Settings.WANInterfaces, s.seen),
		unknownNames(s.p.Settings.WirelessInterfaces, s.seen)
}

// UnknownWireless returns configured wireless names not present in the last
// seen interfaces.
func (s *State) UnknownWireless() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return unknownNames(s.p.Settings.WirelessInterfaces, s.seen)
}

// parseList splits a comma separated list, trimming blanks and duplicates.
func parseList(raw string) []string {
	var names []string
	dup := map[string]bool{}
	for _, part := range strings.Split(raw, ",") {
		n := strings.TrimSpace(part)
		if n == "" || dup[n] {
			continue
		}
		dup[n] = true
		names = append(names, n)
	}
	return names
}

func unknownNames(names, seen []string) []string {
	have := map[string]bool{}
	for _, n := range seen {
		have[n] = true
	}
	var unknown []string
	for _, n := range names {
		if !have[n] {
			unknown = append(unknown, n)
		}
	}
	return unknown
}

// Export returns a deep copy of the persisted data.
func (s *State) Export() Persisted {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := Persisted{
		Version:      s.p.Version,
		Settings:     s.p.Settings.clone(),
		Daily:        copyDaily(s.p.Daily),
		LastCounters: make(map[string]Bytes, len(s.p.LastCounters)),
		ClientDaily:  copyDaily(s.p.ClientDaily),
		ClientPorts:  copyPorts(s.p.ClientPorts),
		WANStatus:    maps.Clone(s.p.WANStatus),

		ClientLastSeen: copyLastSeen(s.p.ClientLastSeen),

		LastUptimeSeconds: s.p.LastUptimeSeconds,
		CountersAt:        s.p.CountersAt,
		ResourceHistory:   s.p.ResourceHistory.clone(),
		TrafficHistory:    s.p.TrafficHistory.clone(),
		ClientHistory:     s.p.ClientHistory.clone(),
	}
	for k, b := range s.p.LastCounters {
		out.LastCounters[k] = b
	}
	return out
}

// copyLastSeen copies m; the result is never nil.
func copyLastSeen(m map[string]int64) map[string]int64 {
	out := make(map[string]int64, len(m))
	maps.Copy(out, m)
	return out
}

func copyPorts(in map[string]PortSeen) map[string]PortSeen {
	out := make(map[string]PortSeen, len(in))
	for k, p := range in {
		out[k] = p
	}
	return out
}

func copyDaily(in map[string]map[string]Bytes) map[string]map[string]Bytes {
	out := make(map[string]map[string]Bytes, len(in))
	for k, days := range in {
		m := make(map[string]Bytes, len(days))
		for d, b := range days {
			m[d] = b
		}
		out[k] = m
	}
	return out
}

// Import replaces persisted data (after loading from disk).
func (s *State) Import(p Persisted) {
	if p.Daily == nil {
		p.Daily = map[string]map[string]Bytes{}
	}
	if p.LastCounters == nil {
		p.LastCounters = map[string]Bytes{}
	}
	if p.ClientDaily == nil {
		p.ClientDaily = map[string]map[string]Bytes{}
	}
	p.ClientPorts = copyPorts(p.ClientPorts) // never nil; not aliased with the caller
	p.ClientLastSeen = copyLastSeen(p.ClientLastSeen)
	p.WANStatus = maps.Clone(p.WANStatus) // not aliased with the caller
	if p.WANStatus == nil {
		p.WANStatus = map[string]WANTrack{}
	}
	if p.ResourceHistory == nil {
		p.ResourceHistory = NewHistory()
	} else {
		p.ResourceHistory = p.ResourceHistory.clone() // not aliased with the caller
		p.ResourceHistory.sanitize()
	}
	if p.TrafficHistory == nil {
		p.TrafficHistory = NewTrafficHistory()
	} else {
		p.TrafficHistory = p.TrafficHistory.clone() // not aliased with the caller
		p.TrafficHistory.sanitize()
	}
	if p.ClientHistory == nil {
		p.ClientHistory = NewClientHistory()
	} else {
		p.ClientHistory = p.ClientHistory.clone() // not aliased with the caller
		p.ClientHistory.sanitize()
	}
	fillNilDays(p.Daily)
	fillNilDays(p.ClientDaily)
	if p.Version == 0 {
		p.Version = 1
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.p = p
}

func fillNilDays(m map[string]map[string]Bytes) {
	for k, v := range m {
		if v == nil {
			m[k] = map[string]Bytes{}
		}
	}
}

// SeriesView is one averaged history series for the API.
type SeriesView struct {
	Step   int64       `json:"step"`
	Window int64       `json:"window"`
	Points []PointView `json:"points"`
}

// HistoryView is the resource history for the API.
type HistoryView struct {
	MemTotal  uint64     `json:"memTotal"`
	DiskTotal uint64     `json:"diskTotal"`
	Daily     SeriesView `json:"daily"`
	Weekly    SeriesView `json:"weekly"`
	Monthly   SeriesView `json:"monthly"`
	// Stale and UpdatedAt mirror the snapshot; the web layer formats them.
	Stale     bool      `json:"-"`
	UpdatedAt time.Time `json:"-"`
}

// History returns the averaged resource history inside each window ending at now.
func (s *State) History(now time.Time) HistoryView {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.p.ResourceHistory
	sv := func(x Series) SeriesView {
		return SeriesView{Step: x.Step, Window: x.Window, Points: x.view(now)}
	}
	return HistoryView{
		MemTotal:  h.MemTotal,
		DiskTotal: h.DiskTotal,
		Daily:     sv(h.Daily),
		Weekly:    sv(h.Weekly),
		Monthly:   sv(h.Monthly),
		Stale:     s.snap.Stale,
		UpdatedAt: s.snap.UpdatedAt,
	}
}

// Traffic returns the network history inside each window ending at now.
func (s *State) Traffic(now time.Time) TrafficView {
	s.mu.Lock()
	defer s.mu.Unlock()
	present := make(map[string]bool, len(s.snap.Interfaces))
	for _, v := range s.snap.Interfaces {
		present[v.Name] = true
	}
	v := s.p.TrafficHistory.view(now, present)
	v.Stale, v.UpdatedAt = s.snap.Stale, s.snap.UpdatedAt
	return v
}

// ClientDetail is one device for the client stats page.
type ClientDetail struct {
	Client    *ClientView // current row; nil when not listed now
	Stale     bool        // the last clients fetch failed
	Error     string      // its error
	UpdatedAt time.Time   // ClientsAt
}

// Client returns the device with upper-case MAC mac. Of several rows (moved
// lease) the current one is returned. found is false when the device is
// neither listed nor has stored history or 30-day totals.
func (s *State) Client(mac string) (d ClientDetail, found bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d = ClientDetail{Stale: s.snap.ClientsError != "", Error: s.snap.ClientsError, UpdatedAt: s.snap.ClientsAt}
	for _, v := range s.snap.Clients {
		if v.MAC != mac || (d.Client != nil && v.Old) {
			continue
		}
		c := v
		c.IPv6 = copyStrings(v.IPv6)
		d.Client = &c
		if !v.Old {
			break
		}
	}
	_, daily := s.p.ClientDaily[mac]
	return d, d.Client != nil || len(s.p.ClientHistory.MACs[mac]) > 0 || daily
}

// ClientHistoryView is one device's 2 h history for the API.
type ClientHistoryView struct {
	Step, Window int64
	Points       []ClientPointView // never nil
	Stale        bool              // the last clients fetch failed
	UpdatedAt    time.Time         // ClientsAt
}

// ClientHistory returns the 2 h history of the device with upper-case MAC
// mac inside the 30-day window ending at now.
func (s *State) ClientHistory(now time.Time, mac string) ClientHistoryView {
	s.mu.Lock()
	defer s.mu.Unlock()
	return ClientHistoryView{Step: monthlyStep, Window: monthlyWindow,
		Points: s.p.ClientHistory.view(now, mac),
		Stale:  s.snap.ClientsError != "", UpdatedAt: s.snap.ClientsAt}
}
