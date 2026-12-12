package routeros

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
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
//
// For https the router's certificate is not checked against any certificate
// authority: RouterOS www-ssl normally uses a self-signed certificate. The
// router must still present a certificate (see verifyRouterCert).
func New(baseURL, user, password string) *HTTPClient {
	tr := &http.Transport{
		Proxy: nil,
		TLSClientConfig: &tls.Config{
			// Chain/authority verification is skipped on purpose (self-signed
			// router certificates); VerifyConnection still runs.
			InsecureSkipVerify: true, //nolint:gosec // see comment above
			VerifyConnection:   verifyRouterCert,
		},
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
		return fmt.Errorf("routeros: GET %s: HTTP %d", path, resp.StatusCode)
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
	if err := c.get(ctx, "/interface?.proplist=name,type,running,disabled,rx-byte,tx-byte", &list); err != nil {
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
		out = append(out, Interface{
			Name: m["name"], Type: m["type"],
			Running: m["running"] == "true", Disabled: m["disabled"] == "true",
			RxBytes: rx, TxBytes: tx,
		})
	}
	return out, nil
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

// verifyRouterCert accepts any certificate, including self-signed ones from an
// unknown authority, but rejects a TLS connection where the router presented
// no certificate at all.
func verifyRouterCert(cs tls.ConnectionState) error {
	if len(cs.PeerCertificates) == 0 {
		return errors.New("routeros: router presented no TLS certificate")
	}
	return nil
}
