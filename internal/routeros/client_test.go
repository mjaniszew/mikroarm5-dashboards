package routeros

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	tUser = "apiuser"
	tPass = "s3cret"
)

// fixtureServer serves the real scrubbed fixtures with basic auth.
// An override body of the form "<status>|<body>" (e.g. "400|{...}") replies
// with that status; a plain body replies 200.
func fixtureServer(t *testing.T, overrides map[string]string) *httptest.Server {
	t.Helper()
	return fixtureServerRec(t, overrides, nil)
}

// fixtureServerRec is fixtureServer with an optional recorder called for
// every authenticated request.
func fixtureServerRec(t *testing.T, overrides map[string]string, rec func(*http.Request)) *httptest.Server {
	t.Helper()
	files := map[string]string{
		"/rest/system/resource":                   "resource.json",
		"/rest/system/health":                     "health.json",
		"/rest/interface":                         "interface.json",
		"/rest/system/identity":                   "identity.json",
		"/rest/ip/dhcp-server/lease":              "lease.json",
		"/rest/ip/dhcp-server":                    "dhcp_server.json",
		"/rest/ip/arp":                            "arp.json",
		"/rest/interface/bridge/host":             "bridge_host.json",
		"/rest/interface/vlan":                    "vlan.json",
		"/rest/interface/wifi/registration-table": "wifi_reg.json",
		"/rest/ip/firewall/connection":            "connection.json",
		"/rest/tool/graphing/interface":           "graphing_interface.json",
		"/rest/ip/route":                          "route.json",
		"/rest/ip/dhcp-client":                    "dhcp_client.json",
		"/rest/system/clock":                      "clock.json",
		"/rest/ipv6/neighbor":                     "ipv6_neighbor.json",
		"/rest/log":                               "log.json",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || u != tUser || p != tPass {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":401,"message":"Unauthorized"}`))
			return
		}
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if rec != nil {
			rec(r)
		}
		if body, ok := overrides[r.URL.Path]; ok {
			if st, rest, found := strings.Cut(body, "|"); found && len(st) == 3 {
				if code, err := strconv.Atoi(st); err == nil {
					w.WriteHeader(code)
					body = rest
				}
			}
			_, _ = w.Write([]byte(body))
			return
		}
		f, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		b, err := os.ReadFile(filepath.Join("testdata", f))
		if err != nil {
			t.Errorf("read fixture: %v", err)
		}
		_, _ = w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newClient(srv *httptest.Server) *HTTPClient {
	return New(srv.URL+"/rest", tUser, tPass, false)
}

func TestResource(t *testing.T) {
	c := newClient(fixtureServer(t, nil))
	r, err := c.Resource(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if r.CPUCount != 2 || r.CPULoad != 0 || r.Version != "7.25.3" || r.Board != "hEX S" || r.Arch != "arm" {
		t.Errorf("unexpected resource: %+v", r)
	}
	if r.TotalMem != 536870912 || r.FreeMem != 444403712 || r.TotalHDD != 134217728 || r.FreeHDD != 108593152 {
		t.Errorf("unexpected memory: %+v", r)
	}
	if r.Uptime != time.Hour+49*time.Minute+15*time.Second {
		t.Errorf("uptime = %v", r.Uptime)
	}
}

func TestResourceMissingAndBadNumbers(t *testing.T) {
	c := newClient(fixtureServer(t, map[string]string{"/rest/system/resource": `{"version":"7"}`}))
	r, err := c.Resource(context.Background())
	if err != nil || r.CPULoad != 0 || r.TotalMem != 0 || r.Version != "7" {
		t.Errorf("missing fields: %+v %v", r, err)
	}
	c = newClient(fixtureServer(t, map[string]string{"/rest/system/resource": `{"cpu-load":"abc"}`}))
	if _, err := c.Resource(context.Background()); err == nil {
		t.Error("expected error for unparsable number")
	}
}

func TestHealth(t *testing.T) {
	c := newClient(fixtureServer(t, nil))
	h, err := c.Health(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if h.TemperatureC == nil || *h.TemperatureC != 53 {
		t.Errorf("temp = %v", h.TemperatureC)
	}
}

func TestHealthSelection(t *testing.T) {
	tests := []struct {
		name string
		body string
		want *float64
	}{
		{"none", `[]`, nil},
		{"voltage only", `[{"name":"voltage","type":"V","value":"23.7"}]`, ptr(0)},
		{"cpu preferred", `[{"name":"temperature","value":"40"},{"name":"cpu-temperature","value":"50"}]`, ptr(50)},
		{"temperature over other", `[{"name":"board-temperature1","value":"60"},{"name":"temperature","value":"41.5"}]`, ptr(41.5)},
		{"first containing", `[{"name":"voltage","value":"1"},{"name":"board-temperature1","value":"60"},{"name":"board-temperature2","value":"70"}]`, ptr(60)},
		{"skips unparseable", `[{"name":"cpu-temperature","value":"N/A"},{"name":"temperature","value":"41"}]`, ptr(41)},
		{"only unparseable", `[{"name":"cpu-temperature","value":"N/A"}]`, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newClient(fixtureServer(t, map[string]string{"/rest/system/health": tt.body}))
			h, err := c.Health(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if tt.name == "voltage only" {
				if h.TemperatureC != nil {
					t.Errorf("want nil, got %v", *h.TemperatureC)
				}
				return
			}
			if (tt.want == nil) != (h.TemperatureC == nil) || (tt.want != nil && *tt.want != *h.TemperatureC) {
				t.Errorf("got %v want %v", h.TemperatureC, tt.want)
			}
		})
	}
}

func ptr(f float64) *float64 { return &f }

func TestInterfaces(t *testing.T) {
	c := newClient(fixtureServer(t, nil))
	ifs, err := c.Interfaces(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]Interface{}
	for _, i := range ifs {
		by[i.Name] = i
	}
	if len(ifs) != 11 {
		t.Errorf("len = %d", len(ifs))
	}
	wan := by["wan_eth1"]
	if wan.RxBytes != 285402747 || wan.Type != "ether" || !wan.Physical() {
		t.Errorf("wan = %+v", wan)
	}
	if !by["lte1"].Physical() {
		t.Error("lte1 should be physical")
	}
	if by["lan_bridge"].Physical() || by["lo"].Physical() || by["vlan10"].Physical() {
		t.Error("bridge/lo/vlan must not be physical")
	}
	if wan.LinkDowns != 1 || wan.LastLinkDown != "2026-12-17 03:09:19" || wan.LastLinkUp != "2026-12-17 03:09:38" {
		t.Errorf("wan link fields = %+v", wan)
	}
	if e := by["ether3_ap"]; e.LinkDowns != 0 || e.LastLinkUp != "2026-12-11 18:52:27" || e.LastLinkDown != "" {
		t.Errorf("ether3 link fields = %+v", e)
	}
	if s := by["sfp1"]; s.LastLinkUp != "" || s.LastLinkDown != "" || s.LinkDowns != 0 {
		t.Errorf("sfp1 link fields = %+v", s)
	}
	if by["ether2_pihole"].TxBytes != 2489882 || !by["ether2_pihole"].Running || by["ether2_pihole"].Disabled {
		t.Errorf("ether2 = %+v", by["ether2_pihole"])
	}
}

func TestIdentity(t *testing.T) {
	c := newClient(fixtureServer(t, nil))
	n, err := c.Identity(context.Background())
	if err != nil || n != "hEXer" {
		t.Errorf("identity = %q %v", n, err)
	}
}

func TestParseUptime(t *testing.T) {
	tests := []struct {
		in      string
		want    time.Duration
		wantErr bool
	}{
		{"1h46m58s", time.Hour + 46*time.Minute + 58*time.Second, false},
		{"1w2d3h4m5s", 7*24*time.Hour + 2*24*time.Hour + 3*time.Hour + 4*time.Minute + 5*time.Second, false},
		{"0s", 0, false},
		{"", 0, false},
		{"5s250ms", 5*time.Second + 250*time.Millisecond, false},
		{"bad", 0, true},
		{"12", 0, true},
		{"1x", 0, true},
	}
	for _, tt := range tests {
		got, err := parseUptime(tt.in)
		if (err != nil) != tt.wantErr || got != tt.want {
			t.Errorf("parseUptime(%q) = %v, %v", tt.in, got, err)
		}
	}
}

func TestBasicAuthSentAndUnauthorized(t *testing.T) {
	srv := fixtureServer(t, nil)
	c := New(srv.URL+"/rest", tUser, "wrong", false)
	_, err := c.Identity(context.Background())
	if !errors.Is(err, ErrUnauthorized) {
		t.Errorf("err = %v", err)
	}
	// correct creds work => basic auth sent
	if _, err := newClient(srv).Identity(context.Background()); err != nil {
		t.Errorf("good creds failed: %v", err)
	}
}

func TestOnlyGET(t *testing.T) {
	var methods []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method)
		_, _ = w.Write([]byte(`{"name":"x"}`))
	}))
	defer srv.Close()
	_, _ = New(srv.URL+"/rest", "u", "p", false).Identity(context.Background())
	if len(methods) != 1 || methods[0] != http.MethodGet {
		t.Errorf("methods = %v", methods)
	}
}

