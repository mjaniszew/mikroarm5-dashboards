package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/auth"
	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros"
	"github.com/mjaniszew/mikroarm5-dashboards/internal/stats"
)

type stubClient struct {
	step  uint64
	extra []routeros.Interface // appended to Interfaces
	cerr  error                // returned by Clients when set
}

// stubLogs is the router log reader given to the handler.
type stubLogs struct {
	entries []routeros.LogEntry
	err     error
	calls   int
}

func (s *stubLogs) Logs(context.Context) ([]routeros.LogEntry, error) {
	s.calls++
	return s.entries, s.err
}

func (s *stubClient) Resource(context.Context) (routeros.Resource, error) {
	return routeros.Resource{CPULoad: 13, CPUCount: 2, FreeMem: 50, TotalMem: 100, FreeHDD: 0, TotalHDD: 0,
		Uptime: 6418 * time.Second, Version: "7.25.3", Board: "hEX S"}, nil
}
func (s *stubClient) Health(context.Context) (routeros.Health, error) {
	t := 53.0
	return routeros.Health{TemperatureC: &t}, nil
}
func (s *stubClient) Interfaces(context.Context) ([]routeros.Interface, error) {
	s.step++
	n := s.step * 1_000_000
	return append([]routeros.Interface{
		{Name: "wan_eth1", Type: "ether", Running: true, RxBytes: n, TxBytes: n / 2},
		{Name: "ether2", Type: "ether", Running: true, RxBytes: n, TxBytes: n},
		{Name: "ether3_ap", Type: "ether", Running: true, RxBytes: n, TxBytes: n},
	}, s.extra...), nil
}
func (s *stubClient) GraphingInterfaces(context.Context) ([]routeros.GraphingRule, error) {
	return nil, nil
}
func (s *stubClient) Identity(context.Context) (string, error) { return "hEXer", nil }
func (s *stubClient) WAN(context.Context) (routeros.WANData, error) {
	return routeros.WANData{}, nil
}
func (s *stubClient) Clock(context.Context) (*time.Location, error) { return time.UTC, nil }

// Clients returns a wired laptop on ether2 and a phone behind the standalone
// AP on ether3_ap, each with one connection whose byte counters grow per step.
func (s *stubClient) Clients(context.Context) (routeros.ClientData, error) {
	if s.cerr != nil {
		return routeros.ClientData{}, s.cerr
	}
	n := s.step
	return routeros.ClientData{
		Leases: []routeros.Lease{
			{MAC: "AA:BB:CC:00:00:01", Address: "12.0.1.10", HostName: "laptop", Status: "bound"},
			{MAC: "AA:BB:CC:00:00:02", Address: "12.0.1.20", HostName: "phone", Status: "bound"},
		},
		ARP: []routeros.ARPEntry{
			{MAC: "AA:BB:CC:00:00:01", Address: "12.0.1.10", Interface: "lan_bridge", Status: "reachable", Complete: true},
			{MAC: "AA:BB:CC:00:00:02", Address: "12.0.1.20", Interface: "lan_bridge", Status: "reachable", Complete: true},
		},
		Hosts: []routeros.BridgeHost{
			{MAC: "AA:BB:CC:00:00:01", Port: "ether2"},
			{MAC: "AA:BB:CC:00:00:02", Port: "ether3_ap"},
		},
		Conns: []routeros.Connection{
			{ID: "*1", Src: "12.0.1.10", ReplySrc: "1.1.1.1", OrigBytes: n * 10_000, ReplBytes: n * 100_000},
			{ID: "*2", Src: "12.0.1.20", ReplySrc: "8.8.8.8", OrigBytes: n * 5_000, ReplBytes: n * 50_000},
		},
	}, nil
}

type env struct {
	now     time.Time // fake clock for the login limiter
	clk     time.Time // fake clock for the collector
	col     *stats.Collector
	stub    *stubClient
	h       http.Handler
	st      *stats.State
	persist int
	perr    error
	poll    time.Duration // POLL_INTERVAL given to the handler
	logs    *stubLogs
}

func newEnv(t *testing.T) *env {
	t.Helper()
	return newEnvPoll(t, 5*time.Second)
}

func newEnvPoll(t *testing.T, poll time.Duration) *env {
	t.Helper()
	e := &env{st: stats.NewState(), stub: &stubClient{}, poll: poll, logs: &stubLogs{}}
	e.clk = time.Date(2026, 1, 1, 12, 0, 0, 0, time.Local)
	now := func() time.Time { return e.clk }
	e.col = stats.NewCollector(e.stub, e.st, func(stats.Persisted) error { return nil }, time.Second, time.Hour, now, slog.New(slog.NewTextHandler(io.Discard, nil)))
	e.col.Tick(context.Background())
	e.tick()
	m := auth.New("admin", "pw", 24*time.Hour, nil)
	e.now = e.clk
	lim := newLimiter(func() time.Time { return e.now }, 0)
	e.h = newHandler(e.st, m, func() error { e.persist++; return e.perr }, slog.New(slog.NewTextHandler(io.Discard, nil)), lim, now, poll, e.logs)
	return e
}

// tick advances the collector clock by 10s and polls the stub router.
func (e *env) tick() {
	e.clk = e.clk.Add(10 * time.Second)
	e.col.Tick(context.Background())
}

