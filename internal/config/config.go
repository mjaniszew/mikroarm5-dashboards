// Package config loads application configuration from environment variables.
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"
)

// Config holds all runtime settings.
type Config struct {
	DashboardUser     string
	DashboardPassword string
	RouterUser        string
	RouterPassword    string
	RouterAddress     string
	RouterScheme      string
	RouterInsecureTLS bool
	ListenAddr        string
	DashboardHTTPS    bool
	DataDir           string
	PollInterval      time.Duration
	PersistInterval   time.Duration
	// RetentionCheckInterval is how often data older than 30 days is deleted.
	RetentionCheckInterval time.Duration
}

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// Load reads configuration from the environment, collecting all errors.
func Load() (Config, error) {
	var errs []error
	req := func(key string) string {
		v := os.Getenv(key)
		if v == "" {
			errs = append(errs, fmt.Errorf("%s is required", key))
		}
		return v
	}
	dur := func(key, def string) time.Duration {
		d, err := time.ParseDuration(getenv(key, def))
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: invalid duration: %v", key, err))
			return 0
		}
		if d <= 0 {
			errs = append(errs, fmt.Errorf("%s: must be greater than 0", key))
		}
		return d
	}

	c := Config{
		DashboardUser:     req("DASHBOARD_USER"),
		DashboardPassword: req("DASHBOARD_PASSWORD"),
		RouterUser:        req("ROUTER_USER"),
		RouterPassword:    req("ROUTER_PASSWORD"),
		RouterAddress:     getenv("ROUTER_ADDRESS", "192.168.88.1"),
		RouterScheme:      getenv("ROUTER_SCHEME", "http"),
		ListenAddr:        getenv("LISTEN_ADDR", ":8080"),
		DataDir:           getenv("DATA_DIR", "/data"),
	}
	if c.RouterScheme != "http" && c.RouterScheme != "https" {
		errs = append(errs, fmt.Errorf("ROUTER_SCHEME: must be http or https, got %q", c.RouterScheme))
	}
	b, err := strconv.ParseBool(getenv("ROUTER_INSECURE_TLS", "false"))
	if err != nil {
		errs = append(errs, fmt.Errorf("ROUTER_INSECURE_TLS: invalid bool: %v", err))
	}
	c.RouterInsecureTLS = b
	h, err := strconv.ParseBool(getenv("DASHBOARD_HTTPS", "false"))
	if err != nil {
		errs = append(errs, fmt.Errorf("DASHBOARD_HTTPS: invalid bool: %v", err))
	}
	c.DashboardHTTPS = h
	c.PollInterval = dur("POLL_INTERVAL", "5s")
	c.PersistInterval = dur("PERSIST_INTERVAL", "30m")
	c.RetentionCheckInterval = dur("RETENTION_CHECK_INTERVAL", "24h")

	if len(errs) > 0 {
		return Config{}, errors.Join(errs...)
	}
	return c, nil
}

// BaseURL returns the RouterOS REST base URL.
func (c Config) BaseURL() string {
	return fmt.Sprintf("%s://%s/rest", c.RouterScheme, c.RouterAddress)
}

// String renders the config with passwords redacted.
func (c Config) String() string {
	c.DashboardPassword = "***"
	c.RouterPassword = "***"
	type plain Config
	return fmt.Sprintf("%+v", plain(c))
}
