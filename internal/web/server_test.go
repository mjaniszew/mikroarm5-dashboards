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
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/auth"
	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros"
	"github.com/mjaniszew/mikroarm5-dashboards/internal/stats"
)

type stubClient struct{ step uint64 }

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
	return []routeros.Interface{
		{Name: "wan_eth1", Type: "ether", Running: true, RxBytes: n, TxBytes: n / 2},
		{Name: "ether2", Type: "ether", Running: true, RxBytes: n, TxBytes: n},
	}, nil
}
func (s *stubClient) Identity(context.Context) (string, error) { return "hEXer", nil }
func (s *stubClient) Clients(context.Context) (routeros.ClientData, error) {
	return routeros.ClientData{}, nil
}

type env struct {
	now     time.Time // fake clock for the login limiter
	h       http.Handler
	st      *stats.State
	persist int
	perr    error
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{st: stats.NewState()}
	clk := time.Date(2026, 1, 1, 12, 0, 0, 0, time.Local)
	now := func() time.Time { return clk }
	col := stats.NewCollector(&stubClient{}, e.st, func(stats.Persisted) error { return nil }, time.Second, time.Hour, now, nil)
	col.Tick(context.Background())
	clk = clk.Add(10 * time.Second)
	col.Tick(context.Background())
	m := auth.New("admin", "pw", 24*time.Hour, nil)
	e.now = clk
	lim := newLimiter(func() time.Time { return e.now }, 0)
	e.h = newHandler(e.st, m, func() error { e.persist++; return e.perr }, slog.New(slog.NewTextHandler(io.Discard, nil)), lim)
	return e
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
	for _, p := range []string{"/api/dashboard", "/api/interfaces", "/api/settings"} {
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
	want := "board,cpu,cpuCount,disk,identity,lastError,memory,stale,temperatureC,totalRxBps,totalTxBps,updatedAt,uptime,version,wan"
	if got := strings.Join(keys(m), ","); got != want {
		t.Fatalf("keys %s", got)
	}
	if m["identity"] != "hEXer" || m["board"] != "hEX S" || m["version"] != "7.25.3" || m["uptime"] != "1h46m58s" {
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
	if got := strings.Join(keys(wan), ","); got != "interfaces,rxBps,txBps,unknown" {
		t.Fatalf("wan keys %s", got)
	}
	if len(wan["interfaces"].([]any)) != 1 || len(wan["unknown"].([]any)) != 1 {
		t.Fatalf("%v", wan)
	}
}

func TestInterfacesJSON(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	w := e.do(httptest.NewRequest("GET", "/api/interfaces", nil), c)
	arr := decode(t, w).([]any)
	if len(arr) != 2 {
		t.Fatalf("%v", arr)
	}
	first := arr[0].(map[string]any)
	if got := strings.Join(keys(first), ","); got != "name,physical,running,rx30d,rxBps,tx30d,txBps,type" {
		t.Fatalf("keys %s", got)
	}
	if first["name"] != "ether2" || arr[1].(map[string]any)["name"] != "wan_eth1" {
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
	for _, p := range []string{"/", "/network", "/settings"} {
		w := e.do(httptest.NewRequest("GET", p, nil), nil)
		if w.Code != 303 || w.Header().Get("Location") != "/login" {
			t.Errorf("%s: %d %s", p, w.Code, w.Header().Get("Location"))
		}
	}
}

func TestPagesAuthedActiveNav(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	cases := []struct{ path, active, marker string }{
		{"/", `href="/"`, `id="cpu"`},
		{"/network", `href="/network"`, `id="ifaces"`},
		{"/settings", `href="/settings"`, `id="wan-input"`},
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

func TestHomeWANSectionHidden(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	body := e.do(httptest.NewRequest("GET", "/", nil), c).Body.String()
	if !strings.Contains(body, `id="wan-section" hidden`) {
		t.Fatal("wan section should be hidden")
	}
	e.st.SetSettings(stats.SettingsInput{WAN: ptr("wan_eth1")})
	col := stats.NewCollector(&stubClient{step: 100}, e.st, func(stats.Persisted) error { return nil }, time.Second, time.Hour, nil, nil)
	col.Tick(context.Background())
	body = e.do(httptest.NewRequest("GET", "/", nil), c).Body.String()
	if strings.Contains(body, `id="wan-section" hidden`) || !strings.Contains(body, `id="wan-section"`) {
		t.Fatal("wan section should be visible")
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
	for p, ct := range map[string]string{"/static/app.css": "text/css", "/static/app.js": "javascript"} {
		w := e.do(httptest.NewRequest("GET", p, nil), nil)
		if w.Code != 200 || !strings.Contains(w.Header().Get("Content-Type"), ct) {
			t.Errorf("%s: %d %s", p, w.Code, w.Header().Get("Content-Type"))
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
