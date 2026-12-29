// Package web serves the JSON API and HTML pages.
package web

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/auth"
	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros"
	"github.com/mjaniszew/mikroarm5-dashboards/internal/stats"
)

const maxBody = 4 << 10

type server struct {
	st         *stats.State
	auth       *auth.Manager
	persistNow func() error
	log        *slog.Logger
	pages      *pages
	lim        *limiter
	now        func() time.Time
	poll       time.Duration // POLL_INTERVAL; also the UI refresh interval
	logs       routeros.LogReader
}

// New builds the HTTP handler. poll is the router polling interval; the
// web UI refreshes at the same rate. logs reads the router log for the Logs
// page, on demand.
func New(st *stats.State, a *auth.Manager, persistNow func() error, logger *slog.Logger, poll time.Duration, logs routeros.LogReader) http.Handler {
	return newHandler(st, a, persistNow, logger, newLimiter(nil, loginFailDelay), time.Now, poll, logs)
}

func newHandler(st *stats.State, a *auth.Manager, persistNow func() error, logger *slog.Logger, lim *limiter, now func() time.Time, poll time.Duration, logs routeros.LogReader) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	if now == nil {
		now = time.Now
	}
	if poll <= 0 {
		poll = 5 * time.Second
	}
	s := &server{st: st, auth: a, persistNow: persistNow, log: logger, lim: lim, now: now, poll: poll, logs: logs}
	s.pages = loadPages()

	mux := http.NewServeMux()
	protect := a.Middleware

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Write([]byte("ok\n"))
	})
	s.routePublic(mux)
	s.routePages(mux, protect)

	mux.Handle("GET /api/dashboard", protect(http.HandlerFunc(s.apiDashboard)))
	mux.Handle("GET /api/interfaces", protect(http.HandlerFunc(s.apiInterfaces)))
	mux.Handle("GET /api/clients", protect(http.HandlerFunc(s.apiClients)))
	mux.Handle("GET /api/clients/{id}", protect(http.HandlerFunc(s.apiClient)))
	mux.Handle("GET /api/clients/{id}/history", protect(http.HandlerFunc(s.apiClientHistory)))
	mux.Handle("GET /api/system/history", protect(http.HandlerFunc(s.apiSystemHistory)))
	mux.Handle("GET /api/network/history", protect(http.HandlerFunc(s.apiNetworkHistory)))
	mux.Handle("GET /api/logs", protect(http.HandlerFunc(s.apiLogs)))
	mux.Handle("GET /api/settings", protect(http.HandlerFunc(s.apiGetSettings)))
	mux.Handle("POST /api/settings", protect(http.HandlerFunc(s.apiPostSettings)))

	return securityHeaders(mux)
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:")
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func jsonError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

type usage struct {
	Used  uint64 `json:"used"`
	Total uint64 `json:"total"`
	Pct   int    `json:"pct"`
}

func newUsage(free, total uint64) usage {
	if total == 0 || free > total {
		return usage{Total: total}
	}
	used := total - free
	return usage{Used: used, Total: total, Pct: int((used*100 + total/2) / total)}
}

type wanJSON struct {
	RxBps      float64         `json:"rxBps"`
	TxBps      float64         `json:"txBps"`
	Interfaces []string        `json:"interfaces"`
	Unknown    []string        `json:"unknown"`
	Status     []wanStatusJSON `json:"status"`
}

type wanStatusJSON struct {
	Name     string `json:"name"`
	State    string `json:"state"`
	Reason   string `json:"reason"`
	Since    string `json:"since"`
	ForSec   int64  `json:"forSec"`
	LastDown string `json:"lastDown"`
	LastUp   string `json:"lastUp"`
	Outages  int    `json:"outages"`
}

// rfc3339 formats t, or returns "" for the zero time.
func rfc3339(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339)
}

type clientCountJSON struct {
	Wired    int `json:"wired"`
	Wireless int `json:"wireless"`
}

