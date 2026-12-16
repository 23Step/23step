package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/23Step/23step/cli/internal/hooksinstall"
	"github.com/23Step/23step/cli/internal/localserver"
	"github.com/23Step/23step/cli/pkg/selfupdate"
)

func serveCmd(args []string) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	addr := fs.String("addr", envOr("STEP23_LOCAL_ADDR", "127.0.0.1:8787"), "listen address (loopback by default)")
	dataDir := fs.String("data", os.Getenv("STEP23_LOCAL_DIR"), "local data directory (default ~/.local/share/23step/local)")
	retainRaw := fs.String("retain", os.Getenv("STEP23_LOCAL_RETAIN"), "optional retention window for finalized runs (e.g. 14d, 72h; empty disables)")
	maxDiskRaw := fs.String("max-disk", os.Getenv("STEP23_LOCAL_MAX_DISK"), "optional max disk cap for runs/ (e.g. 2GB, 500MB; empty disables)")
	noPII := fs.Bool("no-pii", false, "disable PII redaction (secrets are still redacted)")
	token := fs.String("token", os.Getenv("STEP23_LOCAL_TOKEN"), "optional bearer token (required when binding non-loopback unless --allow-unauth-lan is set)")
	allowUnauthLAN := fs.Bool("allow-unauth-lan", false, "allow binding a non-loopback address without a bearer token")
	openBrowser := fs.Bool("open", false, "open the local replay UI in your default browser")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}

	if !localserver.IsLoopbackAddr(*addr) && strings.TrimSpace(*token) == "" && !*allowUnauthLAN {
		fmt.Fprintf(os.Stderr, "23step serve: refusing to bind non-loopback address %q without --token (or --allow-unauth-lan)\n", *addr)
		return 2
	}

	retain, err := parseRetentionDuration(*retainRaw)
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step serve: %v\n", err)
		return 2
	}
	maxDisk, err := localserver.ParseSizeBytes(*maxDiskRaw)
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step serve: %v\n", err)
		return 2
	}

	// Capture executable path at startup before any self-update atomic rename
	// unlinks the original inode so SIGUSR2 in-place reload execs the new binary.
	launchBinPath := resolveInitialServeBinaryPath()
	// Keep already-installed global hook scripts in sync with this CLI version.
	if selfupdate.AutoUpdateEnabled() {
		_, _ = hooksinstall.RefreshInstalledGlobalScripts("")
	}

	srv, err := localserver.New(localserver.Config{
		DataDir:      *dataDir,
		Token:        strings.TrimSpace(*token),
		RedactPII:    !*noPII,
		Retain:       retain,
		MaxDiskBytes: maxDisk,
		Version:      selfupdate.Version,
		PrefsFile:    localserver.DefaultSharedPrefsFile(),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step serve: %v\n", err)
		return 1
	}
	defer srv.Close()

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step serve: listen %s: %v\n", *addr, err)
		return 1
	}

	serveStatePath := writeServeState(srv.Store().Root(), ln.Addr().String(), args)
	defer cleanupServeState(serveStatePath, os.Getpid())

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	reloadCh, stopReload := registerServeReloadSignal()
	defer stopReload()
	srv.StartPruner(ctx)
	srv.StartStaleRunReaper(ctx)
	go startPeriodicAutoUpdateLoop(ctx, 30*time.Minute)

	httpSrv := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      0, // SSE stream stays open
	}

	displayURL := "http://" + ln.Addr().String()
	fmt.Printf("23step Open (local server) listening on %s\n", displayURL)
	fmt.Printf("  Replay UI:     %s\n", displayURL)
	fmt.Printf("  OTLP endpoint: %s/v1/traces\n", displayURL)
	fmt.Printf("  MCP endpoint:  %s/mcp  (stdio: 23step mcp-proxy --local)\n", displayURL)
	fmt.Printf("  Data dir:      %s (0700)\n", srv.Store().Root())
	fmt.Printf("  Quick hooks:   23step hooks install --global --local-server claude cursor codex gemini antigravity\n")
	fmt.Printf("  Quick MCP:     23step mcp install --global --local claude cursor codex gemini antigravity\n")
	if *openBrowser {
		openLocalBrowser(displayURL)
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- httpSrv.Serve(ln)
	}()

	select {
	case err := <-errCh:
		if err != nil && err != http.ErrServerClosed {
			fmt.Fprintf(os.Stderr, "23step serve: %v\n", err)
			return 1
		}
	case <-reloadCh:
		fmt.Fprintf(os.Stderr, "23step serve: reloading upgraded binary in-place...\n")
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = httpSrv.Shutdown(shutCtx)
		cancel()
		_ = srv.Close()
		if launchBinPath != "" {
			if err := execReplaceSelf(launchBinPath, os.Args); err != nil {
				fmt.Fprintf(os.Stderr, "23step serve: in-place reload failed: %v\n", err)
				return 1
			}
		}
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
	}
	return 0
}

func resolveInitialServeBinaryPath() string {
	exe, err := os.Executable()
	if err != nil || strings.TrimSpace(exe) == "" {
		return ""
	}
	exe = strings.TrimSuffix(exe, " (deleted)")
	if abs, err := filepath.Abs(exe); err == nil {
		exe = abs
	}
	if realDir, err := filepath.EvalSymlinks(filepath.Dir(exe)); err == nil {
		return filepath.Join(filepath.Clean(realDir), filepath.Base(exe))
	}
	return filepath.Clean(exe)
}

func parseRetentionDuration(raw string) (time.Duration, error) {
	s := strings.TrimSpace(strings.ToLower(raw))
	if s == "" || s == "0" {
		return 0, nil
	}
	if strings.HasSuffix(s, "d") {
		days, err := strconv.ParseFloat(strings.TrimSuffix(s, "d"), 64)
		if err != nil || days < 0 {
			return 0, fmt.Errorf("invalid --retain duration %q", raw)
		}
		return time.Duration(days * float64(24*time.Hour)), nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("invalid --retain duration %q", raw)
	}
	return d, nil
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func openLocalBrowser(url string) {
	switch runtime.GOOS {
	case "darwin":
		_ = exec.Command("open", url).Start()
	case "linux":
		_ = exec.Command("xdg-open", url).Start()
	case "windows":
		_ = exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	}
}
