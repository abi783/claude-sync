package sync

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestDetectChangesFastPathSkipsHashing(t *testing.T) {
	env := setupTestEnv(t)
	writeFile(t, env.claudeDir, "CLAUDE.md", "aaaa")
	path := filepath.Join(env.claudeDir, "CLAUDE.md")
	info, _ := os.Stat(path)
	// Record a bogus hash with matching size+mtime: fast path must trust it.
	env.syncer.state.UpdateFile("CLAUDE.md", info, "bogus")
	changes, err := env.syncer.state.DetectChanges(env.claudeDir, []string{"CLAUDE.md"})
	if err != nil || len(changes) != 0 {
		t.Fatalf("expected no changes via fast path, got %v %v", changes, err)
	}
	// Different mtime forces a hash, which differs from the bogus one.
	if err := os.Chtimes(path, time.Now(), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	changes, _ = env.syncer.state.DetectChanges(env.claudeDir, []string{"CLAUDE.md"})
	if len(changes) != 1 || changes[0].Action != "modify" {
		t.Fatalf("expected modify, got %v", changes)
	}
}

func TestUploadRecordsHashOfBytesRead(t *testing.T) {
	env := setupTestEnv(t)
	writeFile(t, env.claudeDir, "CLAUDE.md", "hello")
	if err := env.syncer.uploadFile(context.Background(), "CLAUDE.md"); err != nil {
		t.Fatal(err)
	}
	if got := env.syncer.state.GetFile("CLAUDE.md").Hash; got != HashBytes([]byte("hello")) {
		t.Fatalf("hash mismatch: %s", got)
	}
}

func TestSettleDefersRecentFiles(t *testing.T) {
	env := setupTestEnv(t)
	env.syncer.SetSettle(time.Hour)
	writeFile(t, env.claudeDir, "CLAUDE.md", "fresh")
	res, err := env.syncer.Push(context.Background())
	if err != nil || len(res.Uploaded) != 0 || len(res.Errors) != 0 {
		t.Fatalf("expected deferral, got %+v %v", res, err)
	}
	old := time.Now().Add(-2 * time.Hour)
	_ = os.Chtimes(filepath.Join(env.claudeDir, "CLAUDE.md"), old, old)
	res, _ = env.syncer.Push(context.Background())
	if len(res.Uploaded) != 1 {
		t.Fatalf("expected upload after settle, got %+v", res)
	}
}

func TestDownloadAtomicNoTempLeftovers(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()
	writeFile(t, env.claudeDir, "CLAUDE.md", "v1")
	if _, err := env.syncer.Push(ctx); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(env.claudeDir, "CLAUDE.md"))
	mt := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := env.syncer.downloadFile(ctx, "CLAUDE.md", "CLAUDE.md.age", &mt); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(env.claudeDir)
	if len(entries) != 1 {
		t.Fatalf("temp file leaked: %v", entries)
	}
	fi, _ := os.Stat(filepath.Join(env.claudeDir, "CLAUDE.md"))
	if !fi.ModTime().Equal(mt) || fi.Mode().Perm() != 0600 {
		t.Fatalf("mtime/perm wrong: %v %v", fi.ModTime(), fi.Mode())
	}
}

func TestAcquireLock(t *testing.T) {
	dir := t.TempDir()
	release, err := AcquireLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireLock(dir); !errors.Is(err, ErrLocked) {
		t.Fatalf("expected ErrLocked, got %v", err)
	}
	release()
	release2, err := AcquireLock(dir)
	if err != nil {
		t.Fatalf("re-acquire after release: %v", err)
	}
	release2()

	// Stale lock is taken over.
	lock := filepath.Join(dir, lockFileName)
	_ = os.WriteFile(lock, []byte("1"), 0600)
	old := time.Now().Add(-time.Hour)
	_ = os.Chtimes(lock, old, old)
	release3, err := AcquireLock(dir)
	if err != nil {
		t.Fatalf("stale lock not reclaimed: %v", err)
	}
	release3()
}

func TestAcquireLockTakesOverDeadHolder(t *testing.T) {
	dir := t.TempDir()
	lock := filepath.Join(dir, "sync.lock")

	// live holder (this process): fails fast
	if err := os.WriteFile(lock, []byte(fmt.Sprintf("%d\n", os.Getpid())), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireLock(dir); !errors.Is(err, ErrLocked) {
		t.Fatalf("live holder: want ErrLocked, got %v", err)
	}

	// fresh lock whose holder exited: taken over immediately
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lock, []byte(fmt.Sprintf("%d\n", cmd.Process.Pid)), 0600); err != nil {
		t.Fatal(err)
	}
	release, err := AcquireLock(dir)
	if err != nil {
		t.Fatalf("dead holder: want takeover, got %v", err)
	}
	release()
}