type dashboardJSON struct {
	Identity     string          `json:"identity"`
	Board        string          `json:"board"`
	Version      string          `json:"version"`
	Uptime       string          `json:"uptime"`
	CPU          int             `json:"cpu"`
	CPUCount     int             `json:"cpuCount"`
	Memory       usage           `json:"memory"`
	Disk         usage           `json:"disk"`
	TemperatureC *float64        `json:"temperatureC"`
	TotalRxBps   float64         `json:"totalRxBps"`
	TotalTxBps   float64         `json:"totalTxBps"`
	WAN          *wanJSON        `json:"wan"`
	Clients      clientCountJSON `json:"clients"`
	Stale        bool            `json:"stale"`
	LastError    string          `json:"lastError"`
	UpdatedAt    string          `json:"updatedAt"`
	// NextRefreshMs is when the browser should fetch again so it lands just
	// after the next poll of the router (see nextRefresh).
	NextRefreshMs int64 `json:"nextRefreshMs"`
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// buildDashboard converts a snapshot; now is the request time, so WAN
// status durations keep growing between polls.
func buildDashboard(sn stats.Snapshot, now time.Time) dashboardJSON {
	d := dashboardJSON{
		Identity: sn.Identity, Board: sn.Resource.Board, Version: sn.Resource.Version,
		Uptime: fmtUptime(sn.Resource.Uptime),
		CPU:    sn.Resource.CPULoad, CPUCount: sn.Resource.CPUCount,
		Memory:       newUsage(sn.Resource.FreeMem, sn.Resource.TotalMem),
		Disk:         newUsage(sn.Resource.FreeHDD, sn.Resource.TotalHDD),
		TemperatureC: sn.TemperatureC, TotalRxBps: sn.TotalRxBps, TotalTxBps: sn.TotalTxBps,
		Stale: sn.Stale, LastError: sn.LastError,
	}
	if !sn.UpdatedAt.IsZero() { // ms precision: polls can be 1 s apart or less
		d.UpdatedAt = sn.UpdatedAt.Format("2006-01-02T15:04:05.000Z07:00")
	}
	counted := make(map[string]bool, len(sn.Clients))
	for _, c := range sn.Clients { // devices: a MAC with several leases has several rows
		if counted[c.MAC] {
			continue
		}
		counted[c.MAC] = true
		if c.Wireless {
			d.Clients.Wireless++
		} else {
			d.Clients.Wired++
		}
	}
	if sn.WAN != nil {
		d.WAN = &wanJSON{RxBps: sn.WAN.RxBps, TxBps: sn.WAN.TxBps,
			Interfaces: nonNil(sn.WAN.Interfaces), Unknown: nonNil(sn.WAN.Unknown),
			Status: make([]wanStatusJSON, 0, len(sn.WAN.Status))}
		for _, v := range sn.WAN.Status {
			var sec int64
			if !v.Since.IsZero() {
				sec = max(int64(now.Sub(v.Since)/time.Second), 0)
			}
			d.WAN.Status = append(d.WAN.Status, wanStatusJSON{Name: v.Name, State: v.State, Reason: v.Reason,
				Since: rfc3339(v.Since), ForSec: sec, LastDown: rfc3339(v.LastDown), LastUp: rfc3339(v.LastUp), Outages: v.Outages})
		}
	}
	return d
}

func (s *server) apiDashboard(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	sn, now := s.st.Snapshot(), s.now()
	d := buildDashboard(sn, now)
	d.NextRefreshMs = nextRefresh(sn.UpdatedAt, now, s.poll).Milliseconds()
	writeJSON(w, 200, d)
}

// nextRefresh returns how long the browser should wait before fetching
// again. The collector stores a snapshot about every poll, so the next one is
// expected at updated+poll; a small margin lets it land first. A late
// snapshot (slow router) is retried after the margin; with no snapshot or a
// stale one (router unreachable) the browser falls back to plain polling.
func nextRefresh(updated, now time.Time, poll time.Duration) time.Duration {
	margin := min(250*time.Millisecond, poll/4)
	if updated.IsZero() {
		return poll
	}
	age := now.Sub(updated)
	switch {
	case age < 0:
		return poll + margin
	case age > 2*poll:
		return poll
	}
	return max(poll+margin-age, margin)
}

type historyJSON struct {
	Daily     stats.SeriesView `json:"daily"`
	Weekly    stats.SeriesView `json:"weekly"`
	Monthly   stats.SeriesView `json:"monthly"`
	MemTotal  uint64           `json:"memTotal"`
	DiskTotal uint64           `json:"diskTotal"`
	Stale     bool             `json:"stale"`
	UpdatedAt string           `json:"updatedAt"`
}

func (s *server) apiSystemHistory(w http.ResponseWriter, r *http.Request) {
	h := s.st.History(s.now())
	out := historyJSON{Daily: h.Daily, Weekly: h.Weekly, Monthly: h.Monthly,
		MemTotal: h.MemTotal, DiskTotal: h.DiskTotal, Stale: h.Stale}
	if !h.UpdatedAt.IsZero() {
		out.UpdatedAt = h.UpdatedAt.Format(time.RFC3339)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, out)
}

type trafficJSON struct {
	Daily       stats.TrafficSeriesView `json:"daily"`
	Monthly     stats.TrafficSeriesView `json:"monthly"`
	DailyPeak   stats.TrafficSeriesView `json:"dailyPeak"`
	MonthlyPeak stats.TrafficSeriesView `json:"monthlyPeak"`
	Stale       bool                    `json:"stale"`
	UpdatedAt   string                  `json:"updatedAt"`
}

func (s *server) apiNetworkHistory(w http.ResponseWriter, r *http.Request) {
	v := s.st.Traffic(s.now())
	out := trafficJSON{Daily: v.Daily, Monthly: v.Monthly, DailyPeak: v.DailyPeak, MonthlyPeak: v.MonthlyPeak, Stale: v.Stale}
	if !v.UpdatedAt.IsZero() {
		out.UpdatedAt = v.UpdatedAt.Format(time.RFC3339)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, out)
}

type ifaceJSON struct {
	Name     string  `json:"name"`
	Type     string  `json:"type"`
	Running  bool    `json:"running"`
	Physical bool    `json:"physical"`
	RxBps    float64 `json:"rxBps"`
	TxBps    float64 `json:"txBps"`
	Rx30d    uint64  `json:"rx30d"`
	Tx30d    uint64  `json:"tx30d"`
}

func (s *server) sortedInterfaces() []ifaceJSON {
	sn := s.st.Snapshot()
	out := make([]ifaceJSON, 0, len(sn.Interfaces))
	for _, i := range sn.Interfaces {
		out = append(out, ifaceJSON{i.Name, i.Type, i.Running, i.Physical, i.RxBps, i.TxBps, i.Rx30d, i.Tx30d})
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out
}

func (s *server) apiInterfaces(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, s.sortedInterfaces())
}

type clientJSON struct {
	ID        string  `json:"id"` // URL id, see clientID
	MAC       string  `json:"mac"`
	Name      string  `json:"name"`
	IP        string  `json:"ip"`
	Interface string  `json:"interface"`
	VLAN      *int    `json:"vlan"`
	SSID      string  `json:"ssid"`
	RxBps     float64 `json:"rxBps"`
	TxBps     float64 `json:"txBps"`
	Rx30d     uint64  `json:"rx30d"`
	Tx30d     uint64  `json:"tx30d"`
	Wireless  bool    `json:"wireless"`

	IPv6        []string `json:"ipv6"`        // best first; empty when none
	DHCP        bool     `json:"dhcp"`        // false = static IP
	StaticLease bool     `json:"staticLease"` // DHCP from a static lease
	Active      bool     `json:"active"`      // activity within the last 60 s
	LastSeen    string   `json:"lastSeen"`    // RFC3339; "" when unknown
	LastSeenAgo *int64   `json:"lastSeenAgo"` // seconds before updatedAt; null when unknown
}

type clientsJSON struct {
	Wired     []clientJSON `json:"wired"`
	Wireless  []clientJSON `json:"wireless"`
	Stale     bool         `json:"stale"`
	Error     string       `json:"error"`
	UpdatedAt string       `json:"updatedAt"`
}

// toClientJSON converts a client row; at is the time of its clients fetch,
// the reference for lastSeenAgo.
func toClientJSON(c stats.ClientView, at time.Time) clientJSON {
	j := clientJSON{ID: clientID(c.MAC), MAC: c.MAC, Name: c.Name, IP: c.IP, Interface: c.Interface, SSID: c.SSID,
		RxBps: c.RxBps, TxBps: c.TxBps, Rx30d: c.Rx30d, Tx30d: c.Tx30d, Wireless: c.Wireless,
		IPv6: nonNil(c.IPv6), DHCP: c.DHCP, StaticLease: c.StaticLease, Active: c.Active}
	if !c.LastSeen.IsZero() {
		j.LastSeen = c.LastSeen.Format(time.RFC3339)
		ago := max(int64(at.Sub(c.LastSeen)/time.Second), 0)
		j.LastSeenAgo = &ago
	}
	if c.VLAN != 0 {
		v := c.VLAN
		j.VLAN = &v
	}
	return j
}

func buildClients(sn stats.Snapshot) clientsJSON {
	out := clientsJSON{Wired: []clientJSON{}, Wireless: []clientJSON{},
		Stale: sn.ClientsError != "", Error: sn.ClientsError}
	if !sn.ClientsAt.IsZero() {
		out.UpdatedAt = sn.ClientsAt.Format(time.RFC3339)
	}
	for _, c := range sn.Clients {
		j := toClientJSON(c, sn.ClientsAt)
		if c.Wireless {
			out.Wireless = append(out.Wireless, j)
		} else {
			out.Wired = append(out.Wired, j)
		}
	}
	return out
}

func (s *server) apiClients(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, buildClients(s.st.Snapshot()))
}

