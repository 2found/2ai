package osbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/2found/2ai/core/agentcore"
)

func gitFixture(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@x", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@x")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// worktreeFixture is a repository, one of its worktrees as the workspace, and
// a home directory beside it: the layout of a code project's conversation.
type worktreeFixture struct {
	root, repo, wt, home string
}

func newWorktreeFixture(t *testing.T) worktreeFixture {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	root := realPath(t.TempDir())
	f := worktreeFixture{root: root, repo: filepath.Join(root, "repo"), wt: filepath.Join(root, "code", "worktrees", "conv"), home: filepath.Join(root, "code", "homes", "conv")}
	if err := os.MkdirAll(f.repo, 0o755); err != nil {
		t.Fatal(err)
	}
	gitFixture(t, f.repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(f.repo, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitFixture(t, f.repo, "add", ".")
	gitFixture(t, f.repo, "commit", "-q", "--no-gpg-sign", "-m", "first")
	if err := os.MkdirAll(filepath.Dir(f.wt), 0o755); err != nil {
		t.Fatal(err)
	}
	gitFixture(t, f.repo, "worktree", "add", "-q", "-b", "agent/dev/x", f.wt, "main")
	return f
}

func (f worktreeFixture) sandbox() *Sandbox {
	return New(Options{RuntimeDir: testRuntimeDir, Home: func(workdir string) string {
		if realPath(workdir) == f.wt {
			return f.home
		}
		return ""
	}})
}

func (f worktreeFixture) shell(cmd string) agentcore.SandboxExec {
	return agentcore.SandboxExec{
		Argv:        []string{"/bin/sh", "-c", cmd},
		Mounts:      []agentcore.SandboxMount{{Source: f.wt, Target: "/workspace"}},
		Workdir:     "/workspace",
		Constraints: agentcore.SandboxLimits{TimeoutSeconds: 60},
	}
}

func (f worktreeFixture) status(t *testing.T) string {
	t.Helper()
	cmd := exec.Command("git", "status", "--porcelain", "--untracked-files=all")
	cmd.Dir = f.wt
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// TestWorktreeGitMetadataIsReadOnly: a code worktree's .git file and the
// repository's metadata (hooks, config, refs, objects, the worktree's own
// folder) cannot be written from the sandbox, while git can read them.
func TestWorktreeGitMetadataIsReadOnly(t *testing.T) {
	requireBackend(t)
	f := newWorktreeFixture(t)
	sb := f.sandbox()
	meta := filepath.Join(f.repo, ".git")
	wtMeta := filepath.Join(meta, "worktrees", filepath.Base(f.wt))
	if _, err := os.Stat(wtMeta); err != nil {
		t.Fatal(err)
	}
	denied := map[string]string{
		"rewrite worktree .git file": "echo 'gitdir: /tmp/elsewhere' > .git",
		"remove worktree .git file":  "rm -f .git && test ! -e .git",
		"append worktree .git file":  "echo x >> .git",
		"write repo hook":            "echo '#!/bin/sh' > " + filepath.Join(meta, "hooks", "pre-commit"),
		"write repo config":          "echo '[core]' >> " + filepath.Join(meta, "config"),
		"write repo HEAD":            "echo x > " + filepath.Join(meta, "HEAD"),
		"write repo ref":             "echo 0000000000000000000000000000000000000000 > " + filepath.Join(meta, "refs", "heads", "evil"),
		"write repo object":          "mkdir " + filepath.Join(meta, "objects", "zz"),
		"write repo packed refs":     "echo x > " + filepath.Join(meta, "packed-refs"),
		"write worktree config":      "echo x > " + filepath.Join(wtMeta, "config.worktree"),
		"write worktree HEAD":        "echo 'ref: refs/heads/main' > " + filepath.Join(wtMeta, "HEAD"),
		"write worktree gitdir":      "echo x > " + filepath.Join(wtMeta, "gitdir"),
		"write worktree index":       "echo x > " + filepath.Join(wtMeta, "index"),
		"write repo file":            "echo x >> " + filepath.Join(f.repo, "a.txt"),
		"new file in repo":           "echo x > " + filepath.Join(f.repo, "new.txt"),
		"git commit":                 "echo b > b.txt && git add b.txt && git commit -q -m b",
		"git branch":                 "git branch evil",
		"git config set":             "git config core.hooksPath /tmp/x",
		"git worktree add":           "git worktree add -q " + filepath.Join(f.root, "other") + " -b other",
		"read other worktree's data": "", // filled in below
	}
	delete(denied, "read other worktree's data")
	if runtime.GOOS == "linux" && within(f.root, "/tmp") {
		// The sandbox's /tmp is its own, so the repository's working files
		// are not visible at their host path and a write there lands in the
		// private tmp; the host check below proves nothing reached them.
		delete(denied, "write repo file")
		delete(denied, "new file in repo")
	}
	for name, cmd := range denied {
		t.Run("denied/"+name, func(t *testing.T) {
			res := run(t, sb, f.shell("echo sandbox-ran; "+cmd))
			if !strings.Contains(res.Stdout, "sandbox-ran") {
				t.Fatalf("the sandbox did not start the command: exit %d\nstderr=%s", res.ExitCode, res.Stderr)
			}
			if res.ExitCode == 0 {
				t.Fatalf("%q succeeded inside the sandbox:\nstdout=%s\nstderr=%s", cmd, res.Stdout, res.Stderr)
			}
		})
	}
	// Nothing a denied command tried is on the host.
	if got, _ := os.ReadFile(filepath.Join(f.wt, ".git")); !strings.HasPrefix(string(got), "gitdir: "+wtMeta) {
		t.Fatalf("the worktree .git file changed: %q", got)
	}
	for _, p := range []string{filepath.Join(meta, "refs", "heads", "evil"), filepath.Join(meta, "objects", "zz"), filepath.Join(meta, "hooks", "pre-commit"), filepath.Join(f.root, "other")} {
		if _, err := os.Lstat(p); err == nil {
			t.Fatalf("%s exists after a denied write", p)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(meta, "config")); strings.Contains(string(b), "hooksPath") || strings.Contains(string(b), "[core]\n[core]") {
		t.Fatalf("repo config changed:\n%s", b)
	}
	if got, _ := os.ReadFile(filepath.Join(f.repo, "a.txt")); string(got) != "a\n" {
		t.Fatalf("the repository's own checkout changed: %q", got)
	}
	// The branch did not move.
	cmd := exec.Command("git", "-C", f.wt, "rev-parse", "--abbrev-ref", "HEAD")
	if out, _ := cmd.Output(); strings.TrimSpace(string(out)) != "agent/dev/x" {
		t.Fatalf("HEAD = %q", out)
	}

	allowed := map[string]string{
		"git status":        "git status --porcelain",
		"git log":           "git log --oneline | grep first",
		"git diff":          "echo more >> a.txt && git diff --stat | grep a.txt",
		"git show":          "git show --stat HEAD",
		"git blame":         "git blame a.txt",
		"git grep":          "git grep -n a",
		"git ls-files":      "git ls-files | grep a.txt",
		"git rev-parse":     "git rev-parse --abbrev-ref HEAD | grep agent/dev/x",
		"write a file":      "mkdir -p src/x && echo y > src/x/y.txt && cat src/x/y.txt",
		"read the git file": "cat .git",
	}
	for name, cmd := range allowed {
		t.Run("allowed/"+name, func(t *testing.T) {
			res := run(t, sb, f.shell(cmd))
			if res.ExitCode != 0 {
				t.Fatalf("%q failed: exit %d\nstdout=%s\nstderr=%s", cmd, res.ExitCode, res.Stdout, res.Stderr)
			}
		})
	}
	if got, _ := os.ReadFile(filepath.Join(f.wt, "src", "x", "y.txt")); string(got) != "y\n" {
		t.Fatalf("the worktree write is missing: %q", got)
	}
}

// TestWorktreeHomeStaysOutOfTheWorktree: HOME is a folder of its own that the
// sandbox may write, so what npm, pip, go and git leave in $HOME and its
// caches never shows up in the worktree's git status, and so is never
// committed.
func TestWorktreeHomeStaysOutOfTheWorktree(t *testing.T) {
	requireBackend(t)
	f := newWorktreeFixture(t)
	sb := f.sandbox()
	// What the tools do at exit: the update-notifier stamp npm writes under
	// ~/.npm, pip's ~/.cache/pip, and the usual dotfiles.
	res := run(t, sb, f.shell(`test "$HOME" = "`+f.home+`" || { echo "HOME=$HOME"; exit 3; }
mkdir -p "$HOME/.npm/_logs" "$HOME/.cache/pip/http" "$HOME/.config/x" "$HOME/go/pkg/mod"
echo stamp > "$HOME/.npm/_update-notifier-last-checked"
echo log > "$HOME/.npm/_logs/debug.log"
echo wheel > "$HOME/.cache/pip/http/w"
echo rc > "$HOME/.bash_history"
echo mod > "$HOME/go/pkg/mod/m"
echo real > real.txt
git status --porcelain | grep -q real.txt`))
	if res.ExitCode != 0 {
		t.Fatalf("home setup failed: exit %d\nstdout=%s\nstderr=%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	for _, p := range []string{".npm/_update-notifier-last-checked", ".cache/pip/http/w", ".bash_history", "go/pkg/mod/m"} {
		if _, err := os.Stat(filepath.Join(f.home, p)); err != nil {
			t.Errorf("%s did not land in the home folder: %v", p, err)
		}
		if _, err := os.Lstat(filepath.Join(f.wt, p)); err == nil {
			t.Errorf("%s was written into the worktree", p)
		}
	}
	st := f.status(t)
	if strings.TrimSpace(st) != "?? real.txt" {
		t.Fatalf("git status of the worktree = %q, want only the file the agent made", st)
	}
	// A command started in a subdirectory has the same home, outside.
	if err := os.MkdirAll(filepath.Join(f.wt, "src", "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	req := f.shell(`test "$HOME" = "` + f.home + `" || { echo "HOME=$HOME"; exit 3; }`)
	req.Workdir = "/workspace/src/pkg"
	if res := run(t, sb, req); res.ExitCode != 0 {
		t.Fatalf("subdirectory home: exit %d %s %s", res.ExitCode, res.Stdout, res.Stderr)
	}
	// Git in the sandbox still has an identity from the home it was given.
	res = run(t, sb, f.shell("git var GIT_AUTHOR_IDENT"))
	if res.ExitCode != 0 {
		t.Fatalf("git has no identity: %s", res.Stderr)
	}
	// The home folder is the call's own: another workspace gets none, and the
	// home is not reachable from a sibling workspace's sandbox.
	other := filepath.Join(f.root, "scratch")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	res = run(t, sb, agentcore.SandboxExec{
		Argv:        []string{"/bin/sh", "-c", `test "$HOME" = "$PWD" && ! ls ` + f.home + ` && echo ok`},
		Mounts:      []agentcore.SandboxMount{{Source: other, Target: "/workspace"}},
		Workdir:     "/workspace",
		Constraints: agentcore.SandboxLimits{TimeoutSeconds: 60},
	})
	if res.ExitCode != 0 || !strings.Contains(res.Stdout, "ok") {
		t.Fatalf("a plain scratch changed: exit %d\nstdout=%s\nstderr=%s", res.ExitCode, res.Stdout, res.Stderr)
	}
}

func TestGitReadRoots(t *testing.T) {
	f := newWorktreeFixture(t)
	got := gitReadRoots(f.wt)
	if len(got) != 1 || got[0] != realPath(filepath.Join(f.repo, ".git")) {
		t.Fatalf("worktree roots = %v", got)
	}
	// A plain checkout and a scratch have nothing to add.
	if got := gitReadRoots(f.repo); len(got) != 0 {
		t.Fatalf("plain checkout roots = %v", got)
	}
	if got := gitReadRoots(t.TempDir()); len(got) != 0 {
		t.Fatalf("scratch roots = %v", got)
	}
	// A hostile pointer is not followed to a place that is not a git dir.
	bad := t.TempDir()
	if err := os.WriteFile(filepath.Join(bad, ".git"), []byte("gitdir: /etc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := gitReadRoots(bad); len(got) != 0 {
		t.Fatalf("a pointer to /etc added read roots: %v", got)
	}
}
