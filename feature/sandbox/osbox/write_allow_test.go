package osbox

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A folder in WriteAllow is writable at its own real path and nothing else
// is: a sibling folder, the runtime's data, and what a workspace also keeps
// read-only (.host, git hooks and config) stay out of the command's reach. A
// folder in ReadAllow only reads. The whole disk and the home are ignored
// whatever the caller passes.
func TestWriteAllowWrites(t *testing.T) {
	requireBackend(t)
	f := newFixture(t)
	proj := filepath.Join(f.root, "proj")
	other := filepath.Join(f.root, "other")
	for _, dir := range []string{filepath.Join(proj, ".git", "hooks"), filepath.Join(proj, ".host"), other} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for path, body := range map[string]string{
		filepath.Join(proj, "a.txt"):          "alpha\n",
		filepath.Join(proj, ".git", "config"): "[core]\n",
		filepath.Join(proj, ".host", "keep"):  "runtime\n",
		filepath.Join(other, "b.txt"):         "beta\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sb := New(Options{RuntimeDir: testRuntimeDir, WriteAllow: []string{proj}})
	ok := func(cmd string) string {
		t.Helper()
		res := run(t, sb, f.shell(cmd))
		if res.ExitCode != 0 {
			t.Fatalf("%s: exit %d: %s%s", cmd, res.ExitCode, res.Stdout, res.Stderr)
		}
		return res.Stdout
	}
	refused := func(cmd string) {
		t.Helper()
		if res := run(t, sb, f.shell(cmd)); res.ExitCode == 0 {
			t.Fatalf("%s succeeded: %s", cmd, res.Stdout)
		}
	}

	ok("echo made > " + proj + "/new.txt && echo more >> " + proj + "/a.txt && mkdir " + proj + "/sub && touch " + proj + "/sub/c")
	if got, _ := os.ReadFile(filepath.Join(proj, "new.txt")); string(got) != "made\n" {
		t.Fatalf("new.txt = %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(proj, "a.txt")); string(got) != "alpha\nmore\n" {
		t.Fatalf("a.txt = %q", got)
	}
	if out := ok("cat " + proj + "/a.txt"); !strings.Contains(out, "alpha") {
		t.Fatalf("read back %q", out)
	}
	// Beside it and above it, nothing on the host is writable. On Linux the
	// command's /tmp is its private tmp, so a path under the host's /tmp may
	// be written there: what counts is that the host's file is untouched.
	untouched := func(cmd, path, want string) {
		t.Helper()
		run(t, sb, f.shell(cmd))
		if got, err := os.ReadFile(path); want == "" && err == nil || want != "" && string(got) != want {
			t.Fatalf("%s changed the host's %s: %q, %v", cmd, path, got, err)
		}
	}
	untouched("echo x > "+other+"/b.txt", filepath.Join(other, "b.txt"), "beta\n")
	untouched("echo x > "+other+"/new.txt", filepath.Join(other, "new.txt"), "")
	untouched("echo x > "+f.root+"/top.txt", filepath.Join(f.root, "top.txt"), "")
	untouched("echo x > "+f.secret, f.secret, `{"token":"sk-secret"}`)
	// The folder keeps what a workspace keeps.
	refused("echo x > " + proj + "/.host/new")
	refused("echo x >> " + proj + "/.git/config")
	refused("echo '#!/bin/sh' > " + proj + "/.git/hooks/pre-commit")
	// It is read with the rest of the folder, and the git files stay readable.
	ok("cat " + proj + "/.git/config > /dev/null && cat " + proj + "/.host/keep > /dev/null")
	// A removal through a link in the folder cannot leave it either.
	refused("ln -s " + other + "/b.txt " + proj + "/lnk && echo x > " + proj + "/lnk")

	// A read-only folder reads and never writes.
	ro := New(Options{RuntimeDir: testRuntimeDir, ReadAllow: []string{proj}})
	if res := run(t, ro, f.shell("cat "+proj+"/a.txt")); res.ExitCode != 0 {
		t.Fatalf("read_allow read: %s", res.Stderr)
	}
	if res := run(t, ro, f.shell("echo x > "+proj+"/ro.txt")); res.ExitCode == 0 {
		t.Fatal("a read_allow folder was written")
	}
	// The whole disk and the home are never mounted writable.
	home, _ := os.UserHomeDir()
	for _, bad := range []string{"/", home, filepath.Dir(home)} {
		if real, ok := writableFolder(bad); ok {
			t.Errorf("writableFolder(%q) = %q", bad, real)
		}
	}
	if real, ok := writableFolder(proj); !ok || real != realPath(proj) {
		t.Errorf("writableFolder(%q) = %q, %v", proj, real, ok)
	}
	if _, ok := writableFolder(filepath.Join(f.root, "missing")); ok {
		t.Error("a missing folder was accepted")
	}
}

// Both renderers give a granted folder what the live test above proves on this
// machine: writable at its own path, with the runtime's and git's files bound
// or denied read-only. (Bubblewrap itself runs only on Linux.)
func TestWriteAllowRendersOnBothBackends(t *testing.T) {
	root := realPath(t.TempDir())
	proj := filepath.Join(root, "proj")
	for _, d := range []string{filepath.Join(proj, ".git", "hooks"), filepath.Join(proj, ".host")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(proj, ".git", "config"), []byte("[core]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	protected := grantProtected(proj, testRuntimeDir)
	if len(protected) != 3 {
		t.Fatalf("protected = %v", protected)
	}
	// Nothing is made in the person's folder to protect it.
	bare := filepath.Join(root, "bare")
	if err := os.MkdirAll(bare, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := grantProtected(bare, testRuntimeDir); len(got) != 0 {
		t.Fatalf("bare folder protects %v", got)
	}
	if _, err := os.Stat(filepath.Join(bare, ".host")); err == nil {
		t.Fatal("grantProtected made .host in a granted folder")
	}
	p := Policy{Tmp: filepath.Join(root, "tmp"), Mounts: []Mount{{Source: proj, Target: proj}}, Protected: protected}
	profile := Seatbelt(p)
	for _, want := range []string{`(require-all (subpath "` + proj + `")`, `(require-not (subpath "` + filepath.Join(proj, ".host") + `"))`, `(require-not (subpath "` + filepath.Join(proj, ".git", "config") + `"))`} {
		if !strings.Contains(profile, want) {
			t.Errorf("seatbelt profile lacks %s:\n%s", want, profile)
		}
	}
	args := strings.Join(bwrapArgs(p, nil, "", "", proj, nil), " ")
	for _, want := range []string{"--bind " + proj + " " + proj, "--ro-bind " + filepath.Join(proj, ".host") + " " + filepath.Join(proj, ".host"), "--ro-bind " + filepath.Join(proj, ".git", "hooks") + " " + filepath.Join(proj, ".git", "hooks")} {
		if !strings.Contains(args, want) {
			t.Errorf("bwrap arguments lack %q:\n%s", want, args)
		}
	}
}

// A granted folder that holds repositories keeps each one's hooks and config
// read-only, not only those of a repository at its root; dependency trees are
// not searched.
func TestGrantProtectsNestedRepositories(t *testing.T) {
	root := realPath(t.TempDir())
	for _, d := range []string{"app/.git/hooks", "org/team/lib/.git/hooks", "web/node_modules/dep/.git/hooks"} {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(d)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	got := grantProtected(root, testRuntimeDir)
	for _, want := range []string{"app/.git/hooks", "org/team/lib/.git/hooks"} {
		if !slices.Contains(got, filepath.Join(root, filepath.FromSlash(want))) {
			t.Fatalf("%s not protected: %v", want, got)
		}
	}
	if slices.Contains(got, filepath.Join(root, "web", "node_modules", "dep", ".git", "hooks")) {
		t.Fatalf("a dependency tree was searched: %v", got)
	}
}
