package sync

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestMergeHistoryUnionDedupOrderIdempotent(t *testing.T) {
	l := []byte("{\"display\":\"b\",\"timestamp\":2}\n{\"display\":\"a\",\"timestamp\":1}\nnot json\n")
	r := []byte("{\"display\":\"b\",\"timestamp\":2}\n{\"display\":\"c\",\"timestamp\":3}\n")
	got := string(MergeHistory(l, r))
	want := "{\"display\":\"a\",\"timestamp\":1}\n{\"display\":\"b\",\"timestamp\":2}\n{\"display\":\"c\",\"timestamp\":3}\n"
	if got != want {
		t.Fatalf("got %q", got)
	}
	if again := string(MergeHistory([]byte(got), r)); again != got {
		t.Fatalf("not idempotent: %q", again)
	}
}

func TestPullMergesHistoryInsteadOfConflict(t *testing.T) {
	ctx := context.Background()
	a := setupTestEnv(t)
	b := setupTestEnv(t)
	b.syncer.storage = a.store

	writeFile(t, a.claudeDir, "history.jsonl", "{\"display\":\"base\",\"timestamp\":1}\n")
	if _, err := a.syncer.Push(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := b.syncer.Pull(ctx); err != nil {
		t.Fatal(err)
	}
	// Both devices append; A pushes first.
	writeFile(t, a.claudeDir, "history.jsonl", "{\"display\":\"base\",\"timestamp\":1}\n{\"display\":\"fromA\",\"timestamp\":2}\n")
	if _, err := a.syncer.Push(ctx); err != nil {
		t.Fatal(err)
	}
	writeFile(t, b.claudeDir, "history.jsonl", "{\"display\":\"base\",\"timestamp\":1}\n{\"display\":\"fromB\",\"timestamp\":3}\n")

	res, err := b.syncer.Pull(ctx)
	if err != nil || len(res.Conflicts) != 0 || len(res.Errors) != 0 {
		t.Fatalf("pull: %+v %v", res, err)
	}
	got := readFile(t, b.claudeDir, "history.jsonl")
	if !strings.Contains(got, "fromA") || !strings.Contains(got, "fromB") || strings.Count(got, "base") != 1 {
		t.Fatalf("not merged: %q", got)
	}
	matches, _ := filepath.Glob(filepath.Join(b.claudeDir, "history.jsonl.conflict.*"))
	if len(matches) != 0 {
		t.Fatal("conflict copy created")
	}
	// State untouched, so the next push uploads the union.
	if changes, _ := b.syncer.Status(ctx); len(changes) != 1 {
		t.Fatalf("expected history pending push, got %v", changes)
	}
}
