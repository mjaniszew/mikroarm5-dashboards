// Command mikroarm5-dashboards serves router dashboards.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"
	// Embedded zoneinfo: the scratch image has no /usr/share/zoneinfo, and the
	// TZ env var decides when daily traffic buckets roll over.
	_ "time/tzdata"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/auth"
	"github.com/mjaniszew/mikroarm5-dashboards/internal/config"
	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros"
	"github.com/mjaniszew/mikroarm5-dashboards/internal/stats"
	"github.com/mjaniszew/mikroarm5-dashboards/internal/storage"
	"github.com/mjaniszew/mikroarm5-dashboards/internal/tlscert"
	"github.com/mjaniszew/mikroarm5-dashboards/internal/web"
)

var version = "dev"

func main() {
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println("mikroarm5-dashboards " + version)
		return
	}
	os.Exit(run())
}

func run() int {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	cfg, err := config.Load()
	if err != nil {
		logger.Error("invalid configuration", "err", err)
		return 1
	}
	logger.Info("starting", "version", version, "config", cfg.String())

	st := stats.NewState()
	var p stats.Persisted
	switch err := storage.Load(cfg.DataDir, &p); {
	case errors.Is(err, storage.ErrCorrupt):
		moved, qErr := storage.Quarantine(cfg.DataDir)
		if qErr != nil {
			logger.Error("cannot quarantine corrupt state", "err", qErr)
			return 1
		}
		logger.Warn("state file corrupt, moved aside and starting fresh", "err", err, "moved", moved)
	case err != nil:
		logger.Error("cannot load state", "err", err)
		return 1
	default:
		st.Import(p)
	}

	client := routeros.New(cfg.BaseURL(), cfg.RouterUser, cfg.RouterPassword, cfg.RouterInsecureTLS)
	persist := func(p stats.Persisted) error { return storage.Save(cfg.DataDir, p) }
	col := stats.NewCollector(client, st, persist, cfg.PollInterval, cfg.PersistInterval, nil, logger)

	tlsCfg, err := setupTLS(cfg, logger)
	if err != nil {
		logger.Error("cannot set up https", "err", err)
		return 1
	}

	am := auth.New(cfg.DashboardUser, cfg.DashboardPassword, 24*time.Hour, nil)
	am.SetSecureCookies(tlsCfg != nil)
	// The retention hook also drops expired login sessions.
	col.SetRetention(cfg.RetentionCheckInterval, func(before time.Time) (int, error) {
		am.Purge()
		return storage.PruneOld(cfg.DataDir, before)
	})
	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           web.New(st, am, col.PersistNow, logger, cfg.PollInterval, client),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	collCtx, cancelColl := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); col.Run(collCtx) }()

	ln, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		logger.Error("cannot listen", "addr", cfg.ListenAddr, "err", err)
		cancelColl()
		wg.Wait()
		return 1
	}
	scheme := "http"
	if tlsCfg != nil {
		scheme = "https"
	}
	logger.Info("listening", "addr", ln.Addr().String(), "scheme", scheme)
	srvErr := make(chan error, 1)
	go func() { srvErr <- serve(srv, ln, tlsCfg) }()

	code := 0
	select {
	case err := <-srvErr:
		logger.Error("server failed", "err", err)
		code = 1
	case <-ctx.Done():
		logger.Info("shutting down")
	}

	shCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shCtx); err != nil {
		logger.Error("server shutdown", "err", err)
	}
	cancelColl()
	wg.Wait()
	return code
}

// setupTLS returns the HTTPS settings when DASHBOARD_HTTPS is on, else nil.
// A valid cert.pem + key.pem in DATA_DIR/tls is used as-is; otherwise a
// self-signed certificate is generated in memory (nothing is written).
func setupTLS(cfg config.Config, logger *slog.Logger) (*tls.Config, error) {
	if !cfg.DashboardHTTPS {
		return nil, nil
	}
	dir := filepath.Join(cfg.DataDir, "tls")
	cert, info, err := tlscert.Load(dir, nil)
	if err != nil {
		return nil, err
	}
	if info.Warning != "" {
		logger.Warn(info.Warning)
	}
	logger.Info("https certificate", "source", string(info.Source), "sha256", info.Fingerprint,
		"notAfter", info.NotAfter.UTC().Format(time.RFC3339))
	return tlscert.ServerConfig(cert), nil
}

// serve runs srv on ln, over TLS when tlsCfg is not nil.
func serve(srv *http.Server, ln net.Listener, tlsCfg *tls.Config) error {
	if tlsCfg == nil {
		return srv.Serve(ln)
	}
	srv.TLSConfig = tlsCfg
	return srv.ServeTLS(ln, "", "")
}
