// Command rreading-glasses-proxy is a reverse proxy for rreading-glasses
// metadata servers with a public-instance fallback.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"

	"github.com/johnbuluba/rreading-glasses-proxy/internal/admin"
	"github.com/johnbuluba/rreading-glasses-proxy/internal/cache"
	"github.com/johnbuluba/rreading-glasses-proxy/internal/config"
	"github.com/johnbuluba/rreading-glasses-proxy/internal/proxy"
	"github.com/johnbuluba/rreading-glasses-proxy/internal/version"
)

func main() {
	if err := run(os.Args[1:], os.Environ()); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args, environ []string) error {
	fs := flag.NewFlagSet("rreading-glasses-proxy", flag.ContinueOnError)
	configPath := fs.String("config", "", "path to a YAML config file (env RRGP_CONFIG)")
	showVersion := fs.Bool("version", false, "print version and exit")
	checkConfig := fs.Bool("check-config", false, "load and validate the configuration, then exit")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *showVersion {
		fmt.Println(version.String())
		return nil
	}
	if *configPath == "" {
		*configPath = lookup(environ, config.EnvPrefix+"CONFIG")
	}

	cfg, err := config.Load(*configPath, environ)
	if err != nil {
		return err
	}
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("invalid configuration:\n%w", err)
	}
	if *checkConfig {
		fmt.Println("configuration is valid")
		for _, w := range cfg.Warnings() {
			fmt.Println("warning:", w)
		}
		return nil
	}

	log := newLogger(cfg.Log)
	slog.SetDefault(log)
	rc := cfg.Redacted()
	log.Info("starting",
		"version", version.Version, "commit", version.Commit,
		"listen", rc.Listen, "adminListen", rc.AdminListen,
		"local", rc.Local.URLs, "localTimeout", rc.Local.Timeout.String(),
		"public", publicDesc(rc.Public), "fallbackOn", rc.FallbackOn,
		"requestDeadline", rc.RequestDeadline.String(),
		"cache", rc.Cache.Type, "cacheMaxTTL", rc.Cache.MaxTTL.String())
	for _, w := range cfg.Warnings() {
		log.Warn(w)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	store, err := cache.New(ctx, cfg.Cache, log)
	if err != nil {
		return fmt.Errorf("cache: %w", err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			log.Warn("closing cache", "err", err)
		}
	}()

	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	handler, err := proxy.New(cfg, store, reg, log)
	if err != nil {
		return err
	}

	servers := []*http.Server{
		{
			Addr:              cfg.Listen,
			Handler:           handler,
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       2 * time.Minute,
			ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
		},
		{
			Addr:              cfg.AdminListen,
			Handler:           admin.New(store, reg),
			ReadHeaderTimeout: 10 * time.Second,
			ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
		},
	}
	errc := make(chan error, len(servers))
	for _, srv := range servers {
		ln, err := net.Listen("tcp", srv.Addr)
		if err != nil {
			return err
		}
		log.Info("listening", "addr", ln.Addr().String())
		go func() {
			if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
				errc <- err
			}
		}()
	}

	select {
	case <-ctx.Done():
		log.Info("shutting down", "drainTimeout", cfg.RequestDeadline.String())
	case err := <-errc:
		return err
	}
	sctx, cancel := context.WithTimeout(context.Background(), cfg.RequestDeadline)
	defer cancel()
	for _, srv := range servers {
		if err := srv.Shutdown(sctx); err != nil {
			log.Warn("shutdown", "addr", srv.Addr, "err", err)
		}
	}
	return nil
}

func newLogger(cfg config.Log) *slog.Logger {
	var level slog.Level
	_ = level.UnmarshalText([]byte(cfg.Level))
	opts := &slog.HandlerOptions{Level: level}
	if strings.EqualFold(cfg.Format, "text") {
		return slog.New(slog.NewTextHandler(os.Stdout, opts))
	}
	return slog.New(slog.NewJSONHandler(os.Stdout, opts))
}

func publicDesc(p config.Public) string {
	if !p.Enabled {
		return "disabled"
	}
	return p.URL
}

func lookup(environ []string, key string) string {
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok && k == key {
			return v
		}
	}
	return ""
}