func TestBadResponses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "identity") {
			w.WriteHeader(500)
			return
		}
		_, _ = w.Write([]byte("<html>not json</html>"))
	}))
	defer srv.Close()
	c := New(srv.URL+"/rest", "u", "p", false)
	if _, err := c.Identity(context.Background()); err == nil || errors.Is(err, ErrUnauthorized) {
		t.Errorf("500: %v", err)
	}
	if _, err := c.Resource(context.Background()); err == nil {
		t.Error("non-JSON resource should fail")
	}
	if _, err := c.Interfaces(context.Background()); err == nil {
		t.Error("non-JSON interfaces should fail")
	}
	if _, err := c.Health(context.Background()); err == nil {
		t.Error("non-JSON health should fail")
	}
}

func TestInterfacesRequestsProplist(t *testing.T) {
	var q string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q = r.URL.RawQuery
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()
	if _, err := New(srv.URL+"/rest", "u", "p", false).Interfaces(context.Background()); err != nil {
		t.Fatal(err)
	}
	if q != ".proplist=name,type,running,disabled,rx-byte,tx-byte,link-downs,last-link-up-time,last-link-down-time" {
		t.Errorf("query %q", q)
	}
}

func TestContextCancel(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := New(srv.URL+"/rest", "u", "p", false).Identity(ctx)
	if err == nil || time.Since(start) > 2*time.Second {
		t.Errorf("err=%v elapsed=%v", err, time.Since(start))
	}
}

