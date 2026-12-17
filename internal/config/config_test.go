package config

import (
	"strings"
	"testing"
	"time"
)

var required = map[string]string{
	"DASHBOARD_USER":     "du",
	"DASHBOARD_PASSWORD": "dashsecret-xyz",
	"ROUTER_USER":        "ru",
	"ROUTER_PASSWORD":    "routersecret-abc",
}

var optional = []string{"ROUTER_ADDRESS", "ROUTER_SCHEME", "ROUTER_INSECURE_TLS", "LISTEN_ADDR", "DATA_DIR", "POLL_INTERVAL", "PERSIST_INTERVAL", "DASHBOARD_HTTPS", "RETENTION_CHECK_INTERVAL"}

func setEnv(t *testing.T, extra map[string]string, skip string) {
	t.Helper()
	for k := range required {
		t.Setenv(k, "")
	}
	for _, k := range optional {
		t.Setenv(k, "")
	}
	for k, v := range required {
		if k != skip {
			t.Setenv(k, v)
		}
	}
	for k, v := range extra {
		t.Setenv(k, v)
	}
}

func TestDefaults(t *testing.T) {
	setEnv(t, nil, "")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.RouterAddress != "192.168.88.1" || c.RouterScheme != "http" || c.RouterInsecureTLS ||
		c.ListenAddr != ":8080" || c.DataDir != "/data" ||
		c.PollInterval != 5*time.Second || c.PersistInterval != 30*time.Minute || c.DashboardHTTPS ||
		c.RetentionCheckInterval != 24*time.Hour {
		t.Fatalf("bad defaults: %+v", c)
	}
	if c.DashboardUser != "du" || c.RouterUser != "ru" {
		t.Fatalf("required not loaded: %+v", c)
	}
}

func TestIntervalsFromEnv(t *testing.T) {
	for _, tt := range []struct {
		poll, persist         string
		wantPoll, wantPersist time.Duration
	}{
		{"2s", "30s", 2 * time.Second, 30 * time.Second},
		{"", "1m30s", 5 * time.Second, 90 * time.Second},
		{"1s", "", time.Second, 30 * time.Minute},
		{"5s", "", 5 * time.Second, 30 * time.Minute},
	} {
		setEnv(t, map[string]string{"POLL_INTERVAL": tt.poll, "PERSIST_INTERVAL": tt.persist}, "")
		c, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if c.PollInterval != tt.wantPoll || c.PersistInterval != tt.wantPersist {
			t.Errorf("POLL_INTERVAL=%q PERSIST_INTERVAL=%q: got %v / %v; want %v / %v",
				tt.poll, tt.persist, c.PollInterval, c.PersistInterval, tt.wantPoll, tt.wantPersist)
		}
	}
}

func TestDashboardHTTPS(t *testing.T) {
	for _, tt := range []struct {
		val  string
		want bool
	}{
		{"", false}, {"True", true}, {"true", true}, {"1", true},
		{"False", false}, {"false", false}, {"0", false},
	} {
		setEnv(t, map[string]string{"DASHBOARD_HTTPS": tt.val}, "")
		c, err := Load()
		if err != nil {
			t.Fatalf("DASHBOARD_HTTPS=%q: %v", tt.val, err)
		}
		if c.DashboardHTTPS != tt.want {
			t.Errorf("DASHBOARD_HTTPS=%q: got %v, want %v", tt.val, c.DashboardHTTPS, tt.want)
		}
	}
	setEnv(t, map[string]string{"DASHBOARD_HTTPS": "maybe"}, "")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "DASHBOARD_HTTPS") {
		t.Fatalf("want error naming DASHBOARD_HTTPS, got %v", err)
	}
}

func TestMissingRequired(t *testing.T) {
	for k := range required {
		t.Run(k, func(t *testing.T) {
			setEnv(t, nil, k)
			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), k) {
				t.Fatalf("want error naming %s, got %v", k, err)
			}
		})
	}
}

func TestRetentionCheckIntervalFromEnv(t *testing.T) {
	setEnv(t, map[string]string{"RETENTION_CHECK_INTERVAL": "1m"}, "")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.RetentionCheckInterval != time.Minute {
		t.Fatalf("RetentionCheckInterval = %v; want 1m", c.RetentionCheckInterval)
	}
	for _, v := range []string{"0s", "abc"} {
		setEnv(t, map[string]string{"RETENTION_CHECK_INTERVAL": v}, "")
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "RETENTION_CHECK_INTERVAL") {
			t.Errorf("RETENTION_CHECK_INTERVAL=%q: want error naming it, got %v", v, err)
		}
	}
}

func TestInvalidAndValid(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		wantErr string
	}{
		{"poll bad", map[string]string{"POLL_INTERVAL": "abc"}, "POLL_INTERVAL"},
		{"poll ok", map[string]string{"POLL_INTERVAL": "2s"}, ""},
		{"persist zero", map[string]string{"PERSIST_INTERVAL": "0s"}, "PERSIST_INTERVAL"},
		{"scheme ftp", map[string]string{"ROUTER_SCHEME": "ftp"}, "ROUTER_SCHEME"},
		{"scheme https", map[string]string{"ROUTER_SCHEME": "https"}, ""},
		{"insecure maybe", map[string]string{"ROUTER_INSECURE_TLS": "maybe"}, "ROUTER_INSECURE_TLS"},
		{"insecure true", map[string]string{"ROUTER_INSECURE_TLS": "true"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setEnv(t, tt.env, "")
			_, err := Load()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("want error naming %s, got %v", tt.wantErr, err)
			}
		})
	}
}

func TestMultipleErrorsCollected(t *testing.T) {
	setEnv(t, map[string]string{"POLL_INTERVAL": "abc", "ROUTER_SCHEME": "ftp"}, "ROUTER_USER")
	_, err := Load()
	if err == nil {
		t.Fatal("expected error")
	}
	for _, k := range []string{"ROUTER_USER", "POLL_INTERVAL", "ROUTER_SCHEME"} {
		if !strings.Contains(err.Error(), k) {
			t.Errorf("error %q missing %s", err, k)
		}
	}
}

func TestBaseURL(t *testing.T) {
	setEnv(t, nil, "")
	c, _ := Load()
	if got := c.BaseURL(); got != "http://192.168.88.1/rest" {
		t.Fatalf("got %s", got)
	}
}

func TestStringRedactsPasswords(t *testing.T) {
	setEnv(t, nil, "")
	c, _ := Load()
	s := c.String()
	for _, secret := range []string{"dashsecret-xyz", "routersecret-abc"} {
		if strings.Contains(s, secret) {
			t.Fatalf("String leaks %s: %s", secret, s)
		}
	}
	if !strings.Contains(s, "***") {
		t.Fatalf("expected ***: %s", s)
	}
}