func (e *env) do(r *http.Request, c *http.Cookie) *httptest.ResponseRecorder {
	if c != nil {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	return w
}

func (e *env) login(t *testing.T) *http.Cookie {
	t.Helper()
	r := httptest.NewRequest("POST", "/login", strings.NewReader(url.Values{"username": {"admin"}, "password": {"pw"}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := e.do(r, nil)
	if w.Code != 303 || w.Header().Get("Location") != "/" {
		t.Fatalf("login: %d %s", w.Code, w.Header().Get("Location"))
	}
	cs := w.Result().Cookies()
	if len(cs) != 1 {
		t.Fatal("no cookie")
	}
	return cs[0]
}

func jsonReq(method, path, body string) *http.Request {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	return r
}

func decode(t *testing.T, w *httptest.ResponseRecorder) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatalf("bad json %q: %v", w.Body.String(), err)
	}
	return v
}

func keys(m map[string]any) []string {
	var k []string
	for x := range m {
		k = append(k, x)
	}
	sort.Strings(k)
	return k
}

func TestHealthzNoAuth(t *testing.T) {
	e := newEnv(t)
	w := e.do(httptest.NewRequest("GET", "/healthz", nil), nil)
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != "ok" {
		t.Fatalf("%d %q", w.Code, w.Body.String())
	}
}

func TestAPIUnauthorized(t *testing.T) {
	e := newEnv(t)
	for _, p := range []string{"/api/dashboard", "/api/interfaces", "/api/settings", "/api/clients", "/api/system/history", "/api/network/history",
		"/api/clients/aabbcc000001", "/api/clients/aabbcc000001/history", "/api/logs"} {
		if w := e.do(httptest.NewRequest("GET", p, nil), nil); w.Code != 401 {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	if w := e.do(jsonReq("POST", "/api/settings", `{}`), nil); w.Code != 401 {
		t.Errorf("post: %d", w.Code)
	}
}

func TestDashboardJSON(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	w := e.do(httptest.NewRequest("GET", "/api/dashboard", nil), c)
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("%d %s", w.Code, w.Header().Get("Content-Type"))
	}
	m := decode(t, w).(map[string]any)
	want := "board,clients,cpu,cpuCount,disk,identity,lastError,memory,nextRefreshMs,stale,temperatureC,totalRxBps,totalTxBps,updatedAt,uptime,version,wan"
	if got := strings.Join(keys(m), ","); got != want {
		t.Fatalf("keys %s", got)
	}
	if m["identity"] != "hEXer" || m["board"] != "hEX S" || m["version"] != "7.25.3" || m["uptime"] != "0 days 01:46:58" {
		t.Fatalf("%v", m)
	}
	if m["cpu"].(float64) != 13 || m["cpuCount"].(float64) != 2 || m["temperatureC"].(float64) != 53 {
		t.Fatalf("%v", m)
	}
	mem := m["memory"].(map[string]any)
	if mem["used"].(float64) != 50 || mem["total"].(float64) != 100 || mem["pct"].(float64) != 50 {
		t.Fatalf("mem %v", mem)
	}
	disk := m["disk"].(map[string]any)
	if disk["pct"].(float64) != 0 {
		t.Fatalf("disk %v", disk)
	}
	if m["wan"] != nil {
		t.Fatalf("wan should be null: %v", m["wan"])
	}
	if m["totalRxBps"].(float64) <= 0 {
		t.Fatalf("totalRxBps %v", m["totalRxBps"])
	}
	if m["totalTxBps"].(float64) <= 0 {
		t.Fatalf("totalTxBps %v", m["totalTxBps"])
	}
	if _, err := time.Parse(time.RFC3339, m["updatedAt"].(string)); err != nil {
		t.Fatal(err)
	}
}

func TestSystemHistoryJSON(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	w := e.do(httptest.NewRequest("GET", "/api/system/history", nil), c)
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %q", w.Code, w.Header().Get("Cache-Control"))
	}
	m := decode(t, w).(map[string]any)
	if got := strings.Join(keys(m), ","); got != "daily,diskTotal,memTotal,monthly,stale,updatedAt,weekly" {
		t.Fatalf("keys %s", got)
	}
	if m["memTotal"].(float64) != 100 || m["diskTotal"].(float64) != 0 || m["stale"] != false {
		t.Fatalf("%v", m)
	}
	if _, err := time.Parse(time.RFC3339, m["updatedAt"].(string)); err != nil {
		t.Fatal(err)
	}
	for name, step := range map[string]float64{"daily": 300, "weekly": 1800, "monthly": 7200} {
		s := m[name].(map[string]any)
		if got := strings.Join(keys(s), ","); got != "points,step,window" {
			t.Fatalf("%s keys %s", name, got)
		}
		if s["step"].(float64) != step {
			t.Errorf("%s step %v", name, s["step"])
		}
		pts := s["points"].([]any)
		if len(pts) == 0 {
			t.Fatalf("%s: no points", name)
		}
		p := pts[0].(map[string]any)
		if got := strings.Join(keys(p), ","); got != "cpu,disk,mem,t" {
			t.Fatalf("%s point keys %s", name, got)
		}
		if p["cpu"].(float64) != 13 || p["mem"].(float64) != 50 {
			t.Errorf("%s point %v", name, p)
		}
	}
}

func TestSystemHistoryEmpty(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	e.clk = e.clk.Add(40 * 24 * time.Hour) // all points fall outside every window
	body := e.do(httptest.NewRequest("GET", "/api/system/history", nil), c).Body.String()
	if strings.Contains(body, "null") || strings.Count(body, `"points":[]`) != 3 {
		t.Fatalf("points must be empty arrays: %s", body)
	}
}

func TestDashboardWAN(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	w := e.do(jsonReq("POST", "/api/settings", `{"wanInterfaces":"wan_eth1, lte1"}`), c)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	// next tick populates WAN view
	col := stats.NewCollector(&stubClient{step: 100}, e.st, func(stats.Persisted) error { return nil }, time.Second, time.Hour, nil, nil)
	col.Tick(context.Background())
	w = e.do(httptest.NewRequest("GET", "/api/dashboard", nil), c)
	m := decode(t, w).(map[string]any)
	wan, ok := m["wan"].(map[string]any)
	if !ok {
		t.Fatalf("wan: %v", m["wan"])
	}
	if got := strings.Join(keys(wan), ","); got != "interfaces,rxBps,status,txBps,unknown" {
		t.Fatalf("wan keys %s", got)
	}
	if len(wan["interfaces"].([]any)) != 1 || len(wan["unknown"].([]any)) != 1 {
		t.Fatalf("%v", wan)
	}
}

func TestDashboardWANStatus(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	w := e.do(httptest.NewRequest("GET", "/api/dashboard", nil), c)
	if m := decode(t, w).(map[string]any); m["wan"] != nil {
		t.Fatalf("wan without list: %v", m["wan"])
	}
	e.stub.extra = []routeros.Interface{{Name: "lte1", Type: "lte", LinkDowns: 2, LastLinkDown: "2026-01-01 09:00:00"}}
	e.st.SetSettings(stats.SettingsInput{WAN: ptr("wan_eth1, nope, lte1")})
	e.tick()
	e.tick()
	e.clk = e.clk.Add(95 * time.Second) // request later than the last poll
	w = e.do(httptest.NewRequest("GET", "/api/dashboard", nil), c)
	wan := decode(t, w).(map[string]any)["wan"].(map[string]any)
	list, ok := wan["status"].([]any)
	if !ok || len(list) != 3 {
		t.Fatalf("status: %v", wan["status"])
	}
	for i, want := range []struct{ name, state string }{{"wan_eth1", "online"}, {"nope", "unknown"}, {"lte1", "offline"}} {
		st := list[i].(map[string]any)
		if got := strings.Join(keys(st), ","); got != "forSec,lastDown,lastUp,name,outages,reason,since,state" {
			t.Fatalf("status keys %s", got)
		}
		if st["name"] != want.name || st["state"] != want.state {
			t.Fatalf("status[%d] = %v", i, st)
		}
		if f, _ := st["forSec"].(float64); f < 0 {
			t.Fatalf("forSec %v", st["forSec"])
		}
	}
	on := list[0].(map[string]any)
	if _, err := time.Parse(time.RFC3339, on["since"].(string)); err != nil {
		t.Fatalf("since %q: %v", on["since"], err)
	}
	if f := on["forSec"].(float64); f < 95 {
		t.Fatalf("forSec %v should count to request time", f)
	}
	if on["lastDown"] != "" || on["outages"].(float64) != 0 {
		t.Fatalf("%v", on)
	}
	if unk := list[1].(map[string]any); unk["since"] != "" || unk["forSec"].(float64) != 0 {
		t.Fatalf("unknown: %v", unk)
	}
	off := list[2].(map[string]any)
	if off["reason"] != "link down" || off["outages"].(float64) < 1 || off["lastUp"] == "" {
		t.Fatalf("offline: %v", off)
	}
}

func TestInterfacesJSON(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	w := e.do(httptest.NewRequest("GET", "/api/interfaces", nil), c)
	arr := decode(t, w).([]any)
	if len(arr) != 3 {
		t.Fatalf("%v", arr)
	}
	first := arr[0].(map[string]any)
	if got := strings.Join(keys(first), ","); got != "name,physical,running,rx30d,rxBps,tx30d,txBps,type" {
		t.Fatalf("keys %s", got)
	}
	if first["name"] != "ether2" || arr[2].(map[string]any)["name"] != "wan_eth1" {
		t.Fatalf("not sorted: %v", arr)
	}
}

func TestSettingsRoundTrip(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	w := e.do(httptest.NewRequest("GET", "/api/settings", nil), c)
	m := decode(t, w).(map[string]any)
	if m["wanInterfaces"] != "" || len(m["unknown"].([]any)) != 0 {
		t.Fatalf("%v", m)
	}
	w = e.do(jsonReq("POST", "/api/settings", `{"wanInterfaces":"wan_eth1,  lte1"}`), c)
	m = decode(t, w).(map[string]any)
	if w.Code != 200 || m["wanInterfaces"] != "wan_eth1, lte1" || len(m["unknown"].([]any)) != 1 || m["unknown"].([]any)[0] != "lte1" {
		t.Fatalf("%d %v", w.Code, m)
	}
	if e.persist != 1 {
		t.Fatalf("persist=%d", e.persist)
	}
	m = decode(t, e.do(httptest.NewRequest("GET", "/api/settings", nil), c)).(map[string]any)
	if m["wanInterfaces"] != "wan_eth1, lte1" {
		t.Fatalf("%v", m)
	}
}

func getClients(t *testing.T, e *env, c *http.Cookie) map[string]any {
	t.Helper()
	w := e.do(httptest.NewRequest("GET", "/api/clients", nil), c)
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("%d %s", w.Code, w.Header().Get("Content-Type"))
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("cache-control %q", w.Header().Get("Cache-Control"))
	}
	return decode(t, w).(map[string]any)
}

func TestClientsJSON(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	m := getClients(t, e, c)
	if got := strings.Join(keys(m), ","); got != "error,stale,updatedAt,wired,wireless" {
		t.Fatalf("keys %s", got)
	}
	if m["stale"] != false || m["error"] != "" {
		t.Fatalf("%v", m)
	}
	if _, err := time.Parse(time.RFC3339, m["updatedAt"].(string)); err != nil {
		t.Fatal(err)
	}
	wired := m["wired"].([]any)
	wireless, ok := m["wireless"].([]any)
	if len(wired) != 2 || !ok || len(wireless) != 0 {
		t.Fatalf("wired %v wireless %v", wired, m["wireless"])
	}
	lap := wired[0].(map[string]any)
	if got := strings.Join(keys(lap), ","); got != "active,dhcp,id,interface,ip,ipv6,lastSeen,lastSeenAgo,mac,name,rx30d,rxBps,ssid,staticLease,tx30d,txBps,vlan,wireless" {
		t.Fatalf("item keys %s", got)
	}
	if lap["name"] != "laptop" || lap["ip"] != "12.0.1.10" || lap["interface"] != "ether2" ||
		lap["mac"] != "AA:BB:CC:00:00:01" || lap["ssid"] != "" || lap["vlan"] != nil {
		t.Fatalf("%v", lap)
	}
	// 100 000 B download and 10 000 B upload per 10 s step.
	if lap["rxBps"].(float64) != 80_000 || lap["txBps"].(float64) != 8_000 {
		t.Fatalf("rates %v", lap)
	}
	if lap["rx30d"].(float64) != 100_000 || lap["tx30d"].(float64) != 10_000 {
		t.Fatalf("30d %v", lap)
	}
	for _, r := range wired {
		row := r.(map[string]any)
		if row["id"] != clientID(row["mac"].(string)) || row["wireless"] != false {
			t.Errorf("row id/wireless %v", row)
		}
	}
}

func TestClientDetailJSON(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	lap := getClients(t, e, c)["wired"].([]any)[0].(map[string]any)
	w := e.do(httptest.NewRequest("GET", "/api/clients/aabbcc000001", nil), c)
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %q", w.Code, w.Header().Get("Cache-Control"))
	}
	m := decode(t, w).(map[string]any)
	if got := strings.Join(keys(m), ","); got != "client,error,id,mac,nextRefreshMs,stale,updatedAt" {
		t.Fatalf("keys %s", got)
	}
	if m["id"] != "aabbcc000001" || m["mac"] != "AA:BB:CC:00:00:01" || m["stale"] != false || m["error"] != "" {
		t.Fatalf("%v", m)
	}
	if _, err := time.Parse(time.RFC3339, m["updatedAt"].(string)); err != nil {
		t.Fatal(err)
	}
	if ms, ok := m["nextRefreshMs"].(float64); !ok || ms <= 0 {
		t.Fatalf("nextRefreshMs %v", m["nextRefreshMs"])
	}
	got, _ := json.Marshal(m["client"])
	want, _ := json.Marshal(lap)
	if string(got) != string(want) {
		t.Fatalf("client %s\nrow    %s", got, want)
	}
	// separated and upper-case forms are accepted too
	if w := e.do(httptest.NewRequest("GET", "/api/clients/AA-BB-CC-00-00-01", nil), c); w.Code != 200 {
		t.Fatalf("dashed id: %d", w.Code)
	}
}

