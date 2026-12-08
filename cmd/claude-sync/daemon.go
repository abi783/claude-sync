package main

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/tawanorg/claude-sync/internal/claudesettings"
	"github.com/tawanorg/claude-sync/internal/config"
	"github.com/tawanorg/claude-sync/internal/sync"
)

const (
	daemonLabel    = "com.claude-sync.daemon"
	daemonInterval = 30 * time.Second
	daemonSettle   = 10 * time.Second
	daemonPullAge  = 2 * time.Minute
)

var (
	// launchctl and daemonGOOS are vars so tests never touch the real launchd.
	launchctl = func(args ...string) ([]byte, error) {
		return exec.Command("launchctl", args...).CombinedOutput()
	}
	daemonGOOS = runtime.GOOS
)

func daemonCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "daemon",
		Short: "Background sync (replaces the auto hooks) for the desktop app",
		Long: `Polls every 30s: pushes local changes, and pulls after wake from sleep or
every 2 minutes. Run 'claude-sync pull' manually once before installing.`,
	}
	cmd.AddCommand(
		&cobra.Command{Use: "run", Short: "Run the sync loop in the foreground", RunE: func(*cobra.Command, []string) error { return daemonRun() }},
		&cobra.Command{Use: "install", Short: "Install and start the launchd agent (macOS)", RunE: func(*cobra.Command, []string) error { return daemonInstall() }},
		&cobra.Command{Use: "uninstall", Short: "Stop and remove the launchd agent", RunE: func(*cobra.Command, []string) error { return daemonUninstall() }},
		&cobra.Command{Use: "status", Short: "Show launchd status and recent log lines", RunE: func(*cobra.Command, []string) error { return daemonStatus() }},
	)
	return cmd
}

func daemonLogPath() string { return filepath.Join(config.ConfigDirPath(), "daemon.log") }

func daemonPlistPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents", daemonLabel+".plist"), nil
}

func daemonUnsupported() error {
	if daemonGOOS == "darwin" {
		return nil
	}
	if daemonGOOS == "windows" {
		fmt.Println(`Windows is not supported yet. As a workaround, schedule a push every few minutes:
  schtasks /Create /SC MINUTE /MO 5 /TN claude-sync /TR "claude-sync push -q"`)
	}
	return fmt.Errorf("daemon install is not supported on %s yet", daemonGOOS)
}

// needsPull decides whether this cycle pulls before pushing: first cycle, a
// wall-clock jump (wake from sleep), or the last pull being old enough.
func needsPull(now, lastTick, lastPull time.Time, interval time.Duration) bool {
	return lastPull.IsZero() || now.Sub(lastTick) > 2*interval || now.Sub(lastPull) >= daemonPullAge
}

type namedSyncer struct {
	name string
	*sync.Syncer
}

// buildSyncers returns the main syncer then the desktop one (if enabled), in
// that order. A root with empty state is an error when strict (startup: the
// first pull must be manual) and skipped otherwise.
func buildSyncers(cfg *config.Config, strict bool, logf func(string, ...any)) ([]namedSyncer, error) {
	main, err := sync.NewSyncer(cfg, true)
	if err != nil {
		return nil, err
	}
	out := []namedSyncer{{"main", main}}
	if cfg.DesktopSessions {
		d, err := sync.NewDesktopSyncer(cfg, true)
		if err != nil {
			return nil, err
		}
		out = append(out, namedSyncer{"desktop", d})
	}
	var ready []namedSyncer
	for _, s := range out {
		if !s.HasState() {
			if strict {
				return nil, fmt.Errorf("%s root has no sync state; run 'claude-sync pull' manually first", s.name)
			}
			logf("skipping %s root: no sync state yet (run 'claude-sync pull')", s.name)
			continue
		}
		s.SetSettle(daemonSettle)
		ready = append(ready, s)
	}
	return ready, nil
}

// logErrOnce logs err only when it differs from the last one for key; nil clears it.
func logErrOnce(errs map[string]string, key string, err error, logf func(string, ...any)) {
	if err == nil {
		delete(errs, key)
	} else if errs[key] != err.Error() {
		errs[key] = err.Error()
		logf("%s error: %v", key, err)
	}
}

// daemonCycle runs one locked sync pass over every root, main before desktop.
//
// errs remembers the last error per root+operation so a persistent failure
// (e.g. desktop dir missing) is logged once per outage, not every cycle.
func daemonCycle(ctx context.Context, cfg *config.Config, pull bool, errs map[string]string, logf func(string, ...any)) {
	report := func(key string, err error) { logErrOnce(errs, key, err, logf) }
	release, err := sync.AcquireLock(config.ConfigDirPath())
	if err != nil {
		logf("skip cycle: %v", err)
		return
	}
	defer release()
	syncers, err := buildSyncers(cfg, false, logf)
	if err != nil {
		logf("error: %v", err)
		return
	}
	for _, s := range syncers {
		if pull {
			res, err := s.Pull(ctx)
			report(s.name+" pull", err)
			if err == nil {
				if n := len(res.Downloaded) + len(res.Conflicts) + len(res.Errors); n > 0 {
					logf("%s pull: %d downloaded, %d conflicts, %d errors", s.name, len(res.Downloaded), len(res.Conflicts), len(res.Errors))
				}
			}
		}
		res, err := s.Push(ctx)
		report(s.name+" push", err)
		if err == nil {
			if n := len(res.Uploaded) + len(res.Deleted) + len(res.Errors); n > 0 {
				logf("%s push: %d uploaded, %d deleted, %d errors", s.name, len(res.Uploaded), len(res.Deleted), len(res.Errors))
			}
		}
	}
}