func TestClientTimeout(t *testing.T) {
	if New("http://x/rest", "u", "p", false).http.Timeout != 5*time.Second {
		t.Error("timeout must be 5s")
	}
}

func TestGraphingInterfaces(t *testing.T) {
	var query string
	srv := fixtureServerRec(t, nil, func(r *http.Request) {
		if r.URL.Path == "/rest/tool/graphing/interface" {
			query = r.URL.Query().Get(".proplist")
		}
	})
	rules, err := newClient(srv).GraphingInterfaces(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []GraphingRule{{Interface: "all", Disabled: true}, {Interface: "lan_bridge"}, {Interface: "vlan10"},
		{Interface: "wan_eth1"}, {Interface: "lte1"}, {Interface: "vlan20"}}
	if !reflect.DeepEqual(rules, want) {
		t.Fatalf("rules = %+v", rules)
	}
	if query != "interface,disabled" {
		t.Errorf(".proplist = %q", query)
	}
}

func TestGraphingInterfacesError(t *testing.T) {
	srv := fixtureServer(t, map[string]string{"/rest/tool/graphing/interface": "500|{}"})
	if _, err := newClient(srv).GraphingInterfaces(context.Background()); err == nil {
		t.Fatal("expected error")
	}
}

func TestInterfacesBadLinkDowns(t *testing.T) {
	srv := fixtureServer(t, map[string]string{"/rest/interface": `[{"name":"x","link-downs":"many"}]`})
	if _, err := newClient(srv).Interfaces(context.Background()); err == nil {
		t.Fatal("expected error for bad link-downs")
	}
}

func TestWAN(t *testing.T) {
	queries := map[string]string{}
	srv := fixtureServerRec(t, nil, func(r *http.Request) { queries[r.URL.Path] = r.URL.RawQuery })
	d, err := newClient(srv).WAN(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	wantRoutes := []Route{
		{ID: "*8000001E", Gateway: "1.1.1.1", ImmediateGW: "192.168.2.1%wan_eth1", RoutingTable: "main", Active: true},
		{ID: "*8000001F", Gateway: "8.8.8.8", ImmediateGW: "192.168.2.1%wan_eth1", RoutingTable: "main"},
		{ID: "*80000020", Gateway: "192.168.0.1", ImmediateGW: "192.168.0.1%lte1", VRFInterface: "lte1", RoutingTable: "main"},
	}
	if !reflect.DeepEqual(d.Routes, wantRoutes) {
		t.Errorf("routes = %+v", d.Routes)
	}
	wantDHCP := []DHCPClient{{Interface: "wan_eth1", Status: "bound"}, {Interface: "lte1", Status: "bound"}}
	if !reflect.DeepEqual(d.DHCPClients, wantDHCP) {
		t.Errorf("dhcp = %+v", d.DHCPClients)
	}
	if q := queries["/rest/ip/route"]; q != "dst-address=0.0.0.0/0&.proplist=.id,gateway,immediate-gw,vrf-interface,routing-table,active,inactive,disabled" {
		t.Errorf("route query %q", q)
	}
	if q := queries["/rest/ip/dhcp-client"]; q != ".proplist=interface,status,disabled" {
		t.Errorf("dhcp-client query %q", q)
	}
}

func TestWANFlags(t *testing.T) {
	srv := fixtureServer(t, map[string]string{
		"/rest/ip/route":       `[{".id":"*1","gateway":"1.1.1.1","inactive":"true","disabled":"true"}]`,
		"/rest/ip/dhcp-client": `[{"interface":"lte1","status":"searching...","disabled":"true"}]`,
	})
	d, err := newClient(srv).WAN(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Routes) != 1 || d.Routes[0] != (Route{ID: "*1", Gateway: "1.1.1.1", Inactive: true, Disabled: true}) {
		t.Errorf("routes = %+v", d.Routes)
	}
	if len(d.DHCPClients) != 1 || d.DHCPClients[0] != (DHCPClient{Interface: "lte1", Status: "searching...", Disabled: true}) {
		t.Errorf("dhcp = %+v", d.DHCPClients)
	}
}

func TestWANErrors(t *testing.T) {
	for _, path := range []string{"/rest/ip/route", "/rest/ip/dhcp-client"} {
		srv := fixtureServer(t, map[string]string{path: "500|{}"})
		_, err := newClient(srv).WAN(context.Background())
		var he *HTTPError
		if !errors.As(err, &he) || he.Status != 500 {
			t.Errorf("%s: err = %v", path, err)
		}
	}
}

func TestClock(t *testing.T) {
	var q string
	srv := fixtureServerRec(t, nil, func(r *http.Request) {
		if r.URL.Path == "/rest/system/clock" {
			q = r.URL.RawQuery
		}
	})
	loc, err := newClient(srv).Clock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if name, off := time.Date(2026, 12, 17, 0, 0, 0, 0, loc).Zone(); off != 3600 || name != "+01:00" {
		t.Errorf("zone = %s %d", name, off)
	}
	if q != ".proplist=gmt-offset" {
		t.Errorf("query %q", q)
	}
}

func TestClockOffsets(t *testing.T) {
	tests := []struct {
		in      string
		want    int
		wantErr bool
	}{
		{"+01:00", 3600, false},
		{"-03:30", -12600, false},
		{"+00:00", 0, false},
		{"+05:45", 20700, false},
		{"3600", 3600, false},
		{"-12600", -12600, false},
		{"0", 0, false},
		{"", 0, true},
		{"abc", 0, true},
		{"+1:00", 0, true},
		{"+01:60", 0, true},
		{"01:00", 0, true},
		{"+14:00", 50400, false},
		{"-12:00", -43200, false},
		{"+14:30", 0, true},
		{"+23:00", 0, true},
		{"50400", 50400, false},
		{"-50400", -50400, false},
		{"50401", 0, true},
		{"999999", 0, true},
		{"-999999", 0, true},
	}
	for _, tt := range tests {
		srv := fixtureServer(t, map[string]string{"/rest/system/clock": `{"gmt-offset":"` + tt.in + `"}`})
		loc, err := newClient(srv).Clock(context.Background())
		if (err != nil) != tt.wantErr {
			t.Errorf("%q: err = %v", tt.in, err)
			continue
		}
		if err != nil {
			continue
		}
		if _, off := time.Now().In(loc).Zone(); off != tt.want {
			t.Errorf("%q: offset %d want %d", tt.in, off, tt.want)
		}
	}
}

func TestClockHTTPError(t *testing.T) {
	srv := fixtureServer(t, map[string]string{"/rest/system/clock": "500|{}"})
	if _, err := newClient(srv).Clock(context.Background()); err == nil {
		t.Fatal("expected error")
	}
}

func TestParseTime(t *testing.T) {
	loc := time.FixedZone("+01:00", 3600)
	want := time.Date(2026, 12, 17, 3, 9, 19, 0, loc)
	for _, in := range []string{"2026-12-17 03:09:19", "dec/17/2026 03:09:19", "Dec/17/2026 03:09:19", "DEC/17/2026 03:09:19"} {
		got, ok := ParseTime(in, loc)
		if !ok || !got.Equal(want) {
			t.Errorf("ParseTime(%q) = %v %v", in, got, ok)
		}
		if _, off := got.Zone(); off != 3600 {
			t.Errorf("ParseTime(%q) offset %d", in, off)
		}
	}
	for _, in := range []string{"", "garbage", "2026-12-17", "foo/17/2026 03:09:19", "2026-13-17 03:09:19"} {
		if got, ok := ParseTime(in, loc); ok {
			t.Errorf("ParseTime(%q) = %v, want !ok", in, got)
		}
	}
}

func TestLogs(t *testing.T) {
	var gotQuery string
	srv := fixtureServerRec(t, nil, func(r *http.Request) {
		if r.URL.Path == "/rest/log" {
			gotQuery = r.URL.RawQuery
		}
	})
	c := New(srv.URL+"/rest", tUser, tPass, false)
	got, err := c.Logs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotQuery, ".proplist=.id,time,topics,message") {
		t.Errorf("query %q: want proplist without extra-info", gotQuery)
	}
	if len(got) != 4 {
		t.Fatalf("got %d entries", len(got))
	}
	// router order (oldest first) is kept; topics are split on commas
	want := LogEntry{ID: "*26A9", Time: "2026-12-29 08:39:10", Message: "ether4 link up (speed 1G, full duplex)",
		Topics: []string{"interface", "info"}}
	if !reflect.DeepEqual(got[0], want) {
		t.Errorf("first %+v, want %+v", got[0], want)
	}
	if got[3].ID != "*26CB" || !reflect.DeepEqual(got[2].Topics, []string{"system", "error", "critical"}) {
		t.Errorf("order/topics wrong: %+v", got)
	}
}

func TestLogsUnauthorized(t *testing.T) {
	srv := fixtureServer(t, nil)
	_, err := New(srv.URL+"/rest", "bad", "bad", false).Logs(context.Background())
	if !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("err %v", err)
	}
}
