package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/tawanorg/claude-sync/internal/config"
	"github.com/tawanorg/claude-sync/internal/sync"
)

func TestNeedsPull(t *testing.T) {
	now := time.Now()
	iv := 30 * time.Second
	cases := []struct {
		name               string
		lastTick, lastPull time.Time
		want               bool
	}{
		{"first cycle", now.Add(-iv), time.Time{}, true},
		{"steady", now.Add(-iv), now.Add(-time.Minute), false},
		{"wake jump", now.Add(-5 * time.Minute), now.Add(-time.Minute), true},
		{"stale pull", now.Add(-iv), now.Add(-3 * time.Minute), true},
	}
	for _, c := range cases {
		if got := needsPull(now, c.lastTick, c.lastPull, iv); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestRenderPlist(t *testing.T) {
	p := renderPlist("/h/.claude-sync/bin/claude-sync", "/h/a&b/daemon.log")
	for _, want := range []string{
		"<string>com.claude-sync.daemon</string>",
		"<string>/h/.claude-sync/bin/claude-sync</string><string>daemon</string><string>run</string>",
		"<key>RunAtLoad</key><true/>", "<key>KeepAlive</key><true/>",
		"<key>ThrottleInterval</key><integer>60</integer>",
		"<string>Background</string>", "/h/a&amp;b/daemon.log",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("plist missing %q", want)
		}
	}
}

func TestDaemonInstallUninstall(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	oldL, oldOS := launchctl, daemonGOOS
	defer func() { launchctl, daemonGOOS = oldL, oldOS }()
	daemonGOOS = "darwin"
	var calls []string
	launchctl = func(args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		return nil, nil
	}

	if err := daemonInstall(); err != nil {
		t.Fatal(err)
	}
	plist := filepath.Join(home, "Library", "LaunchAgents", "com.claude-sync.daemon.plist")
	data, err := os.ReadFile(plist)
	if err != nil || !strings.Contains(string(data), filepath.Join(home, ".claude-sync", "bin", "claude-sync")) {
		t.Fatalf("plist not written correctly: %v", err)
	}
	if fi, err := os.Stat(filepath.Join(home, ".claude-sync", "bin", "claude-sync")); err != nil || fi.Mode().Perm()&0100 == 0 {
		t.Fatalf("binary copy missing or not executable: %v", err)
	}
	if len(calls) != 2 || !strings.HasPrefix(calls[0], "bootout gui/") || !strings.HasPrefix(calls[1], "bootstrap gui/") {
		t.Fatalf("unexpected launchctl calls: %v", calls)
	}

	if err := daemonUninstall(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(plist); !os.IsNotExist(err) {
		t.Fatal("plist not removed")
	}
	if err := daemonStatus(); err != nil {
		t.Fatal(err)
	}

	daemonGOOS = "windows"
	if err := daemonInstall(); err == nil {
		t.Fatal("expected unsupported error")
	}
}

func TestLogErrOnce(t *testing.T) {
	var lines []string
	logf := func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) }
	errs := map[string]string{}
	e := errors.New("desktop sessions dir unavailable")
	for i := 0; i < 3; i++ {
		logErrOnce(errs, "desktop push", e, logf)
	}
	if len(lines) != 1 {
		t.Fatalf("outage logged %d times, want 1: %v", len(lines), lines)
	}
	logErrOnce(errs, "desktop push", nil, logf) // recovered
	logErrOnce(errs, "desktop push", e, logf)   // new outage
	if len(lines) != 2 {
		t.Fatalf("new outage should log again: %v", lines)
	}
}

// A busy lock is not a usage error: cobra must not print usage for it.
func TestLockHeldSilencesUsage(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := config.ConfigDirPath()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.ConfigFilePath(), []byte("storage:\n  provider: webdav\n"), 0600); err != nil {
		t.Fatal(err)
	}
	release, err := sync.AcquireLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	for _, c := range []*cobra.Command{pushCmd(), pullCmd()} {
		err := c.RunE(c, nil)
		if !errors.Is(err, sync.ErrLocked) || !c.SilenceUsage {
			t.Errorf("%s: err=%v SilenceUsage=%v", c.Use, err, c.SilenceUsage)
		}
	}
}
