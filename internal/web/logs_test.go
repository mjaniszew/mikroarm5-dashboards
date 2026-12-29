package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros"
)

func sampleLogs() []routeros.LogEntry {
	return []routeros.LogEntry{
		{ID: "*1", Time: "2026-12-29 10:00:00", Topics: []string{"system", "info", "account"}, Message: "user admin logged in from 12.0.0.1 via winbox"},
		{ID: "*2", Time: "2026-12-29 10:01:00", Topics: []string{"dhcp", "info"}, Message: "lan-dhcp assigned 12.0.1.10"},
		{ID: "*3", Time: "2026-12-29 10:02:00", Topics: []string{"system", "error", "critical"}, Message: "Login failure for user admin from 12.0.0.1 via ssh"},
		{ID: "*4", Time: "2026-12-29 10:03:00", Topics: []string{"firewall", "warning"}, Message: "input: in:wan_eth1"},
	}
}

func getLogs(t *testing.T, e *env, c *http.Cookie, q string) (int, map[string]any) {
	t.Helper()
	w := e.do(httptest.NewRequest("GET", "/api/logs?q="+url.QueryEscape(q), nil), c)
	m, _ := decode(t, w).(map[string]any)
	return w.Code, m
}

func logIDs(m map[string]any) []string {
	got := []string{}
	for _, l := range m["logs"].([]any) {
		got = append(got, l.(map[string]any)["id"].(string))
	}
	return got
}

func TestLogsJSON(t *testing.T) {
	e := newEnv(t)
	e.logs.entries = sampleLogs()
	code, m := getLogs(t, e, e.login(t), "")
	if code != 200 {
		t.Fatalf("code %d", code)
	}
	logs := m["logs"].([]any)
	if strings.Join(logIDs(m), ",") != "*1,*2,*3,*4" {
		t.Fatalf("order %v", logIDs(m))
	}
	first := logs[0].(map[string]any)
	if first["time"] != "2026-12-29 10:00:00" || first["topics"] != "system, info, account" ||
		first["message"] != "user admin logged in from 12.0.0.1 via winbox" || first["level"] != "" {
		t.Errorf("first %v", first)
	}
	if l := logs[2].(map[string]any)["level"]; l != "error" {
		t.Errorf("error level %v", l)
	}
	if l := logs[3].(map[string]any)["level"]; l != "warning" {
		t.Errorf("warning level %v", l)
	}
	if _, ok := m["nextRefreshMs"].(float64); !ok {
		t.Error("nextRefreshMs missing")
	}
	if m["total"] != 4.0 || m["truncated"] != false {
		t.Errorf("total/truncated %v %v", m["total"], m["truncated"])
	}
}

func TestLogsFilterContainsMessageOnly(t *testing.T) {
	e := newEnv(t)
	e.logs.entries = sampleLogs()
	c := e.login(t)
	for q, want := range map[string][]string{
		"12.0.0.1":   {"*1", "*3"},
		"LOGIN":      {"*3"}, // case-insensitive
		"dhcp":       {"*2"},
		"account":    {},     // topics are not searched
		"10:00":      {},     // time is not searched
		"  12.0.1. ": {"*2"}, // trimmed
	} {
		code, m := getLogs(t, e, c, q)
		if code != 200 {
			t.Fatalf("q=%q: %d", q, code)
		}
		if got := logIDs(m); strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("q=%q: got %v want %v", q, got, want)
		}
		if m["total"] != 4.0 {
			t.Errorf("q=%q: total %v, want unfiltered count 4", q, m["total"])
		}
	}
}

func TestLogsFreshEveryRequest(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	e.logs.entries = sampleLogs()[:1]
	getLogs(t, e, c, "")
	e.logs.entries = sampleLogs()
	_, m := getLogs(t, e, c, "")
	if len(logIDs(m)) != 4 || e.logs.calls != 2 {
		t.Fatalf("not refetched: %d logs, %d calls", len(logIDs(m)), e.logs.calls)
	}
}

func TestLogsCapKeepsNewest(t *testing.T) {
	e := newEnv(t)
	for i := range maxLogs + 10 {
		e.logs.entries = append(e.logs.entries, routeros.LogEntry{ID: fmt.Sprint(i), Message: "m"})
	}
	_, m := getLogs(t, e, e.login(t), "")
	ids := logIDs(m)
	if len(ids) != maxLogs || ids[0] != "10" || ids[len(ids)-1] != fmt.Sprint(maxLogs+9) || m["truncated"] != true {
		t.Fatalf("len %d first %v truncated %v", len(ids), ids[0], m["truncated"])
	}
}

func TestLogsRouterError(t *testing.T) {
	e := newEnv(t)
	e.logs.err = errors.New("routeros: GET /log: connection refused")
	code, m := getLogs(t, e, e.login(t), "")
	if code != http.StatusBadGateway || !strings.Contains(fmt.Sprint(m["error"]), "connection refused") {
		t.Fatalf("%d %v", code, m)
	}
}