func TestClientDetailNotFound(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	for _, id := range []string{"ffffffffffff", "zz"} {
		for _, p := range []string{"/api/clients/" + id, "/api/clients/" + id + "/history"} {
			w := e.do(httptest.NewRequest("GET", p, nil), c)
			if w.Code != 404 {
				t.Fatalf("%s: %d", p, w.Code)
			}
			if m := decode(t, w).(map[string]any); len(m) != 1 || m["error"] != "client not found" {
				t.Fatalf("%s: %v", p, m)
			}
		}
	}
}

func TestClientHistoryJSON(t *testing.T) {
	e := newEnv(t)
	e.tick()
	e.tick()
	c := e.login(t)
	w := e.do(httptest.NewRequest("GET", "/api/clients/aabbcc000001/history", nil), c)
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %q %s", w.Code, w.Header().Get("Cache-Control"), w.Body.String())
	}
	m := decode(t, w).(map[string]any)
	if got := strings.Join(keys(m), ","); got != "points,stale,step,updatedAt,window" {
		t.Fatalf("keys %s", got)
	}
	if m["step"] != float64(7200) || m["window"] != float64(2592000) || m["stale"] != false {
		t.Fatalf("%v", m)
	}
	if _, err := time.Parse(time.RFC3339, m["updatedAt"].(string)); err != nil {
		t.Fatal(err)
	}
	pts := m["points"].([]any)
	if len(pts) == 0 {
		t.Fatal("no points")
	}
	last := pts[len(pts)-1].(map[string]any)
	if got := strings.Join(keys(last), ","); got != "rx,t,tx" {
		t.Fatalf("point keys %s", got)
	}
	if last["rx"].(float64) <= 0 || last["tx"].(float64) <= 0 {
		t.Fatalf("last point %v", last)
	}
}

