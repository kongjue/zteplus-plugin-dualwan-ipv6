package applet

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func Main() {
	fs := flag.NewFlagSet("dualwan-ipv6", flag.ExitOnError)
	dataDir := fs.String("data-dir", envOr("RPKG_DATA_DIR", "/tmp/dualwan-ipv6-data"), "persistent data directory")
	runtimeDir := fs.String("runtime-dir", envOr("RPKG_RUNTIME_DIR", "/tmp/dualwan-ipv6-run"), "runtime state directory")
	legacyCfgDir := fs.String("legacy-config-dir", os.Getenv("RPKG_CONFIG_DIR"), "optional v1.0 config directory for one-time migration")
	socketPath := fs.String("socket", os.Getenv("RPKG_ADMIN_SOCKET"), "unix domain socket path for Web UI")
	listenAddr := fs.String("listen", defaultListenAddr(), "TCP listen address fallback (used when --socket is empty)")
	mockMode := fs.Bool("mock", false, "run in mock mode for local preview")
	_ = fs.Parse(os.Args[1:])

	engine, err := NewEngine(*dataDir, *runtimeDir, *legacyCfgDir, *mockMode)
	if err != nil {
		fmt.Fprintf(os.Stderr, "dualwan-ipv6: init failed: %v\n", err)
		os.Exit(1)
	}
	host := NewHostBridge()
	srvHandler := NewServer(engine, host)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	// Initial sync before serving UI so first load has fresh data.
	initialSnap := engine.Sync(ctx)
	host.ReportSummary(ctx, initialSnap)

	// Start HTTP listener (prefer Unix socket when injected by ZTEPlus host).
	var ln net.Listener
	if sock := strings.TrimSpace(*socketPath); sock != "" {
		_ = os.MkdirAll(filepath.Dir(sock), 0o755)
		_ = os.Remove(sock)
		ln, err = net.Listen("unix", sock)
		if err != nil {
			fmt.Fprintf(os.Stderr, "dualwan-ipv6: listen unix %s failed: %v\n", sock, err)
			os.Exit(1)
		}
		_ = os.Chmod(sock, 0o600)
		defer os.Remove(sock)
	} else {
		ln, err = net.Listen("tcp", *listenAddr)
		if err != nil {
			fmt.Fprintf(os.Stderr, "dualwan-ipv6: listen tcp %s failed: %v\n", *listenAddr, err)
			os.Exit(1)
		}
	}

	httpSrv := &http.Server{
		Handler:           srvHandler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintf(os.Stderr, "dualwan-ipv6: http serve error: %v\n", err)
		}
	}()

	// Event-driven fast sync on wan_changed (debounced).
	wanTrig := make(chan struct{}, 1)
	go host.SubscribeWANEvents(ctx, func() {
		select {
		case wanTrig <- struct{}{}:
		default:
		}
	})

	// Background reconciliation loop (15s) + periodic summary heartbeat (60s).
	syncTicker := time.NewTicker(15 * time.Second)
	defer syncTicker.Stop()
	lastSummaryAt := time.Now()
	lastSummaryOK := initialSnap.OK
	lastSummaryCount := len(initialSnap.EffectiveWan2Macs)
	lastBugCleaned := initialSnap.TotalBugCleaned

	doSync := func() {
		snap := engine.Sync(ctx)
		changed := snap.OK != lastSummaryOK ||
			len(snap.EffectiveWan2Macs) != lastSummaryCount ||
			snap.TotalBugCleaned != lastBugCleaned
		if changed || time.Since(lastSummaryAt) >= 60*time.Second {
			host.ReportSummary(ctx, snap)
			lastSummaryAt = time.Now()
			lastSummaryOK = snap.OK
			lastSummaryCount = len(snap.EffectiveWan2Macs)
			lastBugCleaned = snap.TotalBugCleaned
		}
	}

	for {
		select {
		case <-ctx.Done():
			shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = httpSrv.Shutdown(shutCtx)
			cancel()
			cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 3*time.Second)
			engine.Cleanup(cleanCtx)
			cleanCancel()
			return
		case <-wanTrig:
			// Brief debounce for IPv6 RA / policy routes to settle after WAN event.
			select {
			case <-ctx.Done():
			case <-time.After(2 * time.Second):
				doSync()
			}
		case <-syncTicker.C:
			doSync()
		}
	}
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func defaultListenAddr() string {
	if p := strings.TrimSpace(os.Getenv("RPKG_ADMIN_PORT")); p != "" {
		return "127.0.0.1:" + p
	}
	return "127.0.0.1:19126"
}
