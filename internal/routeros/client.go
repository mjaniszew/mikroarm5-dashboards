package routeros

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// HTTPClient implements Client over the RouterOS REST API (GET only).
type HTTPClient struct {
	base, user, pass string
	http             *http.Client
}

var _ Client = (*HTTPClient)(nil)

// New creates a client. baseURL looks like "http://192.168.88.1/rest".
func New(baseURL, user, password string, insecureTLS bool) *HTTPClient {
	tr := &http.Transport{
		Proxy:           nil,
		TLSClientConfig: &tls.Config{InsecureSkipVerify: insecureTLS}, //nolint:gosec // opt-in for self-signed routers
	}
	return &HTTPClient{
		base: strings.TrimRight(baseURL, "/"),
		user: user,
		pass: password,
		http: &http.Client{Timeout: 5 * time.Second, Transport: tr},
	}
}

func (c *HTTPClient) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return err
	}
	req.SetBasicAuth(c.user, c.pass)
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("routeros: GET %s: %w", path, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("routeros: read %s: %w", path, err)
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return fmt.Errorf("%w (GET %s: HTTP %d)", ErrUnauthorized, path, resp.StatusCode)
	case resp.StatusCode != http.StatusOK:
		return &HTTPError{Path: path, Status: resp.StatusCode}
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("routeros: decode %s: %w", path, err)
	}
	return nil
}

func parseUint(m map[string]string, key string) (uint64, error) {
	s := m[key]
	if s == "" {
		return 0, nil
	}
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("routeros: field %q: %w", key, err)
	}
	return v, nil
}

// Resource implements Client.
func (c *HTTPClient) Resource(ctx context.Context) (Resource, error) {
	var m map[string]string
	if err := c.get(ctx, "/system/resource", &m); err != nil {
		return Resource{}, err
	}
	r := Resource{Version: m["version"], Board: m["board-name"], Arch: m["architecture-name"]}
	var err error
	var load, count uint64
	if load, err = parseUint(m, "cpu-load"); err != nil {
		return Resource{}, err
	}
	if count, err = parseUint(m, "cpu-count"); err != nil {
		return Resource{}, err
	}
	r.CPULoad, r.CPUCount = int(load), int(count)
	for key, dst := range map[string]*uint64{
		"free-memory": &r.FreeMem, "total-memory": &r.TotalMem,
		"free-hdd-space": &r.FreeHDD, "total-hdd-space": &r.TotalHDD,
	} {
		if *dst, err = parseUint(m, key); err != nil {
			return Resource{}, err
		}
	}
	if r.Uptime, err = parseUptime(m["uptime"]); err != nil {
		return Resource{}, err
	}
	return r, nil
}

// Health implements Client. Temperature preference: "cpu-temperature", then
// "temperature", then the first entry whose name contains "temperature".
func (c *HTTPClient) Health(ctx context.Context) (Health, error) {
	var entries []map[string]string
	if err := c.get(ctx, "/system/health", &entries); err != nil {
		return Health{}, err
	}
	pick := func(match func(name string) bool) *float64 {
		for _, e := range entries {
			if !match(e["name"]) {
				continue
			}
			v, err := strconv.ParseFloat(e["value"], 64)
			if err != nil {
				continue // unparseable (e.g. "N/A"): try the next entry
			}
			return &v
		}
		return nil
	}
	for _, match := range []func(string) bool{
		func(n string) bool { return n == "cpu-temperature" },
		func(n string) bool { return n == "temperature" },
		func(n string) bool { return strings.Contains(n, "temperature") },
	} {
		if t := pick(match); t != nil {
			return Health{TemperatureC: t}, nil
		}
	}
	return Health{}, nil
}

// Interfaces implements Client.
func (c *HTTPClient) Interfaces(ctx context.Context) ([]Interface, error) {
	var list []map[string]string
	if err := c.get(ctx, "/interface?.proplist=name,type,running,disabled,rx-byte,tx-byte,link-downs,last-link-up-time,last-link-down-time", &list); err != nil {
		return nil, err
	}
	out := make([]Interface, 0, len(list))
	for _, m := range list {
		rx, err := parseUint(m, "rx-byte")
		if err != nil {
			return nil, err
		}
		tx, err := parseUint(m, "tx-byte")
		if err != nil {
			return nil, err
		}
		downs, err := parseUint(m, "link-downs")
		if err != nil {
			return nil, err
		}
		out = append(out, Interface{
			Name: m["name"], Type: m["type"],
			Running: m["running"] == "true", Disabled: m["disabled"] == "true",
			RxBytes: rx, TxBytes: tx,
			LinkDowns: downs, LastLinkUp: m["last-link-up-time"], LastLinkDown: m["last-link-down-time"],
		})
	}
	return out, nil
}

// GraphingInterfaces implements Client.
func (c *HTTPClient) GraphingInterfaces(ctx context.Context) ([]GraphingRule, error) {
	var list []map[string]string
	if err := c.get(ctx, "/tool/graphing/interface?.proplist=interface,disabled", &list); err != nil {
		return nil, err
	}
	out := make([]GraphingRule, 0, len(list))
	for _, m := range list {
		out = append(out, GraphingRule{Interface: m["interface"], Disabled: m["disabled"] == "true"})
	}
	return out, nil
}