func TestClientsActivityJSON(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	v := buildClients(stats.Snapshot{ClientsAt: now, Clients: []stats.ClientView{
		{MAC: "a"},
		{MAC: "b", IPv6: []string{"2001:db8::1", "fe80::1"}, DHCP: true, StaticLease: true,
			LastSeen: now.Add(-90 * time.Second)},
		{MAC: "c", DHCP: true, Active: true, LastSeen: now.Add(time.Second)}, // ahead of the snapshot
	}})
	b, err := json.Marshal(v.Wired)
	if err != nil {
		t.Fatal(err)
	}
	var got []map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	a, bb, c := got[0], got[1], got[2]
	if ip, ok := a["ipv6"].([]any); !ok || len(ip) != 0 || a["lastSeen"] != "" || a["lastSeenAgo"] != nil ||
		a["dhcp"] != false || a["staticLease"] != false || a["active"] != false {
		t.Errorf("a %v", a)
	}
	if ip := bb["ipv6"].([]any); len(ip) != 2 || ip[0] != "2001:db8::1" || bb["dhcp"] != true || bb["staticLease"] != true ||
		bb["lastSeen"] != "2026-12-21T11:58:30Z" || bb["lastSeenAgo"] != 90.0 || bb["active"] != false {
		t.Errorf("b %v", bb)
	}
	if c["lastSeenAgo"] != 0.0 || c["active"] != true {
		t.Errorf("c %v", c)
	}
}

func TestClientsVLANNumber(t *testing.T) {
	v := buildClients(stats.Snapshot{Clients: []stats.ClientView{{MAC: "m", VLAN: 20}}})
	if v.Wired[0].VLAN == nil || *v.Wired[0].VLAN != 20 {
		t.Fatalf("%v", v.Wired[0].VLAN)
	}
}

func TestClientsEmptyLists(t *testing.T) {
	v := buildClients(stats.Snapshot{})
	b, _ := json.Marshal(v)
	if !strings.Contains(string(b), `"wired":[]`) || !strings.Contains(string(b), `"wireless":[]`) || !strings.Contains(string(b), `"updatedAt":""`) {
		t.Fatalf("%s", b)
	}
}

func TestClientsWirelessSetting(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	w := e.do(jsonReq("POST", "/api/settings", `{"wirelessInterfaces":"ether3_ap"}`), c)
	m := decode(t, w).(map[string]any)
	if w.Code != 200 || m["wirelessInterfaces"] != "ether3_ap" || len(m["unknownWireless"].([]any)) != 0 {
		t.Fatalf("%d %v", w.Code, m)
	}
	e.tick()
	m = getClients(t, e, c)
	wired, wireless := m["wired"].([]any), m["wireless"].([]any)
	if len(wired) != 1 || len(wireless) != 1 {
		t.Fatalf("wired %v wireless %v", wired, wireless)
	}
	ph := wireless[0].(map[string]any)
	if ph["name"] != "phone" || ph["interface"] != "ether3_ap" || ph["ssid"] != "" {
		t.Fatalf("%v", ph)
	}
	d := decode(t, e.do(httptest.NewRequest("GET", "/api/dashboard", nil), c)).(map[string]any)
	cl := d["clients"].(map[string]any)
	if cl["wired"].(float64) != 1 || cl["wireless"].(float64) != 1 {
		t.Fatalf("dashboard clients %v", cl)
	}
}

func TestClientsStale(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	e.stub.cerr = errors.New("conn table timeout")
	e.tick()
	m := getClients(t, e, c)
	if m["stale"] != true || !strings.Contains(m["error"].(string), "conn table timeout") || len(m["wired"].([]any)) != 2 {
		t.Fatalf("%v", m)
	}
}

func TestSettingsPartialUpdates(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	post := func(body string) map[string]any {
		t.Helper()
		w := e.do(jsonReq("POST", "/api/settings", body), c)
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body.String())
		}
		return decode(t, w).(map[string]any)
	}
	m := post(`{"wirelessInterfaces":"ether3_ap,wlan9"}`)
	if got := strings.Join(keys(m), ","); got != "unknown,unknownWireless,wanInterfaces,wirelessInterfaces" {
		t.Fatalf("keys %s", got)
	}
	if m["wirelessInterfaces"] != "ether3_ap, wlan9" || m["wanInterfaces"] != "" {
		t.Fatalf("%v", m)
	}
	if u := m["unknownWireless"].([]any); len(u) != 1 || u[0] != "wlan9" {
		t.Fatalf("unknownWireless %v", u)
	}
	m = post(`{"wanInterfaces":"wan_eth1"}`)
	if m["wanInterfaces"] != "wan_eth1" || m["wirelessInterfaces"] != "ether3_ap, wlan9" {
		t.Fatalf("wan post changed wireless: %v", m)
	}
	m = post(`{}`)
	if m["wanInterfaces"] != "wan_eth1" || m["wirelessInterfaces"] != "ether3_ap, wlan9" {
		t.Fatalf("empty post changed settings: %v", m)
	}
	m = post(`{"wirelessInterfaces":""}`)
	if m["wanInterfaces"] != "wan_eth1" || m["wirelessInterfaces"] != "" || len(m["unknownWireless"].([]any)) != 0 {
		t.Fatalf("clear wireless: %v", m)
	}
	post(`{"wirelessInterfaces":"wlan9"}`)
	g := decode(t, e.do(httptest.NewRequest("GET", "/api/settings", nil), c)).(map[string]any)
	if got := strings.Join(keys(g), ","); got != "unknown,unknownWireless,wanInterfaces,wirelessInterfaces" {
		t.Fatalf("get keys %s", got)
	}
	if g["wirelessInterfaces"] != "wlan9" || g["wanInterfaces"] != "wan_eth1" {
		t.Fatalf("%v", g)
	}
	if u := g["unknownWireless"].([]any); len(u) != 1 || u[0] != "wlan9" {
		t.Fatalf("get unknownWireless %v", u)
	}
}

func TestSettingsErrors(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	if w := e.do(jsonReq("POST", "/api/settings", `{bad`), c); w.Code != 400 {
		t.Errorf("bad json: %d", w.Code)
	}
	big := `{"wanInterfaces":"` + strings.Repeat("a", 5000) + `"}`
	if w := e.do(jsonReq("POST", "/api/settings", big), c); w.Code != 400 {
		t.Errorf("big: %d", w.Code)
	}
	r := httptest.NewRequest("POST", "/api/settings", strings.NewReader(`{"wanInterfaces":"a"}`))
	r.Header.Set("Content-Type", "text/plain")
	if w := e.do(r, c); w.Code != 415 {
		t.Errorf("ctype: %d", w.Code)
	}
	e.perr = errors.New("disk full")
	w := e.do(jsonReq("POST", "/api/settings", `{"wanInterfaces":"a"}`), c)
	if w.Code != 500 || !strings.Contains(w.Body.String(), "error") {
		t.Errorf("persist err: %d %s", w.Code, w.Body.String())
	}
}

