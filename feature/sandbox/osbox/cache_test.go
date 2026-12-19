package osbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/2found/2ai/core/agentcore"
)

// TestCacheIsSharedBetweenWorkspacesOfOneCache: two workspaces the host gives
// the same cache folder find each other's build cache, a workspace with none
// cannot reach it, and the caller's own GOCACHE wins.
func TestCacheIsSharedBetweenWorkspacesOfOneCache(t *testing.T) {
	requireBackend(t)
	root := realPath(t.TempDir())
	cache := filepath.Join(root, "project", "cache")
	a, b, other := filepath.Join(root, "wt-a"), filepath.Join(root, "wt-b"), filepath.Join(root, "scratch")
	for _, d := range []string{a, b, other} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sb := New(Options{RuntimeDir: testRuntimeDir, Cache: func(ws string) string {
		if ws == a || ws == b {
			return cache
		}
		return ""
	}})
	in := func(ws, cmd string) agentcore.SandboxExec {
		return agentcore.SandboxExec{Argv: []string{"/bin/sh", "-c", cmd}, Mounts: []agentcore.SandboxMount{{Source: ws, Target: "/workspace"}}, Workdir: "/workspace", Constraints: agentcore.SandboxLimits{TimeoutSeconds: 60}}
	}
	res := run(t, sb, in(a, `echo "$GOCACHE|$GOMODCACHE|$npm_config_cache|$npm_config_store_dir|$PIP_CACHE_DIR|$BUN_INSTALL_CACHE_DIR"; mkdir -p "$GOCACHE" && echo warm > "$GOCACHE/entry"`))
	wantEnv := strings.Join([]string{filepath.Join(cache, "go-build"), filepath.Join(cache, "go-mod"), filepath.Join(cache, "npm"), filepath.Join(cache, "pnpm-store"), filepath.Join(cache, "pip"), filepath.Join(cache, "bun")}, "|")
	if res.ExitCode != 0 || strings.TrimSpace(res.Stdout) != wantEnv {
		t.Fatalf("cache env: exit %d stdout=%q stderr=%s\nwant %s", res.ExitCode, res.Stdout, res.Stderr, wantEnv)
	}
	if res := run(t, sb, in(b, `cat "$GOCACHE/entry"`)); res.ExitCode != 0 || strings.TrimSpace(res.Stdout) != "warm" {
		t.Fatalf("the second workspace did not find the cache: exit %d %q %s", res.ExitCode, res.Stdout, res.Stderr)
	}
	if res := run(t, sb, in(other, `test -z "$GOCACHE" && ! cat `+filepath.Join(cache, "go-build", "entry")+` && echo closed`)); !strings.Contains(res.Stdout, "closed") {
		t.Fatalf("a workspace without the cache reached it: exit %d %q %s", res.ExitCode, res.Stdout, res.Stderr)
	}
	own := in(a, `printf '%s' "$GOCACHE"`)
	own.Env = map[string]string{"GOCACHE": "/workspace/own"}
	if res := run(t, sb, own); res.Stdout != "/workspace/own" {
		t.Fatalf("the caller's GOCACHE was replaced: %q", res.Stdout)
	}
}

// TestCacheMayNotBeTheHome: a cache folder that is or holds the host user's
// home is refused before anything runs.
func TestCacheMayNotBeTheHome(t *testing.T) {
	requireBackend(t)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip(err)
	}
	f := newFixture(t)
	sb := New(Options{RuntimeDir: testRuntimeDir, Cache: func(string) string { return home }})
	if _, err := sb.Exec(t.Context(), f.shell("true")); err == nil || !strings.Contains(err.Error(), "cache") {
		t.Fatalf("home as cache: err = %v", err)
	}
}
