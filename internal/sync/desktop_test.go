package sync

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tawanorg/claude-sync/internal/config"
	"github.com/tawanorg/claude-sync/internal/crypto"
)

const deskFile = "acct/org/local_abc.json"

// newDesktopEnv builds a desktop-root syncer on the given store with its own
// "home" so path rewriting between two devices can be exercised.
func newDesktopEnv(t *testing.T, store *mockStorage, home string) (*Syncer, string) {
	t.Helper()
	tmp := t.TempDir()
	keyPath := filepath.Join(tmp, "age-key.txt")
	if err := crypto.GenerateKeyFromPassphrase(keyPath, "test-passphrase"); err != nil {
		t.Fatal(err)
	}
	enc, err := crypto.NewEncryptor(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	state, err := LoadStateFile(filepath.Join(tmp, config.DesktopStateFile))
	if err != nil {
		t.Fatal(err)
	}
	mapper, err := NewPathMapper(home, nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(tmp, "sessions")
	_ = os.MkdirAll(dir, 0755)
	return &Syncer{
		storage: store, encryptor: enc, state: state, claudeDir: dir, quiet: true,
		cfg: &config.Config{}, paths: mapper,
		prefix: DesktopPrefix, portable: func(p string) bool { return strings.HasSuffix(p, ".json") }, include: includeDesktopPath,
	}, dir
}

func TestDesktopRoundTripRewritesHome(t *testing.T) {
	ctx := context.Background()
	store := newMockStorage()
	a, dirA := newDesktopEnv(t, store, "/Users/alice")
	b, dirB := newDesktopEnv(t, store, "/Users/bob")

	writeFile(t, dirA, deskFile, `{"cwd":"/Users/alice/proj","title":"hi"}`)
	writeFile(t, dirA, "acct/org/scheduled-tasks.json", `{}`)
	writeFile(t, dirA, "acct/org/waiting-input/x.json", `{}`)
	writeFile(t, dirA, "acct/org/local_abc.json.conflict.20240101", `{}`)
	res, err := a.Push(ctx)
	if err != nil || len(res.Uploaded) != 1 || len(res.Errors) != 0 {
		t.Fatalf("push: %+v %v", res, err)
	}
	if _, err := store.Download(ctx, DesktopPrefix+deskFile+".age"); err != nil {
		t.Fatalf("expected _desktop/ key: %v", err)
	}
	if _, err := store.Download(ctx, DesktopPrefix+ManifestKey+".age"); err != nil {
		t.Fatalf("expected per-prefix manifest: %v", err)
	}
	if _, err := store.Download(ctx, ManifestKey+".age"); err == nil {
		t.Fatal("desktop push must not write the main manifest")
	}

	res, err = b.Pull(ctx)
	if err != nil || len(res.Downloaded) != 1 {
		t.Fatalf("pull: %+v %v", res, err)
	}
	if got := readFile(t, dirB, deskFile); !strings.Contains(got, "/Users/bob/proj") || strings.Contains(got, "alice") {
		t.Fatalf("path not rewritten: %s", got)
	}
}

func TestMainAndDesktopRootsIgnoreEachOther(t *testing.T) {
	ctx := context.Background()
	env := setupTestEnv(t)
	desk, dirD := newDesktopEnv(t, env.store, "/Users/alice")

	writeFile(t, env.claudeDir, "CLAUDE.md", "main")
	writeFile(t, dirD, deskFile, `{"a":1}`)
	if _, err := env.syncer.Push(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := desk.Push(ctx); err != nil {
		t.Fatal(err)
	}

	// A fresh main device must not pull _desktop/ files...
	env2 := setupTestEnv(t)
	env2.syncer.storage = env.store
	if _, err := env2.syncer.Pull(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(env2.claudeDir, "_desktop")); err == nil {
		t.Fatal("main root pulled _desktop/")
	}
	// ...and a fresh desktop device must not pull main files.
	desk2, dirD2 := newDesktopEnv(t, env.store, "/Users/alice")
	res, err := desk2.Pull(ctx)
	if err != nil || len(res.Downloaded) != 1 || len(res.Errors) != 0 {
		t.Fatalf("desktop pull: %+v %v", res, err)
	}
	if _, err := os.Stat(filepath.Join(dirD2, "CLAUDE.md")); err == nil {
		t.Fatal("desktop root pulled main files")
	}
	diff, _ := env.syncer.Diff(ctx)
	for _, d := range diff {
		if strings.HasPrefix(d.Path, "_desktop") {
			t.Fatalf("main diff leaked desktop: %s", d.Path)
		}
	}
}

func TestDesktopPushSkipsInvalidJSON(t *testing.T) {
	desk, dir := newDesktopEnv(t, newMockStorage(), "/Users/alice")
	writeFile(t, dir, deskFile, `{"torn":`)
	res, err := desk.Push(context.Background())
	if err != nil || len(res.Uploaded) != 0 || len(res.Errors) != 0 {
		t.Fatalf("torn json must be deferred silently: %+v %v", res, err)
	}
	writeFile(t, dir, deskFile, `{"ok":true}`)
	res, _ = desk.Push(context.Background())
	if len(res.Uploaded) != 1 {
		t.Fatalf("valid json should upload: %+v", res)
	}
}

func TestDesktopPushRefusesMissingDir(t *testing.T) {
	desk, dir := newDesktopEnv(t, newMockStorage(), "/Users/alice")
	_ = os.RemoveAll(dir)
	if _, err := desk.Push(context.Background()); err == nil {
		t.Fatal("expected error for missing desktop dir")
	}
}

func TestIncludeDesktopPath(t *testing.T) {
	cases := map[string]bool{
		".": true, "acct": true, "acct/org": true, deskFile: true,
		"scheduled-tasks.json": false, "acct/org/scheduled-tasks.json": false,
		"waiting-input": true, "waiting-input/x.json": false,
		"acct/org/local_abc.json.conflict.1": false, "acct/org/waiting-input": false,
	}
	for in, want := range cases {
		if got := includeDesktopPath(in); got != want {
			t.Errorf("include(%q)=%v want %v", in, got, want)
		}
	}
}

func TestDesktopConfigHelpers(t *testing.T) {
	c := &config.Config{DesktopDirOverride: "/x"}
	if c.DesktopDir() != "/x" {
		t.Fatal("override ignored")
	}
	if d := (&config.Config{}).DesktopDir(); d != "" && !strings.HasSuffix(d, filepath.Join("Claude", "claude-code-sessions")) {
		t.Fatalf("unexpected default: %s", d)
	}
}

func TestDesktopConflictCopyNotTracked(t *testing.T) {
	a, _ := newDesktopEnv(t, newMockStorage(), "/Users/alice")
	p := "acct/org/local_abc.json.conflict.20260101-000000"
	if err := a.writeLocal(p, []byte(`{}`), nil); err != nil {
		t.Fatal(err)
	}
	if a.state.GetFile(p) != nil {
		t.Fatal("conflict copy must not enter desktop state (push would delete it remotely)")
	}
}