func TestSecurityHeaders(t *testing.T) {
	e := newEnv(t)
	for _, p := range []string{"/healthz", "/api/dashboard", "/login"} {
		w := e.do(httptest.NewRequest("GET", p, nil), nil)
		h := w.Header()
		if h.Get("Content-Security-Policy") != "default-src 'self'; img-src 'self' data:" ||
			h.Get("X-Frame-Options") != "DENY" || h.Get("X-Content-Type-Options") != "nosniff" ||
			h.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%s headers: %v", p, h)
		}
	}
}

func TestPagesRedirectWhenUnauthenticated(t *testing.T) {
	e := newEnv(t)
	for _, p := range []string{"/", "/network", "/clients", "/system", "/settings", "/logs"} {
		w := e.do(httptest.NewRequest("GET", p, nil), nil)
		if w.Code != 303 || w.Header().Get("Location") != "/login" {
			t.Errorf("%s: %d %s", p, w.Code, w.Header().Get("Location"))
		}
	}
}

// Traffic direction labels are IN/OUT everywhere, never RX/TX.
func TestPagesUseInOutLabels(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	cases := map[string][]string{
		"/":        {"IN total", "OUT total", "WAN IN", "WAN OUT"},
		"/network": {"IN speed", "OUT speed"},
		"/clients": {"IN speed", "OUT speed"},
	}
	rxtx := regexp.MustCompile(`\b(RX|TX)\b`)
	for path, want := range cases {
		body := e.do(httptest.NewRequest("GET", path, nil), c).Body.String()
		for _, s := range want {
			if !strings.Contains(body, s) {
				t.Errorf("%s: missing label %q", path, s)
			}
		}
		if m := rxtx.FindString(body); m != "" {
			t.Errorf("%s: still shows %q", path, m)
		}
	}
}

func TestPagesAuthedActiveNav(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	cases := []struct{ path, active, marker string }{
		{"/", `href="/"`, `id="cpu"`},
		{"/network", `href="/network"`, `id="ifaces"`},
		{"/clients", `href="/clients"`, `id="wired-clients"`},
		{"/system", `href="/system"`, `id="hist-cpu-daily"`},
		{"/settings", `href="/settings"`, `id="wan-input"`},
		{"/logs", `href="/logs"`, `id="logs-table"`},
	}
	for _, tc := range cases {
		w := e.do(httptest.NewRequest("GET", tc.path, nil), c)
		if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
			t.Fatalf("%s: %d %s", tc.path, w.Code, w.Header().Get("Content-Type"))
		}
		body := w.Body.String()
		if !strings.Contains(body, tc.marker) || !strings.Contains(body, "MikroArm5 Dash") || !strings.Contains(body, "hEXer") {
			t.Errorf("%s missing content", tc.path)
		}
		if n := strings.Count(body, `aria-current="page"`); n != 1 {
			t.Errorf("%s: aria-current count %d", tc.path, n)
		}
		want := `<a ` + tc.active + ` class="active" aria-current="page">`
		if !strings.Contains(body, want) {
			t.Errorf("%s: active nav %q not found", tc.path, want)
		}
		if !strings.Contains(body, `action="/logout"`) {
			t.Errorf("%s: no logout form", tc.path)
		}
	}
}

func TestSystemPageHasNineGraphs(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	body := e.do(httptest.NewRequest("GET", "/system", nil), c).Body.String()
	for _, m := range []string{"cpu", "mem", "disk"} {
		for _, p := range []string{"daily", "weekly", "monthly"} {
			id := "hist-" + m + "-" + p
			if !strings.Contains(body, `id="`+id+`"`) || !strings.Contains(body, `id="`+id+`-sum"`) {
				t.Errorf("system page missing %s", id)
			}
		}
	}
	for _, want := range []string{`data-page="system"`, "Daily (5 min average)", "Weekly (30 min average)",
		"Monthly (2 h average, 30 days)", "Collecting data…"} {
		if !strings.Contains(body, want) {
			t.Errorf("system page missing %q", want)
		}
	}
	for _, p := range []string{"/", "/network", "/clients", "/system", "/settings"} {
		body := e.do(httptest.NewRequest("GET", p, nil), c).Body.String()
		i, j, k := strings.Index(body, `href="/clients"`), strings.Index(body, `href="/system"`), strings.Index(body, `href="/settings"`)
		if j < 0 || !(i < j && j < k) || !strings.Contains(body, `<span class="sr">System</span>`) {
			t.Errorf("%s: System nav entry missing or misplaced", p)
		}
	}
}

func TestHomeWANSectionHidden(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	body := e.do(httptest.NewRequest("GET", "/", nil), c).Body.String()
	if !strings.Contains(body, `id="wan-section" hidden`) {
		t.Fatal("wan section should be hidden")
	}
	if !strings.Contains(body, `id="wan-status" hidden`) {
		t.Fatal("wan status should be hidden")
	}
	e.st.SetSettings(stats.SettingsInput{WAN: ptr("wan_eth1")})
	col := stats.NewCollector(&stubClient{step: 100}, e.st, func(stats.Persisted) error { return nil }, time.Second, time.Hour, nil, nil)
	col.Tick(context.Background())
	body = e.do(httptest.NewRequest("GET", "/", nil), c).Body.String()
	if strings.Contains(body, `id="wan-section" hidden`) || !strings.Contains(body, `id="wan-section"`) {
		t.Fatal("wan section should be visible")
	}
	if strings.Contains(body, `id="wan-status" hidden`) || !strings.Contains(body, `id="wan-status"`) {
		t.Fatal("wan status should be visible")
	}
}

func TestSettingsPagePrefilled(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	e.st.SetSettings(stats.SettingsInput{WAN: ptr("wan_eth1, lte1")})
	body := e.do(httptest.NewRequest("GET", "/settings", nil), c).Body.String()
	if !strings.Contains(body, `value="wan_eth1, lte1"`) || !strings.Contains(body, `id="settings-msg"`) {
		t.Fatal("settings form not prefilled")
	}
}

