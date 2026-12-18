//go:build unix

package osbox

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A command in the workspace can `mkfifo .git`; reading it for the worktree
// pointer must give up at once instead of parking the runtime in openat.
func TestGitReadRootsIgnoresAPipe(t *testing.T) {
	root := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(root, ".git"), 0o644); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	done := make(chan []string, 1)
	go func() { done <- gitReadRoots(root) }()
	select {
	case got := <-done:
		if len(got) != 0 {
			t.Fatalf("gitReadRoots = %v, want none", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("gitReadRoots blocked on a pipe named .git")
	}
}

func TestReadPointerReadsARegularFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), ".git")
	if err := os.WriteFile(p, []byte("gitdir: /x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := readPointer(p); err != nil || string(got) != "gitdir: /x\n" {
		t.Fatalf("readPointer = %q, %v", got, err)
	}
	if _, err := readPointer(filepath.Join(filepath.Dir(p), "missing")); err == nil {
		t.Fatal("readPointer of a missing file returned no error")
	}
}