func daemonRun() error {
	if err := os.MkdirAll(config.ConfigDirPath(), 0700); err != nil {
		return err
	}
	lf, err := os.OpenFile(daemonLogPath(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer func() { _ = lf.Close() }()
	logger := log.New(lf, "", log.LstdFlags)
	logf := func(f string, a ...any) { logger.Printf(f, a...) }

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if _, err := buildSyncers(cfg, true, logf); err != nil {
		logf("refusing to start: %v", err)
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logf("daemon started (interval %s)", daemonInterval)

	var lastPull time.Time
	errs := map[string]string{}
	lastTick := time.Now()
	for {
		now := time.Now()
		pull := needsPull(now, lastTick, lastPull, daemonInterval)
		lastTick = now
		// Reload config each cycle so `desktop enable` takes effect without a restart.
		if c, err := config.Load(); err == nil {
			cfg = c
		}
		daemonCycle(ctx, cfg, pull, errs, logf)
		if pull {
			lastPull = now
		}
		select {
		case <-ctx.Done():
			logf("daemon stopped")
			return nil
		case <-time.After(daemonInterval):
		}
	}
}

// renderPlist builds the launchd agent definition.
func renderPlist(exe, logPath string) string {
	esc := func(s string) string {
		var b bytes.Buffer
		_ = xml.EscapeText(&b, []byte(s))
		return b.String()
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key><string>%s</string>
	<key>ProgramArguments</key>
	<array><string>%s</string><string>daemon</string><string>run</string></array>
	<key>RunAtLoad</key><true/>
	<key>KeepAlive</key><true/>
	<key>ThrottleInterval</key><integer>60</integer>
	<key>ProcessType</key><string>Background</string>
	<key>StandardOutPath</key><string>%s</string>
	<key>StandardErrorPath</key><string>%s</string>
</dict>
</plist>
`, daemonLabel, esc(exe), esc(logPath), esc(logPath))
}

func copyExecutable(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".claude-sync-*.tmp")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := io.Copy(tmp, in); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0755); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dst)
}

func daemonTarget() string { return fmt.Sprintf("gui/%d/%s", os.Getuid(), daemonLabel) }

func daemonInstall() error {
	if err := daemonUnsupported(); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	plistPath, err := daemonPlistPath()
	if err != nil {
		return err
	}
	// launchd must not depend on the npm/wrapper path, so run a private copy.
	dst := filepath.Join(config.ConfigDirPath(), "bin", "claude-sync")
	if err := copyExecutable(exe, dst); err != nil {
		return fmt.Errorf("copying binary: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(plistPath), 0755); err != nil {
		return err
	}
	if err := os.WriteFile(plistPath, []byte(renderPlist(dst, daemonLogPath())), 0644); err != nil {
		return err
	}
	_, _ = launchctl("bootout", daemonTarget()) // ignore: may not be loaded
	if out, err := launchctl("bootstrap", fmt.Sprintf("gui/%d", os.Getuid()), plistPath); err != nil {
		return fmt.Errorf("launchctl bootstrap: %v: %s", err, strings.TrimSpace(string(out)))
	}

	// The daemon replaces the SessionStart/Stop hooks, which conflict with it.
	settingsPath := claudesettings.SettingsPath("")
	if settings, err := claudesettings.Load(settingsPath); err == nil && settings.DisableAutoSync() {
		if err := settings.Save(settingsPath); err == nil {
			fmt.Println("Removed claude-sync auto hooks from Claude Code settings (the daemon replaces them).")
		}
	}
	fmt.Printf("%s✓%s Daemon installed and started. Log: %s\n", colorGreen, colorReset, daemonLogPath())
	return nil
}

func daemonUninstall() error {
	if err := daemonUnsupported(); err != nil {
		return err
	}
	plistPath, err := daemonPlistPath()
	if err != nil {
		return err
	}
	_, _ = launchctl("bootout", daemonTarget())
	if err := os.Remove(plistPath); err != nil && !os.IsNotExist(err) {
		return err
	}
	fmt.Printf("%s✓%s Daemon stopped and removed.\n", colorGreen, colorReset)
	return nil
}

func daemonStatus() error {
	if err := daemonUnsupported(); err != nil {
		return err
	}
	if out, err := launchctl("print", daemonTarget()); err != nil {
		fmt.Println("Daemon not loaded.")
	} else {
		fmt.Println(strings.TrimSpace(string(out)))
	}
	if data, err := os.ReadFile(daemonLogPath()); err == nil {
		lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
		if len(lines) > 15 {
			lines = lines[len(lines)-15:]
		}
		fmt.Printf("\nRecent log (%s):\n%s\n", daemonLogPath(), strings.Join(lines, "\n"))
	}
	return nil
}