type clientDetailJSON struct {
	ID            string      `json:"id"`
	MAC           string      `json:"mac"`
	Client        *clientJSON `json:"client"` // null: not on the router now, but has stored data
	Stale         bool        `json:"stale"`
	Error         string      `json:"error"`
	UpdatedAt     string      `json:"updatedAt"`
	NextRefreshMs int64       `json:"nextRefreshMs"` // see dashboardJSON
}

type clientHistoryJSON struct {
	Step      int64                   `json:"step"`
	Window    int64                   `json:"window"`
	Points    []stats.ClientPointView `json:"points"`
	Stale     bool                    `json:"stale"`
	UpdatedAt string                  `json:"updatedAt"`
}

// lookupClient resolves the {id} path value to a known client's MAC.
func (s *server) lookupClient(r *http.Request) (string, stats.ClientDetail, bool) {
	mac, ok := parseClientID(r.PathValue("id"))
	if !ok {
		return "", stats.ClientDetail{}, false
	}
	d, found := s.st.Client(mac)
	return mac, d, found
}

func (s *server) apiClient(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	mac, d, ok := s.lookupClient(r)
	if !ok {
		jsonError(w, http.StatusNotFound, "client not found")
		return
	}
	out := clientDetailJSON{ID: clientID(mac), MAC: mac, Stale: d.Stale, Error: d.Error,
		UpdatedAt:     rfc3339(d.UpdatedAt),
		NextRefreshMs: nextRefresh(s.st.Snapshot().UpdatedAt, s.now(), s.poll).Milliseconds()}
	if d.Client != nil {
		j := toClientJSON(*d.Client, d.UpdatedAt)
		out.Client = &j
	}
	writeJSON(w, 200, out)
}

