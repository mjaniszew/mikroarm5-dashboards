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
	if q != ".proplist=name,type,running,disabled,rx-byte,tx-byte" {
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
