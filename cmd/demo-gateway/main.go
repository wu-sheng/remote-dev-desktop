// Command demo-gateway publishes web apps that agents run on this machine's loopback as
// demos, each at https://<id>.demo.<site>/ behind the desktop's sign-in, or at
// https://<environment>.demo.<site>/ for a static environment.
//
// HAProxy proxies to its loopback listener (--listen): the site's /demo/ entry after the
// sign-in, and everything on the demo hosts, which the gateway checks itself. desktop-server
// and the MCP tool register demos through its control API on a private Unix socket
// (--socket). Demos live in memory only; the reservations of static environments, which tie
// each environment to the project that first published it, are kept in --state-dir
// (~/.local/state/remote-dev-desktop/demo-gateway by default).
//
// A demo is normally a listener of this user's on 127.0.0.1. DEMO_ROOT_PORTS, a
// comma-separated list of ports, also allows a listener of root's on 127.0.0.1 on those
// ports, such as docker-proxy publishing a container; it is empty (off) by default.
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
	"slices"
	"strconv"
	"syscall"
	"time"

	"github.com/wu-sheng/remote-dev-desktop/internal/demogateway"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:8091", "loopback address HAProxy proxies demo traffic to")
	socket := flag.String("socket", demogateway.DefaultSocketPath(), "the control API's Unix socket, for desktop-server and the MCP tool")
	site := flag.String("site", demogateway.DefaultSite, "the desktop's origin; demos are served at https://<id>.demo.<its host>")
	stateDir := flag.String("state-dir", demogateway.DefaultStateDir(), "where the reservations of static environments are kept, in <dir>/environments")
	debug := flag.Bool("debug", false, "log debug messages")
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), "Usage:\n  demo-gateway [flags]\n\nFlags:\n")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() > 0 {
		flag.Usage()
		os.Exit(2)
	}
	host, ps, err := net.SplitHostPort(*listen)
	ip := net.ParseIP(host)
	port, perr := strconv.Atoi(ps)
	if err != nil || perr != nil || (host != "localhost" && (ip == nil || !ip.IsLoopback())) {
		fmt.Fprintln(os.Stderr, "demo-gateway: --listen must be a loopback host:port: only HAProxy may reach it")
		os.Exit(2)
	}
	if *socket == "" {
		fmt.Fprintln(os.Stderr, "demo-gateway: XDG_RUNTIME_DIR is not set; pass --socket")
		os.Exit(2)
	}
	if *stateDir == "" {
		fmt.Fprintln(os.Stderr, "demo-gateway: neither XDG_STATE_HOME nor the home directory is set; pass --state-dir")
		os.Exit(2)
	}

	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	rootPorts, err := demogateway.ParseRootPorts(os.Getenv("DEMO_ROOT_PORTS"))
	if err != nil {
		log.Error("bad configuration", "error", err)
		os.Exit(2)
	}
	gw, err := demogateway.New(demogateway.Options{Site: *site, Logger: log, RootPorts: rootPorts, StateDir: *stateDir,
		ReservedPorts: append(slices.Clone(demogateway.DefaultReservedPorts), port)})
	if err != nil {
		log.Error("bad configuration", "error", err)
		os.Exit(2)
	}
	ctl, err := demogateway.ListenControl(*socket)
	if err != nil {
		log.Error("cannot listen on the control socket", "error", err)
		os.Exit(1)
	}
	pub, err := net.Listen("tcp", *listen)
	if err != nil {
		ctl.Close()
		log.Error("cannot listen", "error", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		gw.Run(ctx) // revokes every demo when ctx ends, which closes the proxied streams
	}()

	pubSrv := &http.Server{Handler: gw.PublicHandler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	ctlSrv := &http.Server{Handler: gw.ControlHandler(), ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: time.Minute}
	errc := make(chan error, 2)
	go func() { errc <- pubSrv.Serve(pub) }()
	go func() { errc <- ctlSrv.Serve(ctl) }()
	log.Info("serving", "listen", *listen, "socket", *socket, "site", *site, "state_dir", *stateDir, "root_ports", rootPorts)

	code := 0
	select {
	case <-ctx.Done():
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Error("server stopped", "error", err)
			code = 1
		}
		stop()
	}
	<-ran
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = pubSrv.Shutdown(sctx)
	_ = ctlSrv.Shutdown(sctx) // removes the socket
	if code != 0 {
		os.Exit(code)
	}
}