func TestLogsBadQuery(t *testing.T) {
	e := newEnv(t)
	if code, m := getLogs(t, e, e.login(t), strings.Repeat("x", 201)); code != 400 || m["error"] == nil {
		t.Errorf("long q: %d %v", code, m)
	}
	if e.logs.calls != 0 {
		t.Error("router queried for a rejected request")
	}
}

func TestLogsUnauthenticatedSkipsRouter(t *testing.T) {
	e := newEnv(t)
	if w := e.do(httptest.NewRequest("GET", "/api/logs", nil), nil); w.Code != 401 {
		t.Errorf("unauthenticated: %d", w.Code)
	}
	if e.logs.calls != 0 {
		t.Error("router queried for an unauthenticated request")
	}
}

func TestLogsEmptyIsArray(t *testing.T) {
	e := newEnv(t)
	w := e.do(httptest.NewRequest("GET", "/api/logs", nil), e.login(t))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"logs":[]`) {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

func TestLogsPage(t *testing.T) {
	e := newEnv(t)
	w := e.do(httptest.NewRequest("GET", "/logs", nil), e.login(t))
	if w.Code != 200 {
		t.Fatalf("code %d", w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{
		`data-page="logs"`, `<title>Logs - MikroArm5 Dashboards</title>`, `<h2>Logs</h2>`,
		`id="logs-search"`, `type="search"`, `maxlength="200"`,
		`<th>Time</th><th>Topics</th><th>Message</th>`, `id="logs-wrap"`, `id="logs-body"`, `id="logs-empty"`,
		`id="logs-banner"`, `id="logs-count"`, `<script src="/static/logs.js"></script>`,
		`<link rel="stylesheet" href="/static/logs.css">`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("logs page missing %q", want)
		}
	}
	// the page title in the header uses the logs icon
	if !strings.Contains(body, `<h1 class="page-title"><svg class="ico ico-logs"`) {
		t.Error("page title icon is not the logs icon")
	}
	// logs.js must load before app.js so its feed is registered first
	if strings.Index(body, "/static/logs.js") > strings.Index(body, "/static/app.js") {
		t.Error("logs.js must come before app.js")
	}
	if e.logs.calls != 0 {
		t.Error("page render must not query the router log")
	}
}

func TestLogsMenuOnEveryPage(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	for _, p := range []string{"/", "/network", "/clients", "/system", "/settings", "/logs"} {
		body := e.do(httptest.NewRequest("GET", p, nil), c).Body.String()
		item := `<a href="/logs"`
		if !strings.Contains(body, item) || !strings.Contains(body, `<span class="sr">Logs</span>`) {
			t.Errorf("%s: logs menu item missing", p)
		}
		// icon: documents with "log" written on them
		if !strings.Contains(body, `<text class="ico-text"`) || !strings.Contains(body, `>log</text>`) {
			t.Errorf("%s: logs icon missing", p)
		}
		// menu order: ... System, Logs, Settings
		if !(strings.Index(body, `href="/system"`) < strings.Index(body, item) && strings.Index(body, item) < strings.Index(body, `href="/settings"`)) {
			t.Errorf("%s: logs menu item not between System and Settings", p)
		}
		if p != "/logs" && (strings.Contains(body, "/static/logs.js") || strings.Contains(body, "/static/logs.css")) {
			t.Errorf("%s: logs assets loaded outside the logs page", p)
		}
	}
}

func TestLogsJS(t *testing.T) {
	e := newEnv(t)
	w := e.do(httptest.NewRequest("GET", "/static/logs.js", nil), nil)
	if w.Code != 200 {
		t.Fatalf("logs.js: %d", w.Code)
	}
	js := w.Body.String()
	for _, want := range []string{"M5_FEEDS", "/api/logs?q=", "logs-search", "scrollHeight", "data-id", "textContent", "No matching logs"} {
		if !strings.Contains(js, want) {
			t.Errorf("logs.js missing %q", want)
		}
	}
	if strings.Contains(js, "innerHTML") {
		t.Error("logs.js must not use innerHTML: log messages are untrusted")
	}
	app := e.do(httptest.NewRequest("GET", "/static/app.js", nil), nil).Body.String()
	if !strings.Contains(app, "window.M5_FEEDS") || !strings.Contains(app, "typeof f[0] === 'function'") {
		t.Error("app.js does not pick up page feeds with dynamic URLs")
	}
	css := e.do(httptest.NewRequest("GET", "/static/logs.css", nil), nil).Body.String()
	for _, want := range []string{`body[data-page="logs"]`, ".logs-wrap", "position: sticky"} {
		if !strings.Contains(css, want) {
			t.Errorf("logs.css missing %q", want)
		}
	}
	if app := e.do(httptest.NewRequest("GET", "/static/app.css", nil), nil).Body.String(); !strings.Contains(app, ".ico-text") {
		t.Error("app.css missing the menu icon text style")
	}
}
