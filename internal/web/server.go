// Package web serves the JSON API and HTML pages.
package web

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/auth"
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
}

// New builds the HTTP handler.
func New(st *stats.State, a *auth.Manager, persistNow func() error, logger *slog.Logger) http.Handler {
	return newHandler(st, a, persistNow, logger, newLimiter(nil, loginFailDelay))
}

func newHandler(st *stats.State, a *auth.Manager, persistNow func() error, logger *slog.Logger, lim *limiter) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	s := &server{st: st, auth: a, persistNow: persistNow, log: logger, lim: lim}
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
	RxBps      float64  `json:"rxBps"`
	TxBps      float64  `json:"txBps"`
	Interfaces []string `json:"interfaces"`
	Unknown    []string `json:"unknown"`
}

type dashboardJSON struct {
	Identity     string   `json:"identity"`
	Board        string   `json:"board"`
	Version      string   `json:"version"`
	Uptime       string   `json:"uptime"`
	CPU          int      `json:"cpu"`
	CPUCount     int      `json:"cpuCount"`
	Memory       usage    `json:"memory"`
	Disk         usage    `json:"disk"`
	TemperatureC *float64 `json:"temperatureC"`
	TotalRxBps   float64  `json:"totalRxBps"`
	TotalTxBps   float64  `json:"totalTxBps"`
	WAN          *wanJSON `json:"wan"`
	Stale        bool     `json:"stale"`
	LastError    string   `json:"lastError"`
	UpdatedAt    string   `json:"updatedAt"`
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func buildDashboard(sn stats.Snapshot) dashboardJSON {
	d := dashboardJSON{
		Identity: sn.Identity, Board: sn.Resource.Board, Version: sn.Resource.Version,
		Uptime: sn.Resource.Uptime.Round(time.Second).String(),
		CPU:    sn.Resource.CPULoad, CPUCount: sn.Resource.CPUCount,
		Memory:       newUsage(sn.Resource.FreeMem, sn.Resource.TotalMem),
		Disk:         newUsage(sn.Resource.FreeHDD, sn.Resource.TotalHDD),
		TemperatureC: sn.TemperatureC, TotalRxBps: sn.TotalRxBps, TotalTxBps: sn.TotalTxBps,
		Stale: sn.Stale, LastError: sn.LastError,
	}
	if !sn.UpdatedAt.IsZero() {
		d.UpdatedAt = sn.UpdatedAt.Format(time.RFC3339)
	}
	if sn.WAN != nil {
		d.WAN = &wanJSON{RxBps: sn.WAN.RxBps, TxBps: sn.WAN.TxBps,
			Interfaces: nonNil(sn.WAN.Interfaces), Unknown: nonNil(sn.WAN.Unknown)}
	}
	return d
}

func (s *server) apiDashboard(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, buildDashboard(s.st.Snapshot()))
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

type settingsJSON struct {
	WANInterfaces string   `json:"wanInterfaces"`
	Unknown       []string `json:"unknown"`
}

func (s *server) apiGetSettings(w http.ResponseWriter, r *http.Request) {
	sn := s.st.Snapshot()
	var unknown []string
	if sn.WAN != nil {
		unknown = sn.WAN.Unknown
	}
	writeJSON(w, 200, settingsJSON{
		WANInterfaces: strings.Join(s.st.Settings().WANInterfaces, ", "),
		Unknown:       nonNil(unknown),
	})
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
	set, unknown, _ := s.st.SetSettings(stats.SettingsInput{WAN: in.WANInterfaces, Wireless: in.WirelessInterfaces})
	if err := s.persistNow(); err != nil {
		s.log.Error("persist settings failed", "err", err)
		jsonError(w, http.StatusInternalServerError, "failed to save settings")
		return
	}
	writeJSON(w, 200, settingsJSON{WANInterfaces: strings.Join(set.WANInterfaces, ", "), Unknown: nonNil(unknown)})
}