func TestClientsPage(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	w := e.do(httptest.NewRequest("GET", "/clients", nil), c)
	body := w.Body.String()
	if w.Code != 200 {
		t.Fatalf("%d", w.Code)
	}
	for _, want := range []string{`data-page="clients"`, "Wired clients", "Wireless clients",
		`id="wired-empty"`, "No Wired Clients", `id="wireless-empty"`, "No Wireless Clients",
		`id="wired-count"`, `id="wireless-count"`, `id="stale-banner"`, "<th>Wi-Fi</th>",
		"Downloaded (30d)", "Uploaded (30d)"} {
		if !strings.Contains(body, want) {
			t.Errorf("clients page missing %q", want)
		}
	}
	if strings.Count(body, "<th>Wi-Fi</th>") != 1 {
		t.Error("Wi-Fi column should appear only in the wireless table")
	}
	for _, h := range []string{"<th>Client Details</th><th>IP</th><th>Status</th><th>Interface</th>"} {
		if strings.Count(body, h) != 2 {
			t.Errorf("both tables need %q", h)
		}
	}
	if strings.Contains(body, "<th>Name</th>") {
		t.Error("Name column must be renamed to Client Details")
	}
}

func TestClientsIcon(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	body := e.do(httptest.NewRequest("GET", "/clients", nil), c).Body.String()
	// menu link and page title both use the icon
	if n := strings.Count(body, `class="ico-router"`); n != 2 {
		t.Errorf("router icon count %d", n)
	}
	if strings.Contains(body, `circle cx="9" cy="8"`) {
		t.Error("old people icon still used")
	}
}

func TestHomeClientsTile(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	body := e.do(httptest.NewRequest("GET", "/", nil), c).Body.String()
	for _, want := range []string{`id="clients-wired"`, `id="clients-wireless"`, `href="/clients"`, "Connected clients"} {
		if !strings.Contains(body, want) {
			t.Errorf("home missing %q", want)
		}
	}
}

func TestSettingsPageWirelessPrefilled(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	e.st.SetSettings(stats.SettingsInput{Wireless: ptr(`ether3_ap, "<x>"`)})
	body := e.do(httptest.NewRequest("GET", "/settings", nil), c).Body.String()
	for _, want := range []string{`id="wireless-input"`, `value="ether3_ap, &#34;&lt;x&gt;&#34;"`,
		`id="wireless-form"`, `id="wireless-msg"`, `id="wireless-warn"`, "Wireless Access Point interfaces"} {
		if !strings.Contains(body, want) {
			t.Errorf("settings missing %q", want)
		}
	}
	if strings.Contains(body, `"<x>"`) {
		t.Error("wireless value not escaped")
	}
}

func TestLoginPage(t *testing.T) {
	e := newEnv(t)
	w := e.do(httptest.NewRequest("GET", "/login", nil), nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `name="username"`) || !strings.Contains(w.Body.String(), `name="password"`) {
		t.Fatalf("%d", w.Code)
	}
	r := httptest.NewRequest("POST", "/login", strings.NewReader(url.Values{"username": {"admin"}, "password": {"nope"}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w = e.do(r, nil)
	if w.Code != 401 || len(w.Result().Cookies()) != 0 || !strings.Contains(w.Body.String(), `class="error"`) {
		t.Fatalf("bad login: %d %v", w.Code, w.Result().Cookies())
	}
}

func TestLogout(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	r := httptest.NewRequest("POST", "/logout", nil)
	w := e.do(r, c)
	if w.Code != 303 || w.Header().Get("Location") != "/login" {
		t.Fatalf("%d %s", w.Code, w.Header().Get("Location"))
	}
	if w := e.do(httptest.NewRequest("GET", "/api/dashboard", nil), c); w.Code != 401 {
		t.Fatalf("session survived logout: %d", w.Code)
	}
}

func TestStatic(t *testing.T) {
	e := newEnv(t)
	for p, ct := range map[string]string{"/static/app.css": "text/css", "/static/app.js": "javascript", "/static/logs.js": "javascript", "/static/logs.css": "text/css"} {
		w := e.do(httptest.NewRequest("GET", p, nil), nil)
		if w.Code != 200 || !strings.Contains(w.Header().Get("Content-Type"), ct) {
			t.Errorf("%s: %d %s", p, w.Code, w.Header().Get("Content-Type"))
		}
	}
}

func TestAppJSHasSystemRenderer(t *testing.T) {
	e := newEnv(t)
	body := e.do(httptest.NewRequest("GET", "/static/app.js", nil), nil).Body.String()
	for _, want := range []string{"'/api/system/history'", "renderSystem", "drawHistory", "renderWANStatus", "fmtDur"} {
		if !strings.Contains(body, want) {
			t.Errorf("app.js missing %s", want)
		}
	}
	css := e.do(httptest.NewRequest("GET", "/static/app.css", nil), nil).Body.String()
	for _, want := range []string{".hist-grid", ".hist-chart", ".wan-grid", ".wan-item", ".chip.bad"} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css missing %s", want)
		}
	}
}

func (e *env) loginAs(pw string) int {
	r := httptest.NewRequest("POST", "/login", strings.NewReader(url.Values{"username": {"admin"}, "password": {pw}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return e.do(r, nil).Code
}

func TestLoginThrottle(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 5; i++ {
		if c := e.loginAs("bad"); c != 401 {
			t.Fatalf("attempt %d: %d", i, c)
		}
	}
	if c := e.loginAs("pw"); c != 429 {
		t.Fatalf("6th attempt with correct creds: %d", c)
	}
	e.now = e.now.Add(14 * time.Minute)
	if c := e.loginAs("pw"); c != 429 {
		t.Fatalf("inside window: %d", c)
	}
	e.now = e.now.Add(2 * time.Minute)
	if c := e.loginAs("pw"); c != 303 {
		t.Fatalf("after window: %d", c)
	}
}

func TestLoginSuccessResetsCounter(t *testing.T) {
	e := newEnv(t)
	for round := 0; round < 3; round++ {
		for i := 0; i < 4; i++ {
			if c := e.loginAs("bad"); c != 401 {
				t.Fatalf("%d", c)
			}
		}
		if c := e.loginAs("pw"); c != 303 {
			t.Fatalf("round %d success: %d", round, c)
		}
	}
}

func TestLimiterBounded(t *testing.T) {
	now := time.Now()
	l := newLimiter(func() time.Time { return now }, 0)
	for i := 0; i < 5000; i++ {
		l.fail(fmt.Sprintf("10.0.%d.%d", i/250, i%250))
	}
	if n := l.size(); n > maxLimiterEntries {
		t.Fatalf("entries %d", n)
	}
}
func ptr(s string) *string { return &s }

// TestStaticAssetBudget guards the embedded asset sizes (hEX S has little RAM/flash).
func TestStaticAssetBudget(t *testing.T) {
	e := newEnv(t)
	for p, max := range map[string]int{"/static/app.js": 30720, "/static/app.css": 17408, "/static/logs.js": 4096, "/static/logs.css": 2048} {
		w := e.do(httptest.NewRequest("GET", p, nil), nil)
		if w.Code != 200 {
			t.Fatalf("%s: %d", p, w.Code)
		}
		if n := w.Body.Len(); n > max {
			t.Errorf("%s is %d bytes; budget %d", p, n, max)
		}
	}
}

func TestNetworkHistoryJSON(t *testing.T) {
	e := newEnv(t)
	if w := e.do(httptest.NewRequest("GET", "/api/network/history", nil), nil); w.Code != 401 {
		t.Fatalf("unauthenticated: %d", w.Code)
	}
	c := e.login(t)
	w := e.do(httptest.NewRequest("GET", "/api/network/history", nil), c)
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %q", w.Code, w.Header().Get("Cache-Control"))
	}
	m := decode(t, w).(map[string]any)
	if got := strings.Join(keys(m), ","); got != "daily,dailyPeak,monthly,monthlyPeak,stale,updatedAt" {
		t.Fatalf("keys %s", got)
	}
	for name, sw := range map[string][2]float64{"daily": {300, 86400}, "monthly": {7200, 2592000}, "dailyPeak": {300, 86400}, "monthlyPeak": {7200, 2592000}} {
		g := m[name].(map[string]any)
		if got := strings.Join(keys(g), ","); got != "series,step,window" || g["step"].(float64) != sw[0] || g["window"].(float64) != sw[1] {
			t.Fatalf("%s: %v", name, g)
		}
		series := g["series"].([]any)
		var got []string
		for _, s := range series {
			got = append(got, s.(map[string]any)["name"].(string))
		}
		if strings.Join(got, ",") != "ether2,ether3_ap,wan_eth1" {
			t.Fatalf("%s names %v", name, got)
		}
		wan := series[2].(map[string]any)
		pts := wan["points"].([]any)
		if len(pts) != 1 {
			t.Fatalf("%s points %v", name, pts)
		}
		p := pts[0].(map[string]any)
		if strings.Join(keys(p), ",") != "in,out,t" || p["in"].(float64) != 800000 || p["out"].(float64) != 400000 {
			t.Fatalf("%s point %v", name, p) // 1 MB / 10 s = 800 kbps IN, half OUT (one sample: peak = average)
		}
	}
}

func TestNetworkPageHasTrafficGraphs(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	body := e.do(httptest.NewRequest("GET", "/network", nil), c).Body.String()
	for _, want := range []string{`id="net-daily"`, `id="net-monthly"`, `id="net-daily-tg"`, `id="net-monthly-tg"`,
		`id="net-dailyPeak"`, `id="net-monthlyPeak"`, `id="net-dailyPeak-tg"`, `id="net-monthlyPeak-tg"`,
		`role="group" aria-label="Interfaces shown in the 24 hours average graph"`, `role="group" aria-label="Interfaces shown in the 30 days average graph"`,
		`role="group" aria-label="Interfaces shown in the 24 hours peak graph"`, `role="group" aria-label="Interfaces shown in the 30 days peak graph"`,
		"Traffic (5 min average) · last 24 hours", "Traffic (2 h average) · last 30 days",
		"Peak traffic (95th percentile) · last 24 hours", "Peak traffic (top 5 min in 2 h) · last 30 days",
		"Collecting data…", `id="ifaces"`} {
		if !strings.Contains(body, want) {
			t.Errorf("network page missing %q", want)
		}
	}
	// order: 24 h average, 24 h peak, 30 d average, 30 d peak, then the table
	prev := -1
	for _, id := range []string{`id="net-daily"`, `id="net-dailyPeak"`, `id="net-monthly"`, `id="net-monthlyPeak"`, `id="ifaces"`} {
		i := strings.Index(body, id)
		if i < prev {
			t.Errorf("%s out of order", id)
		}
		prev = i
	}
}

func TestNetworkHistoryEmptySeriesNotNull(t *testing.T) {
	e := newEnv(t)
	e.st = stats.NewState() // no ticks, no graphed interfaces
	e.h = newHandler(e.st, auth.New("admin", "pw", 24*time.Hour, nil), func() error { return nil }, slog.New(slog.NewTextHandler(io.Discard, nil)), newLimiter(func() time.Time { return e.now }, 0), func() time.Time { return e.clk }, e.poll, e.logs)
	c := e.login(t)
	body := e.do(httptest.NewRequest("GET", "/api/network/history", nil), c).Body.String()
	if n := strings.Count(body, `"series":[]`); n != 4 {
		t.Fatalf(`want "series":[] for all 4 graphs, got %d in %s`, n, body)
	}
}

func TestAppJSHasNetworkRenderer(t *testing.T) {
	e := newEnv(t)
	js := e.do(httptest.NewRequest("GET", "/static/app.js", nil), nil).Body.String()
	for _, want := range []string{"'/api/network/history'", "renderNetHistory", "aria-pressed", "network: renderNetHistory", "'dailyPeak'", "'monthlyPeak'"} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js missing %s", want)
		}
	}
	css := e.do(httptest.NewRequest("GET", "/static/app.css", nil), nil).Body.String()
	for _, want := range []string{".toggles", ".tog", ".sw.dash"} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css missing %s", want)
		}
	}
}

