package osbox

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestTmpdirKeepsLookupCachesInASeparateHome: with a home of its own, a
// workspace's TMPDIR is still private to each call and gone after it, but the
// toolchain lookup caches the call left there (xcrun_db) are in the next
// call's TMPDIR. Anything else, a killed build's work folder included, is not
// kept and never reaches the home or the worktree.
func TestTmpdirKeepsLookupCachesInASeparateHome(t *testing.T) {
	requireBackend(t)
	f := newWorktreeFixture(t)
	sb := f.sandbox()
	first := run(t, sb, f.shell(`printf '%s' "$TMPDIR"; echo db > "$TMPDIR/xcrun_db"; mkdir "$TMPDIR/go-build1"; head -c 4096 /dev/zero > "$TMPDIR/go-build1/big"`))
	if first.ExitCode != 0 || first.Stdout == "" || within(first.Stdout, f.home) {
		t.Fatalf("TMPDIR = %q (exit %d, stderr %s), want a private tmp", first.Stdout, first.ExitCode, first.Stderr)
	}
	// On Linux every call sees its private tmp at /tmp, which says nothing about
	// the host folder behind it: there the second call's listing is the proof.
	hostPath := runtime.GOOS != "linux"
	if _, err := os.Stat(first.Stdout); hostPath && !os.IsNotExist(err) {
		t.Fatalf("the private tmp outlived its call: %v", err)
	}
	second := run(t, sb, f.shell(`printf '%s|' "$TMPDIR"; cat "$TMPDIR/xcrun_db"; ls "$TMPDIR"`))
	dir, rest, _ := strings.Cut(second.Stdout, "|")
	if second.ExitCode != 0 || hostPath && dir == first.Stdout || !strings.HasPrefix(rest, "db\n") || strings.Contains(rest, "go-build1") {
		t.Fatalf("second call: exit %d stdout=%q stderr=%s", second.ExitCode, second.Stdout, second.Stderr)
	}
	kept, _ := os.ReadDir(filepath.Join(f.home, ".tmp"))
	if len(kept) != 1 || kept[0].Name() != "xcrun_db" {
		t.Fatalf("home .tmp holds %v, want only xcrun_db", kept)
	}
	if st := f.status(t); strings.TrimSpace(st) != "" {
		t.Fatalf("TMPDIR reached the worktree: %q", st)
	}

	// No separate home: the private tmp of each call, gone after it.
	plain := newFixture(t)
	bare := New(Options{RuntimeDir: testRuntimeDir})
	one := run(t, bare, plain.shell(`printf '%s' "$TMPDIR"; echo x > "$TMPDIR/xcrun_db"`))
	if one.ExitCode != 0 || one.Stdout == "" || within(one.Stdout, plain.ws) {
		t.Fatalf("plain TMPDIR = %q exit %d %s", one.Stdout, one.ExitCode, one.Stderr)
	}
	two := run(t, bare, plain.shell(`ls "$TMPDIR"`))
	if strings.Contains(two.Stdout, "xcrun_db") {
		t.Fatalf("a workspace without a home kept a tmp file: %q", two.Stdout)
	}
}

// TestTmpdirNeverFollowsALinkInTheHome: links the command left where the
// kept files go are never followed on the host: neither a link in place of
// .tmp nor one in place of a kept file has anything written at its target,
// and a link is not carried into the next call.
func TestTmpdirNeverFollowsALinkInTheHome(t *testing.T) {
	requireBackend(t)
	f := newWorktreeFixture(t)
	target := filepath.Join(f.root, "outside-target")
	if err := os.MkdirAll(f.home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(f.home, ".tmp")); err != nil {
		t.Fatal(err)
	}
	res := run(t, f.sandbox(), f.shell(`echo db > "$TMPDIR/xcrun_db"`))
	if res.ExitCode != 0 {
		t.Fatalf("exit %d %s", res.ExitCode, res.Stderr)
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatalf("the host followed the .tmp link: %v", err)
	}

	g := newWorktreeFixture(t)
	secret := filepath.Join(g.root, "secret")
	if err := os.WriteFile(secret, []byte("host secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(g.home, ".tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(g.home, ".tmp", "xcrun_db")); err != nil {
		t.Fatal(err)
	}
	sb := g.sandbox()
	read := run(t, sb, g.shell(`cat "$TMPDIR/xcrun_db" 2>/dev/null; echo new > "$TMPDIR/xcrun_db"`))
	if strings.Contains(read.Stdout, "host secret") {
		t.Fatalf("a link in the home carried a host file in: %q", read.Stdout)
	}
	if b, _ := os.ReadFile(secret); string(b) != "host secret\n" {
		t.Fatalf("the host wrote through the link: %q", b)
	}
	if info, err := os.Lstat(filepath.Join(g.home, ".tmp", "xcrun_db")); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("the kept file was not replaced by a regular file: %v %v", info, err)
	}
}