func (s *server) apiClientHistory(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	mac, _, ok := s.lookupClient(r)
	if !ok {
		jsonError(w, http.StatusNotFound, "client not found")
		return
	}
	h := s.st.ClientHistory(s.now(), mac)
	writeJSON(w, 200, clientHistoryJSON{Step: h.Step, Window: h.Window, Points: h.Points,
		Stale: h.Stale, UpdatedAt: rfc3339(h.UpdatedAt)})
}

type settingsJSON struct {
	WANInterfaces      string   `json:"wanInterfaces"`
	Unknown            []string `json:"unknown"`
	WirelessInterfaces string   `json:"wirelessInterfaces"`
	UnknownWireless    []string `json:"unknownWireless"`
}

func newSettingsJSON(set stats.Settings, unknownWAN, unknownWireless []string) settingsJSON {
	return settingsJSON{
		WANInterfaces:      strings.Join(set.WANInterfaces, ", "),
		Unknown:            nonNil(unknownWAN),
		WirelessInterfaces: strings.Join(set.WirelessInterfaces, ", "),
		UnknownWireless:    nonNil(unknownWireless),
	}
}

func (s *server) apiGetSettings(w http.ResponseWriter, r *http.Request) {
	sn := s.st.Snapshot()
	var unknown []string
	if sn.WAN != nil {
		unknown = sn.WAN.Unknown
	}
	writeJSON(w, 200, newSettingsJSON(s.st.Settings(), unknown, s.st.UnknownWireless()))
}

func (s *server) apiPostSettings(w http.ResponseWriter, r *http.Request) {
	ct := strings.TrimSpace(strings.SplitN(r.Header.Get("Content-Type"), ";", 2)[0])
	if !strings.EqualFold(ct, "application/json") {
		jsonError(w, http.StatusUnsupportedMediaType, "content type must be application/json")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	var in struct {
		WANInterfaces      *string `json:"wanInterfaces"`
		WirelessInterfaces *string `json:"wirelessInterfaces"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		jsonError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	set, unknown, unknownWireless := s.st.SetSettings(stats.SettingsInput{WAN: in.WANInterfaces, Wireless: in.WirelessInterfaces})
	if err := s.persistNow(); err != nil {
		s.log.Error("persist settings failed", "err", err)
		jsonError(w, http.StatusInternalServerError, "failed to save settings")
		return
	}
	writeJSON(w, 200, newSettingsJSON(set, unknown, unknownWireless))
}

// fmtUptime renders a duration as "N days HH:MM:SS" ("1 day" when N is 1),
// rounded to the second.
func fmtUptime(d time.Duration) string {
	s := int64(max(d.Round(time.Second), 0) / time.Second)
	days, unit := s/86400, "days"
	if days == 1 {
		unit = "day"
	}
	return fmt.Sprintf("%d %s %02d:%02d:%02d", days, unit, s/3600%24, s/60%60, s%60)
}