// Every page tells app.js the POLL_INTERVAL so the UI refreshes at the
// same rate the backend polls the router.
func TestPagesCarryPollInterval(t *testing.T) {
	for _, tc := range []struct {
		poll time.Duration
		want string
	}{
		{5 * time.Second, `data-poll-ms="5000"`},
		{time.Second, `data-poll-ms="1000"`},
		{1500 * time.Millisecond, `data-poll-ms="1500"`},
	} {
		e := newEnvPoll(t, tc.poll)
		c := e.login(t)
		for _, p := range []string{"/", "/network", "/clients", "/system", "/settings"} {
			body := e.do(httptest.NewRequest("GET", p, nil), c).Body.String()
			if !strings.Contains(body, tc.want) {
				t.Errorf("poll %v %s: missing %s", tc.poll, p, tc.want)
			}
		}
	}
}

func TestNextRefresh(t *testing.T) {
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	ms := time.Millisecond
	for _, tc := range []struct {
		name    string
		poll    time.Duration
		updated time.Time
		now     time.Time
		want    time.Duration
	}{
		{"5s fresh", 5 * time.Second, at, at, 5250 * ms},
		{"5s mid", 5 * time.Second, at, at.Add(2 * time.Second), 3250 * ms},
		{"5s due", 5 * time.Second, at, at.Add(5200 * ms), 250 * ms},
		{"5s slow tick", 5 * time.Second, at, at.Add(7 * time.Second), 250 * ms},
		{"5s stale", 5 * time.Second, at, at.Add(time.Minute), 5 * time.Second},
		{"5s no data", 5 * time.Second, time.Time{}, at, 5 * time.Second},
		{"5s future", 5 * time.Second, at.Add(time.Hour), at, 5250 * ms},
		{"1s fresh", time.Second, at, at, 1250 * ms},
		{"1s mid", time.Second, at, at.Add(400 * ms), 850 * ms},
		{"1s due", time.Second, at, at.Add(1100 * ms), 250 * ms},
		{"1s stale", time.Second, at, at.Add(10 * time.Second), time.Second},
		{"1s no data", time.Second, time.Time{}, at, time.Second},
		{"400ms fresh", 400 * ms, at, at, 500 * ms},
	} {
		if got := nextRefresh(tc.updated, tc.now, tc.poll); got != tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}

// /api/dashboard tells the browser when the next snapshot is expected.
func TestDashboardNextRefreshMs(t *testing.T) {
	for _, tc := range []struct {
		poll    time.Duration
		advance time.Duration
		want    float64
	}{
		{5 * time.Second, 0, 5250},
		{5 * time.Second, 3 * time.Second, 2250},
		{time.Second, 0, 1250},
		{time.Second, 600 * time.Millisecond, 650},
	} {
		e := newEnvPoll(t, tc.poll)
		c := e.login(t)
		e.clk = e.clk.Add(tc.advance)
		var d map[string]any
		w := e.do(httptest.NewRequest("GET", "/api/dashboard", nil), c)
		if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil {
			t.Fatal(err)
		}
		if got := d["nextRefreshMs"]; got != tc.want {
			t.Errorf("poll %v +%v: nextRefreshMs %v want %v", tc.poll, tc.advance, got, tc.want)
		}
	}
}

// app.js takes its refresh interval from the page (POLL_INTERVAL) and the
// timing hint from /api/dashboard instead of a hardcoded 5 s.
func TestAppJSFollowsPollInterval(t *testing.T) {
	e := newEnv(t)
	js := e.do(httptest.NewRequest("GET", "/static/app.js", nil), nil).Body.String()
	for _, want := range []string{"data-poll-ms", "nextRefreshMs", "setTimeout(cycle"} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js missing %s", want)
		}
	}
	for _, bad := range []string{"POLL_MS = 5000", "POINTS = 24"} {
		if strings.Contains(js, bad) {
			t.Errorf("app.js still hardcodes %s", bad)
		}
	}
}

