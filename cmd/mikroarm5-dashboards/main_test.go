package main

import (
	"crypto/tls"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/config"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// start runs serve on a random local port and returns its address.
func start(t *testing.T, tlsCfg *tls.Config) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "ok")
	}), ReadHeaderTimeout: time.Second}
	done := make(chan error, 1)
	go func() { done <- serve(srv, ln, tlsCfg) }()
	t.Cleanup(func() {
		srv.Close()
		if err := <-done; err != http.ErrServerClosed {
			t.Errorf("serve returned %v", err)
		}
	})
	return ln.Addr().String()
}

func get(t *testing.T, c *http.Client, url string) (int, string, *tls.ConnectionState) {
	t.Helper()
	resp, err := c.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.TLS
}

func TestServeHTTPS(t *testing.T) {
	tlsCfg, err := setupTLS(config.Config{DashboardHTTPS: true, DataDir: t.TempDir()}, quiet)
	if err != nil || tlsCfg == nil {
		t.Fatalf("setupTLS: %v %v", tlsCfg, err)
	}
	addr := start(t, tlsCfg)
	insecure := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	code, body, st := get(t, insecure, "https://"+addr+"/healthz")
	if code != 200 || body != "ok" || st == nil || st.Version < tls.VersionTLS12 {
		t.Fatalf("https: %d %q %+v", code, body, st)
	}
	code, body, _ = get(t, http.DefaultClient, "http://"+addr+"/healthz")
	if code != http.StatusBadRequest || !strings.Contains(body, "HTTPS") {
		t.Fatalf("plain http on https port: %d %q", code, body)
	}
}

func TestServeHTTP(t *testing.T) {
	tlsCfg, err := setupTLS(config.Config{DashboardHTTPS: false, DataDir: t.TempDir()}, quiet)
	if err != nil || tlsCfg != nil {
		t.Fatalf("setupTLS with https off: %v %v", tlsCfg, err)
	}
	code, body, st := get(t, http.DefaultClient, "http://"+start(t, nil)+"/healthz")
	if code != 200 || body != "ok" || st != nil {
		t.Fatalf("http: %d %q", code, body)
	}
}

func TestSetupTLSBrokenProvidedCert(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "tls"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"cert.pem", "key.pem"} {
		if err := os.WriteFile(filepath.Join(dir, "tls", f), []byte("garbage"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := setupTLS(config.Config{DashboardHTTPS: true, DataDir: dir}, quiet); err == nil {
		t.Fatal("want error for broken cert in DATA_DIR/tls")
	}
}
