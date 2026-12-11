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
	"strings"
	"syscall"
	"time"

	"github.com/wu-sheng/remote-dev-desktop/internal/desktop"
	"github.com/wu-sheng/remote-dev-desktop/internal/platform"
	"github.com/wu-sheng/remote-dev-desktop/internal/usage"
	"github.com/wu-sheng/remote-dev-desktop/web"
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
	quotaEvery := flag.Duration("quota-every", 20*time.Minute, "how often to ask each account's CLI for its plan limits")
	watchModels := flag.String("watch-models", "*fable-5*", "comma-separated model patterns to use only on demand; sessions using them are flagged")
	watchEfforts := flag.String("watch-efforts", "ultra", "comma-separated effort levels to use only on demand; sessions using them are flagged")
	owner := flag.String("owner", "", "whose desktop it is: the pages are titled \"<owner>'s Remote Development Desktop\"")
	printLogin := flag.Bool("print-login-page", false, "write the sign-in page, titled for --owner, to stdout and exit (HAProxy serves it)")
	debug := flag.Bool("debug", false, "log debug messages")
	flag.Parse()
	if *printLogin {
		if _, err := os.Stdout.Write(web.Render(web.Login, *owner)); err != nil {
			os.Exit(1)
		}
		return
	}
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
		desktop.New(*owner),
		usage.New(usage.Options{Home: home, AOEConfig: *aoeConfig, ScanEvery: *scanEvery, QuotaEvery: *quotaEvery,
			Watch: usage.Watch{Models: list(*watchModels), Efforts: list(*watchEfforts)}, Logger: log}),
	)
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		plat.Run(ctx)
	}()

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
	// The modules finish what they started, such as a quota run tidying up after its CLI,
	// well within systemd's 90 seconds for a stop.
	select {
	case <-ran:
	case <-time.After(45 * time.Second):
		log.Warn("modules still running at exit")
	}
}

// list splits a comma-separated flag value, dropping blanks.
func list(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