// updatedAt has millisecond precision so the browser can tell two snapshots
// apart even when they land in the same second (POLL_INTERVAL=1s).
func TestDashboardUpdatedAtMillis(t *testing.T) {
	e := newEnvPoll(t, time.Second)
	e.clk = e.clk.Add(123 * time.Millisecond)
	e.col.Tick(context.Background())
	c := e.login(t)
	m := decode(t, e.do(httptest.NewRequest("GET", "/api/dashboard", nil), c)).(map[string]any)
	got, _ := m["updatedAt"].(string)
	ts, err := time.Parse(time.RFC3339Nano, got)
	if err != nil || !ts.Equal(e.clk) || !regexp.MustCompile(`T\d\d:\d\d:\d\d\.123`).MatchString(got) {
		t.Fatalf("updatedAt %q (%v), want %v with ms", got, err, e.clk)
	}
}

// After the retention check clears an old LastDown, "never" would be false:
// the WAN tile says there was no outage in the retained 30 days instead.
func TestAppJSWANNoRecentOutage(t *testing.T) {
	e := newEnv(t)
	js := e.do(httptest.NewRequest("GET", "/static/app.js", nil), nil).Body.String()
	if !strings.Contains(js, "'none in 30 days'") {
		t.Error("app.js missing 'none in 30 days'")
	}
	if strings.Contains(js, "|| 'never'") {
		t.Error("app.js still shows 'never' for an empty last down")
	}
}

func TestFmtUptime(t *testing.T) {
	for _, c := range []struct {
		in   time.Duration
		want string
	}{
		{0, "0 days 00:00:00"},
		{59*time.Second + 600*time.Millisecond, "0 days 00:01:00"},
		{1*time.Hour + 46*time.Minute + 58*time.Second, "0 days 01:46:58"},
		{24 * time.Hour, "1 day 00:00:00"},
		{237*time.Hour + 53*time.Minute + 36*time.Second, "9 days 21:53:36"},
		{365*24*time.Hour + 12*time.Hour + 34*time.Minute + 24*time.Second, "365 days 12:34:24"},
		{-time.Second, "0 days 00:00:00"},
	} {
		if got := fmtUptime(c.in); got != c.want {
			t.Errorf("fmtUptime(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}

// A device with two DHCP leases (moved to another network) is listed twice
// on the Clients page but counted once on the dashboard.
func TestDashboardCountsDevicesOnce(t *testing.T) {
	d := buildDashboard(stats.Snapshot{Clients: []stats.ClientView{
		{MAC: "AA:01", IP: "12.0.1.235"}, {MAC: "AA:01", IP: "12.0.20.249"},
		{MAC: "AA:02", IP: "12.0.1.2"}, {MAC: "AA:03", Wireless: true}, {MAC: "AA:03", Wireless: true},
	}}, time.Now())
	if d.Clients.Wired != 2 || d.Clients.Wireless != 1 {
		t.Fatalf("%+v", d.Clients)
	}
	v := buildClients(stats.Snapshot{Clients: []stats.ClientView{{MAC: "AA:01"}, {MAC: "AA:01"}}})
	if len(v.Wired) != 2 {
		t.Fatalf("clients page rows %d", len(v.Wired))
	}
}

func TestClientStatsPage(t *testing.T) {
	e := newEnv(t)
	if w := e.do(httptest.NewRequest("GET", "/client_stats/aabbcc000001", nil), nil); w.Code != 303 || w.Header().Get("Location") != "/login" {
		t.Fatalf("unauthenticated: %d %s", w.Code, w.Header().Get("Location"))
	}
	c := e.login(t)
	w := e.do(httptest.NewRequest("GET", "/client_stats/AA:BB:CC:00:00:01", nil), c)
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("%d %s", w.Code, w.Header().Get("Content-Type"))
	}
	body := w.Body.String()
	for _, want := range []string{`data-page="client_stats"`, `data-client-id="aabbcc000001"`,
		`<a href="/clients" class="active" aria-current="page">`, `id="client-tile"`, `id="client-hist"`,
		"Traffic (2 h average) · last 30 days", "Client details - MikroArm5", `href="/clients">← Clients</a>`} {
		if !strings.Contains(body, want) {
			t.Errorf("client stats page missing %q", want)
		}
	}
	if n := strings.Count(body, `class="ico-router"`); n != 2 {
		t.Errorf("clients icon count %d", n)
	}
	if strings.Contains(body, "style=") {
		t.Error("inline style attribute is blocked by the CSP")
	}
}

func TestClientStatsPageNotFound(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	for _, id := range []string{"zz", "ffffffffffff"} {
		w := e.do(httptest.NewRequest("GET", "/client_stats/"+id, nil), c)
		if w.Code != 404 {
			t.Fatalf("%s: %d", id, w.Code)
		}
		body := w.Body.String()
		if !strings.Contains(body, "Client not found") {
			t.Errorf("%s: no not-found message", id)
		}
		for _, bad := range []string{"data-client-id", "client-tile", "client-hist"} {
			if strings.Contains(body, bad) {
				t.Errorf("%s: page has %q", id, bad)
			}
		}
	}
}

func TestClientsPageTip(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	body := e.do(httptest.NewRequest("GET", "/clients", nil), c).Body.String()
	if !strings.Contains(body, `<p class="tip">Click selected Client record to see more details</p>`) {
		t.Error("clients page has no tip")
	}
	if strings.Contains(body, "data-client-id") {
		t.Error("clients page must not carry a client id")
	}
}
