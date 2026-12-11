// Command desktop-server is the backend of the remote development desktop: the platform
// the desktop's top bar talks to. Its modules today: desktop (the /desktop page itself) and
// usage (token, credit and quota usage of every agent account aoe has registered here).
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/wu-sheng/remote-dev-desktop/internal/desktop"
	"github.com/wu-sheng/remote-dev-desktop/internal/platform"
	"github.com/wu-sheng/remote-dev-desktop/internal/usage"
)

func main() {
	home, err := os.UserHomeDir()
	if err != nil {
		slog.Error("no home directory", "error", err)
		os.Exit(1)
	}
	listen := flag.String("listen", "127.0.0.1:8090", "address to serve the API on (keep it on loopback: there is no auth here)")
	aoeConfig := flag.String("aoe-config", usage.DefaultAOEConfig(home), "aoe config.toml, for per-tool account directories")
	scanEvery := flag.Duration("scan-every", time.Minute, "how often to read the agents' local logs")
	quotaEvery := flag.Duration("quota-every", 10*time.Minute, "how often to ask each account's CLI for its quota")
	debug := flag.Bool("debug", false, "log debug messages")
	flag.Parse()
	if *scanEvery <= 0 || *quotaEvery <= 0 {
		slog.Error("--scan-every and --quota-every must be positive")
		os.Exit(2)
	}

	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	plat := platform.New(
		desktop.New(),
		usage.New(usage.Options{Home: home, AOEConfig: *aoeConfig, ScanEvery: *scanEvery, QuotaEvery: *quotaEvery, Logger: log}),
	)
	go plat.Run(ctx)

	srv := &http.Server{Addr: *listen, Handler: plat.Handler(), ReadHeaderTimeout: 10 * time.Second}
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	log.Info("serving", "listen", *listen)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Error("server stopped", "error", err)
		os.Exit(1)
	}
	<-drained // Shutdown returns once in-flight requests finish (or after 5s)
}