// WAN implements Client: IPv4 default routes and DHCP clients.
func (c *HTTPClient) WAN(ctx context.Context) (WANData, error) {
	var routes, dhcp []map[string]string
	if err := c.get(ctx, "/ip/route?dst-address=0.0.0.0/0&.proplist=.id,gateway,immediate-gw,vrf-interface,routing-table,active,inactive,disabled", &routes); err != nil {
		return WANData{}, err
	}
	if err := c.get(ctx, "/ip/dhcp-client?.proplist=interface,status,disabled", &dhcp); err != nil {
		return WANData{}, err
	}
	d := WANData{Routes: make([]Route, 0, len(routes)), DHCPClients: make([]DHCPClient, 0, len(dhcp))}
	for _, m := range routes {
		d.Routes = append(d.Routes, Route{
			ID: m[".id"], Gateway: m["gateway"], ImmediateGW: m["immediate-gw"],
			VRFInterface: m["vrf-interface"], RoutingTable: m["routing-table"],
			Active: m["active"] == "true", Inactive: m["inactive"] == "true", Disabled: m["disabled"] == "true",
		})
	}
	for _, m := range dhcp {
		d.DHCPClients = append(d.DHCPClients, DHCPClient{
			Interface: m["interface"], Status: m["status"], Disabled: m["disabled"] == "true",
		})
	}
	return d, nil
}

// Clock implements Client. gmt-offset is "+HH:MM"/"-HH:MM" or plain seconds.
func (c *HTTPClient) Clock(ctx context.Context) (*time.Location, error) {
	var m map[string]string
	if err := c.get(ctx, "/system/clock?.proplist=gmt-offset", &m); err != nil {
		return nil, err
	}
	off, err := parseGMTOffset(m["gmt-offset"])
	if err != nil {
		return nil, err
	}
	return time.FixedZone(formatOffset(off), off), nil
}

// maxOffset bounds real-world UTC offsets (UTC+14:00 / UTC-12:00).
const maxOffset = 14 * 3600

// parseGMTOffset returns the offset in seconds east of UTC, within
// ±maxOffset.
func parseGMTOffset(s string) (int, error) {
	bad := fmt.Errorf("routeros: bad gmt-offset %q", s)
	if n, err := strconv.Atoi(s); err == nil {
		if n < -maxOffset || n > maxOffset {
			return 0, bad
		}
		return n, nil
	}
	if len(s) != 6 || (s[0] != '+' && s[0] != '-') || s[3] != ':' {
		return 0, bad
	}
	h, err1 := strconv.ParseUint(s[1:3], 10, 8)
	mi, err2 := strconv.ParseUint(s[4:6], 10, 8)
	off := int(h)*3600 + int(mi)*60
	if err1 != nil || err2 != nil || mi > 59 || off > maxOffset {
		return 0, bad
	}
	if s[0] == '-' {
		off = -off
	}
	return off, nil
}

// formatOffset renders seconds east of UTC as "+HH:MM".
func formatOffset(off int) string {
	sign := '+'
	if off < 0 {
		sign, off = '-', -off
	}
	return fmt.Sprintf("%c%02d:%02d", sign, off/3600, off%3600/60)
}

// ParseTime parses a RouterOS timestamp in loc: "2006-01-02 15:04:05"
// (RouterOS 7.10+) or "jan/02/2006 15:04:05" (older, month case-insensitive).
// It reports false for empty or unparseable input.
func ParseTime(s string, loc *time.Location) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	// Go matches month names case-insensitively, so "Jan" accepts "dec".
	for _, layout := range []string{time.DateTime, "Jan/02/2006 15:04:05"} {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// Identity implements Client.
func (c *HTTPClient) Identity(ctx context.Context) (string, error) {
	var m map[string]string
	if err := c.get(ctx, "/system/identity", &m); err != nil {
		return "", err
	}
	return m["name"], nil
}

// parseUptime parses RouterOS durations such as "1w2d3h4m5s". The suffixes
// w, d, h, m, s, ms and us are supported. An empty string yields 0.
func parseUptime(s string) (time.Duration, error) {
	orig := s
	var total time.Duration
	for s != "" {
		i := 0
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i == 0 || i == len(s) {
			return 0, fmt.Errorf("routeros: bad uptime %q", orig)
		}
		n, err := strconv.ParseInt(s[:i], 10, 64)
		if err != nil {
			return 0, fmt.Errorf("routeros: bad uptime %q: %w", orig, err)
		}
		s = s[i:]
		var unit time.Duration
		switch {
		case strings.HasPrefix(s, "ms"):
			unit, s = time.Millisecond, s[2:]
		case strings.HasPrefix(s, "us"):
			unit, s = time.Microsecond, s[2:]
		case s[0] == 'w':
			unit, s = 7*24*time.Hour, s[1:]
		case s[0] == 'd':
			unit, s = 24*time.Hour, s[1:]
		case s[0] == 'h':
			unit, s = time.Hour, s[1:]
		case s[0] == 'm':
			unit, s = time.Minute, s[1:]
		case s[0] == 's':
			unit, s = time.Second, s[1:]
		default:
			return 0, fmt.Errorf("routeros: bad uptime %q", orig)
		}
		total += time.Duration(n) * unit
	}
	return total, nil
}

var _ LogReader = (*HTTPClient)(nil)

// Logs implements LogReader. extra-info is not requested: it is not shown
// and makes the response noticeably larger.
func (c *HTTPClient) Logs(ctx context.Context) ([]LogEntry, error) {
	var list []map[string]string
	if err := c.get(ctx, "/log?.proplist=.id,time,topics,message", &list); err != nil {
		return nil, err
	}
	out := make([]LogEntry, 0, len(list))
	for _, m := range list {
		e := LogEntry{ID: m[".id"], Time: m["time"], Message: m["message"]}
		if m["topics"] != "" {
			e.Topics = strings.Split(m["topics"], ",")
		}
		out = append(out, e)
	}
	return out, nil
}
