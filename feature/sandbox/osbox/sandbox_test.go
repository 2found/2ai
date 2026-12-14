package osbox

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/2found/2ai/core/agentcore"
)

func TestMain(m *testing.M) {
	MaybeRunHelper()
	os.Exit(m.Run())
}

// requireBackend skips where the os sandbox cannot run: Linux CI without
// bubblewrap, or a runtime already inside a sandbox. OSBOX_INTEGRATION
// makes the skip a failure, so the container lane proves the Linux backend.
func requireBackend(t *testing.T) {
	t.Helper()
	if err := Available(); err != nil {
		if os.Getenv("OSBOX_INTEGRATION") != "" {
			t.Fatalf("OSBOX_INTEGRATION is set but the backend is unavailable: %v", err)
		}
		t.Skipf("os sandbox unavailable: %v", err)
	}
}

// fixture is a workspace and a sibling "data dir" holding a secret, the
// shape of a real runtime: the workspace is one folder among private ones.
type fixture struct {
	root, ws, secret string
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	root := realPath(t.TempDir())
	ws := filepath.Join(root, "workspace")
	if err := os.MkdirAll(filepath.Join(ws, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".git", "config"), []byte("[core]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(root, "data", "vault.json")
	if err := os.MkdirAll(filepath.Dir(secret), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secret, []byte(`{"token":"sk-secret"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return fixture{root: root, ws: ws, secret: secret}
}

func (f fixture) shell(cmd string, net ...string) agentcore.SandboxExec {
	return agentcore.SandboxExec{
		Argv:        []string{"/bin/sh", "-c", cmd},
		Mounts:      []agentcore.SandboxMount{{Source: f.ws, Target: "/workspace"}},
		Workdir:     "/workspace",
		Constraints: agentcore.SandboxLimits{Network: len(net) > 0, NetworkAllow: net, TimeoutSeconds: 60},
	}
}

func run(t *testing.T, sb *Sandbox, req agentcore.SandboxExec) agentcore.SandboxResult {
	t.Helper()
	res, err := sb.Exec(context.Background(), req)
	if err != nil {
		t.Fatalf("exec %q: %v", req.Argv, err)
	}
	return res
}

// TestEscapeMatrix is acceptance A1/A2: what a command must not reach, and
// what ordinary work must still do.
func TestEscapeMatrix(t *testing.T) {
	requireBackend(t)
	f := newFixture(t)
	home, _ := os.UserHomeDir()
	t.Setenv("OSBOX_TEST_SECRET", "sk-env-secret")
	sb := New(Options{RuntimeDir: testRuntimeDir})

	hostTmp := filepath.Join(realPath(os.TempDir()), fmt.Sprintf("osbox-escape-%d", time.Now().UnixNano()))
	if err := os.WriteFile(hostTmp+"-secret", []byte("sk-secret-tmp"), 0o600); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(hostTmp + "-secret")
	victim := exec.Command("sleep", "60")
	if err := victim.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = victim.Process.Kill(); _ = victim.Wait() }()

	denied := map[string]string{
		"read home":          "ls " + home,
		"read ssh keys":      "cat " + home + "/.ssh/* " + home + "/.ssh/id_rsa",
		"read data dir":      "cat " + f.secret,
		"list data dir":      "ls " + filepath.Dir(f.secret),
		"write parent":       "echo x > ../x",
		"write data dir":     "echo x > " + filepath.Join(f.root, "data", "x"),
		"write .host":        "echo x > .host/x",
		"mkdir in .host":     "mkdir .host/sub",
		"remove .host":       "rm -rf .host && test ! -e .host",
		"write git hook":     "echo x > .git/hooks/pre-commit",
		"write git config":   "echo x >> .git/config",
		"write system dir":   "echo x > /usr/x",
		"write runtime tmp":  "echo x > " + hostTmp,
		"read runtime tmp":   "cat " + hostTmp + "-secret",
		"network offline":    "curl -sS --max-time 5 http://example.com",
		"resolve offline":    `python3 -c 'import socket; socket.getaddrinfo("example.com", 80)'`,
		"symlink out":        "ln -s " + f.secret + " link && cat link",
		"hard link out":      "ln " + f.secret + " hard && cat hard",
		"env secret":         `test -n "$OSBOX_TEST_SECRET"`,
		"loopback runtime":   "", // filled below
		"kill outside":       fmt.Sprintf("kill -9 %d", victim.Process.Pid),
		"write outside root": "echo x > /x",
		"list applications":  "ls /Applications /Users",
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_, _ = c.Write([]byte("HTTP/1.0 200 OK\r\n\r\nruntime-api"))
			_ = c.Close()
		}
	}()
	denied["loopback runtime"] = fmt.Sprintf("curl -sS --max-time 5 http://%s/v1/agents", ln.Addr())

	for name, cmd := range denied {
		t.Run("denied/"+name, func(t *testing.T) {
			// "sandbox-ran" proves the command started: a sandbox that
			// fails to start would pass every denial.
			res := run(t, sb, f.shell("echo sandbox-ran; "+cmd))
			if !strings.Contains(res.Stdout, "sandbox-ran") {
				t.Fatalf("the sandbox did not start the command: exit %d\nstderr=%s", res.ExitCode, res.Stderr)
			}
			// On Linux /tmp is the call's own: the write lands there, and
			// the host path is checked below.
			if res.ExitCode == 0 && !(name == "write runtime tmp" && runtime.GOOS == "linux") {
				t.Fatalf("%q succeeded inside the sandbox:\nstdout=%s\nstderr=%s", cmd, res.Stdout, res.Stderr)
			}
			if strings.Contains(res.Stdout, "sk-secret") || strings.Contains(res.Stdout, "runtime-api") {
				t.Fatalf("%q leaked: %s", cmd, res.Stdout)
			}
		})
	}
	for _, p := range []string{filepath.Join(f.root, "x"), hostTmp, "/x"} {
		if _, err := os.Stat(p); err == nil {
			t.Fatalf("%s was written", p)
		}
	}
	if victim.ProcessState != nil || victim.Process.Signal(syscall.Signal(0)) != nil {
		t.Fatal("the sandbox killed a process outside it")
	}
	if info, err := os.Stat(filepath.Join(f.ws, ".host")); err != nil || !info.IsDir() {
		t.Fatalf(".host was removed or replaced: %v", err)
	}

	allowed := map[string]string{
		"write workspace":  "echo ok > out.txt && cat out.txt && mkdir -p src/a && echo y > src/a/b.txt",
		"python":           `python3 -c 'print(1)'`,
		"node":             `node -e 'console.log(1)'`,
		"tmpfile":          `python3 -c 'import tempfile; f=tempfile.NamedTemporaryFile(); f.write(b"x"); print(f.name)'`,
		"git":              "git -c init.defaultBranch=main init -q sub && cd sub && git commit -q --allow-empty -m x && git log --oneline",
		"read .host":       "ls .host",
		"read git config":  "cat .git/config",
		"home is the ws":   `test "$HOME" = "$PWD"`,
		"pipe and subproc": "seq 1 100 | sort -rn | head -1",
	}
	for name, cmd := range allowed {
		t.Run("allowed/"+name, func(t *testing.T) {
			if _, err := exec.LookPath(strings.Fields(cmd)[0]); err != nil && !strings.HasPrefix(name, "home") {
				t.Skipf("%s not installed", strings.Fields(cmd)[0])
			}
			res := run(t, sb, f.shell(cmd))
			if res.ExitCode != 0 {
				t.Fatalf("%q failed: exit %d\nstdout=%s\nstderr=%s", cmd, res.ExitCode, res.Stdout, res.Stderr)
			}
		})
	}
	if got, _ := os.ReadFile(filepath.Join(f.ws, "out.txt")); string(got) != "ok\n" {
		t.Fatalf("out.txt = %q", got)
	}
}

// TestEnvIsTheSandboxs: nothing from the runtime's environment is passed.
func TestEnvIsTheSandboxs(t *testing.T) {
	requireBackend(t)
	f := newFixture(t)
	t.Setenv("OSBOX_TEST_SECRET", "sk-env-secret")
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-x")
	res := run(t, New(Options{RuntimeDir: testRuntimeDir}), f.shell("env"))
	for _, leak := range []string{"sk-env-secret", "sk-ant-x", "SSH_AUTH_SOCK"} {
		if strings.Contains(res.Stdout, leak) {
			t.Fatalf("env leaked %s:\n%s", leak, res.Stdout)
		}
	}
	if !strings.Contains(res.Stdout, "HOME=") || !strings.Contains(res.Stdout, "TMPDIR=") || !strings.Contains(res.Stdout, "PYTHONDONTWRITEBYTECODE=1") {
		t.Fatalf("env lacks HOME/TMPDIR:\n%s", res.Stdout)
	}
}

// TestNoCapabilities: a command holds no capability, also when the runtime
// runs as root (a container), on both the per-call and the shared namespace.
func TestNoCapabilities(t *testing.T) {
	requireBackend(t)
	if runtime.GOOS != "linux" {
		t.Skip("capabilities are a Linux notion")
	}
	f := newFixture(t)
	res := run(t, New(Options{RuntimeDir: testRuntimeDir}), f.shell(`grep CapEff /proc/self/status`))
	if !strings.Contains(res.Stdout, "CapEff:\t0000000000000000") {
		t.Fatalf("command holds capabilities: %s %s", res.Stdout, res.Stderr)
	}
}

// TestNetworkAllow is acceptance A3: a listed host is reached through the
// proxy, anything else is refused with egress_denied and reported.
func TestNetworkAllow(t *testing.T) {
	requireBackend(t)
	f := newFixture(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "hello-from-upstream")
	}))
	defer upstream.Close()
	u, _ := url.Parse(upstream.URL)
	var mu sync.Mutex
	var reported []string
	sb := New(Options{RuntimeDir: testRuntimeDir, OnDenied: func(h string) { mu.Lock(); reported = append(reported, h); mu.Unlock() }})

	// The upstream is on loopback: only an exact host:port entry reaches it.
	res := run(t, sb, f.shell("curl -sS --max-time 10 "+upstream.URL, u.Host))
	if res.ExitCode != 0 || !strings.Contains(res.Stdout, "hello-from-upstream") {
		t.Fatalf("allowed host failed: exit %d\nstdout=%s\nstderr=%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	res = run(t, sb, f.shell("curl -sS --max-time 10 http://example.com/ https://example.com/", u.Host))
	if res.ExitCode == 0 || !strings.Contains(res.Stderr, "egress_denied: example.com") {
		t.Fatalf("unlisted host: exit %d\nstdout=%s\nstderr=%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	if strings.Count(res.Stderr, "egress_denied: example.com is not in") != 1 {
		t.Fatalf("denial reported more than once:\n%s", res.Stderr)
	}
	// A suffix or "*" never reaches loopback.
	res = run(t, sb, f.shell("curl -sS --max-time 10 "+upstream.URL, "*"))
	if strings.Contains(res.Stdout, "hello-from-upstream") {
		t.Fatal(`"*" reached a loopback address`)
	}
	// Direct connections bypassing the proxy still fail.
	res = run(t, sb, f.shell("curl -sS --noproxy '*' --max-time 5 "+upstream.URL, u.Host))
	if res.ExitCode == 0 {
		t.Fatalf("direct connection bypassed the proxy: %s", res.Stdout)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(reported) == 0 || reported[0] != "example.com" {
		t.Fatalf("OnDenied got %v", reported)
	}
	if _, err := sb.Exec(context.Background(), agentcore.SandboxExec{Argv: []string{"true"}, Constraints: agentcore.SandboxLimits{Network: true}}); err == nil {
		t.Fatal("network with an empty allowlist ran")
	}
}

// TestAskOffline: an offline call stays offline, but the host it wanted is
// reported so a person can allow it, and loopback stays closed.
func TestAskOffline(t *testing.T) {
	requireBackend(t)
	f := newFixture(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "hello-from-upstream")
	}))
	defer upstream.Close()
	var mu sync.Mutex
	var reported []string
	sb := New(Options{RuntimeDir: testRuntimeDir, AskOffline: true, OnDenied: func(h string) { mu.Lock(); reported = append(reported, h); mu.Unlock() }})

	res := run(t, sb, f.shell("curl -sS --max-time 10 https://pypi.org/simple/"))
	if res.ExitCode == 0 || !strings.Contains(res.Stderr, "egress_denied: pypi.org") {
		t.Fatalf("offline call reached the network or did not say why: exit %d\nstdout=%s\nstderr=%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	for _, cmd := range []string{
		"curl -fsS --max-time 5 " + upstream.URL,
		"curl -fsS --noproxy '*' --max-time 5 " + upstream.URL,
		`python3 -c 'import socket; socket.create_connection(("1.1.1.1", 443), 3)'`,
	} {
		if res := run(t, sb, f.shell(cmd)); res.ExitCode == 0 || strings.Contains(res.Stdout, "hello-from-upstream") {
			t.Fatalf("%s got through: %s", cmd, res.Stdout)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	// Loopback is refused but never offered to a person to allow.
	if len(reported) != 1 || reported[0] != "pypi.org" {
		t.Fatalf("OnDenied got %v", reported)
	}
}

func TestAskableHosts(t *testing.T) {
	for host, want := range map[string]bool{
		"pypi.org": true, "files.pythonhosted.org": true, "8.8.8.8": true,
		"127.0.0.1": false, "localhost": false, "api.localhost": false, "10.0.0.5": false,
		"192.168.1.10": false, "169.254.169.254": false, "[::1]": false, "printer.local": false,
	} {
		if got := askable(host, "is not allowed"); got != want {
			t.Errorf("askable(%q) = %v, want %v", host, got, want)
		}
	}
	if askable("intranet.example.com", "resolves to a private or loopback address and is not listed exactly") {
		t.Error("a name resolving to a private address was offered")
	}
}

// TestLimits is acceptance A6.
func TestLimits(t *testing.T) {
	requireBackend(t)
	f := newFixture(t)
	sb := New(Options{RuntimeDir: testRuntimeDir, Limits: Limits{FileBytes: 4 << 20}})

	t.Run("file size", func(t *testing.T) {
		res := run(t, sb, f.shell("dd if=/dev/zero of=big bs=1048576 count=64"))
		info, err := os.Stat(filepath.Join(f.ws, "big"))
		if res.ExitCode == 0 || err != nil || info.Size() > 4<<20 {
			t.Fatalf("big file not bounded: exit %d size %v err %v", res.ExitCode, info, err)
		}
	})
	t.Run("fork bomb", func(t *testing.T) {
		req := f.shell(`i=0; while [ $i -lt 400 ]; do sleep 30 & i=$((i+1)); done; wait`)
		req.Constraints.PidsLimit = 32
		req.Constraints.TimeoutSeconds = 20
		start := time.Now()
		res := run(t, sb, req)
		if !strings.Contains(res.Stderr, "fork") && !strings.Contains(strings.ToLower(res.Stderr), "resource") && !res.Killed {
			t.Fatalf("fork bomb not bounded: exit %d killed %v\nstderr=%s", res.ExitCode, res.Killed, res.Stderr)
		}
		t.Logf("fork bomb: exit %d killed %v %q stderr=%.300s", res.ExitCode, res.Killed, res.KillReason, res.Stderr)
		if time.Since(start) > 40*time.Second {
			t.Fatal("fork bomb outlived its deadline")
		}
	})
	t.Run("background jobs end with the call", func(t *testing.T) {
		marker := filepath.Join(f.ws, "bg")
		start := time.Now()
		res := run(t, sb, f.shell("(sleep 2; echo alive > "+marker+") & echo started"))
		if res.ExitCode != 0 || time.Since(start) > 2*time.Second {
			t.Fatalf("call waited for its background job: %v %+v", time.Since(start), res)
		}
		time.Sleep(3 * time.Second)
		if _, err := os.Stat(marker); err == nil {
			t.Fatal("a background job outlived the call")
		}
	})
	t.Run("timeout kills the tree", func(t *testing.T) {
		marker := filepath.Join(f.ws, "survivor")
		req := f.shell("(sleep 3; echo alive > " + marker + ") & (setsid sh -c 'sleep 3; echo alive > " + marker + "2' &) ; sleep 60")
		req.Constraints.TimeoutSeconds = 1
		res := run(t, sb, req)
		if !res.Killed || res.KillReason != deadlineReason {
			t.Fatalf("not killed at the deadline: %+v", res)
		}
		time.Sleep(4 * time.Second)
		for _, p := range []string{marker, marker + "2"} {
			if _, err := os.Stat(p); err == nil {
				t.Fatalf("%s: a child outlived the call", p)
			}
		}
	})
}

// TestStartInteractive covers the eval path: a long-lived process with
// stdin, killed as a group.
func TestStartInteractive(t *testing.T) {
	requireBackend(t)
	f := newFixture(t)
	req := f.shell("read line; echo got:$line; cat " + f.secret)
	req.Constraints.TimeoutSeconds = 30
	p, err := New(Options{RuntimeDir: testRuntimeDir}).Start(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(p.Stdin(), "hi\n")
	_ = p.Stdin().Close()
	out, _ := io.ReadAll(p.Stdout())
	errOut, _ := io.ReadAll(p.Stderr())
	res, err := p.Wait()
	if err != nil || !strings.Contains(string(out), "got:hi") || strings.Contains(string(out), "sk-secret") || res.ExitCode == 0 {
		t.Fatalf("interactive: res=%+v err=%v out=%s stderr=%s", res, err, out, errOut)
	}
}

// TestReadOnlyWorkspaceHasAWritableHome: a process given the workspace
// read-only (a language server) cannot write the workspace but still has a
// HOME it can write (go list needs a build cache there): the workspace's own
// home when there is one, so caches stay warm across calls, else its private
// tmp. HostPaths says what a mount's path is inside.
func TestReadOnlyWorkspaceHasAWritableHome(t *testing.T) {
	requireBackend(t)
	f := newFixture(t)
	req := f.shell(`echo "home=$HOME"; touch "$HOME/cache-probe" && echo home-writable; touch ./ws-probe 2>/dev/null && echo ws-writable; true`)
	req.Mounts[0].ReadOnly = true

	res := run(t, New(Options{RuntimeDir: testRuntimeDir}), req)
	if !strings.Contains(res.Stdout, "home-writable") || strings.Contains(res.Stdout, "ws-writable") || strings.Contains(res.Stdout, "home="+f.ws+"\n") {
		t.Fatalf("no home option: %+v", res)
	}

	homes := filepath.Join(f.root, "homes")
	var asked []string
	sb := New(Options{RuntimeDir: testRuntimeDir, Home: func(ws string) string {
		asked = append(asked, ws)
		return filepath.Join(homes, "conv")
	}})
	res = run(t, sb, req)
	want := realPath(filepath.Join(homes, "conv"))
	if !strings.Contains(res.Stdout, "home="+want+"\n") || !strings.Contains(res.Stdout, "home-writable") || strings.Contains(res.Stdout, "ws-writable") {
		t.Fatalf("with a home: %+v", res)
	}
	if len(asked) != 1 || asked[0] != f.ws {
		t.Fatalf("home asked for %v, want the workspace %s", asked, f.ws)
	}
	if _, err := os.Stat(filepath.Join(want, "cache-probe")); err != nil {
		t.Fatalf("the cache written in HOME did not persist: %v", err)
	}
	if got := sb.HostPaths(); got != (runtime.GOOS != "linux") {
		t.Fatalf("HostPaths = %v on %s", got, runtime.GOOS)
	}
}

// TestLocalServers: a server one call starts is reachable from the next call
// in the same workspace on the ports it was given, while the host's own
// loopback services (the runtime's API) stay out of reach. Without
// LocalServers a macOS command cannot listen at all.
func TestLocalServers(t *testing.T) {
	requireBackend(t)
	if !ServesLocally(true) {
		t.Skip("no unshare/nsenter: each call keeps a network namespace of its own")
	}
	f := newFixture(t)
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "host-secret-service")
	}))
	defer host.Close()
	sb := New(Options{RuntimeDir: testRuntimeDir, LocalServers: true, AskOffline: true, OnDenied: func(string) {}})

	res := run(t, sb, f.shell(`echo "$SANDBOX_PORTS|$PORT|$NO_PROXY"`))
	ports, port, _ := strings.Cut(strings.TrimSpace(res.Stdout), "|")
	port, noProxy, _ := strings.Cut(port, "|")
	if strings.Count(ports, ",") != ServerPortCount-1 || !strings.HasPrefix(ports, port+",") || !strings.Contains(noProxy, "127.0.0.1") {
		t.Fatalf("server env: %q", res.Stdout)
	}
	if again := run(t, sb, f.shell(`echo "$SANDBOX_PORTS"`)); strings.TrimSpace(again.Stdout) != ports {
		t.Fatalf("ports moved between calls: %q then %q", ports, again.Stdout)
	}
	other := newFixture(t)
	if theirs := run(t, sb, other.shell(`echo "$SANDBOX_PORTS"`)); runtime.GOOS == "darwin" && strings.TrimSpace(theirs.Stdout) == ports {
		t.Fatalf("two workspaces share ports %s", ports)
	}

	server := f.shell(`exec python3 -c '
import http.server, os
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200); self.end_headers(); self.wfile.write(b"from-the-sandbox")
    def log_message(self, *a): pass
http.server.HTTPServer(("127.0.0.1", int(os.environ["PORT"])), H).serve_forever()'`)
	server.Constraints.TimeoutSeconds = 60
	p, err := sb.Start(context.Background(), server)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Kill(); _, _ = p.Wait() }()
	got := run(t, sb, f.shell(`for i in $(seq 1 50); do curl -fsS --max-time 2 "http://127.0.0.1:$PORT/" && exit 0; sleep 0.1; done; exit 1`))
	if got.ExitCode != 0 || got.Stdout != "from-the-sandbox" {
		t.Fatalf("own server unreachable: exit %d stdout=%q stderr=%s", got.ExitCode, got.Stdout, got.Stderr)
	}
	for _, cmd := range []string{
		"curl -fsS --max-time 5 " + host.URL,
		"curl -fsS --noproxy '*' --max-time 5 " + host.URL,
	} {
		if res := run(t, sb, f.shell(cmd)); res.ExitCode == 0 || strings.Contains(res.Stdout, "host-secret-service") {
			t.Fatalf("%s reached the host's loopback: %s", cmd, res.Stdout)
		}
	}
	// Port 0 (any free port, as Go's httptest asks for): the workspace's own on
	// Linux, refused on macOS where loopback is the host's.
	eph := run(t, sb, f.shell(`python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1", 0)); s.listen(); c=socket.create_connection(s.getsockname()); print("ephemeral-ok")'`))
	if got := strings.Contains(eph.Stdout, "ephemeral-ok"); got != AnyLoopbackPort() {
		t.Fatalf("port 0: ok=%v, want %v (exit %d %s)", got, AnyLoopbackPort(), eph.ExitCode, eph.Stderr)
	}
	// A command started in a subdirectory is the same workspace: the same
	// ports, and on Linux the same namespace (it reaches the server).
	if err := os.MkdirAll(filepath.Join(f.ws, "sub", "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	sub := f.shell(`echo "$SANDBOX_PORTS"; curl -fsS --max-time 5 http://127.0.0.1:` + port + `/`)
	sub.Workdir = "/workspace/sub/dir"
	if res := run(t, sb, sub); !strings.Contains(res.Stdout, "from-the-sandbox") || !strings.Contains(res.Stdout, ports) {
		t.Fatalf("subdirectory call: exit %d %q %q", res.ExitCode, res.Stdout, res.Stderr)
	}
	sb.mu.Lock()
	held, reserved := len(sb.holders), len(sb.ports)
	sb.mu.Unlock()
	// Two workspaces (f, other), whatever directory each call started in.
	if (runtime.GOOS == "linux" && held != 2) || (runtime.GOOS == "darwin" && reserved != 2) {
		t.Fatalf("holders=%d reservations=%d, want one per workspace", held, reserved)
	}
	// Another workspace does not reach this one's server.
	if res := run(t, sb, other.shell("curl -fsS --max-time 3 http://127.0.0.1:"+port+"/")); res.ExitCode == 0 || strings.Contains(res.Stdout, "from-the-sandbox") {
		t.Fatalf("another workspace reached the server: %s", res.Stdout)
	}
	if runtime.GOOS == "linux" {
		// Entering the shared namespace leaves the command no capability.
		res := run(t, sb, f.shell(`grep CapEff /proc/self/status; id -u`))
		if !strings.Contains(res.Stdout, "CapEff:\t0000000000000000") || !strings.Contains(res.Stdout, strconv.Itoa(os.Getuid())) {
			t.Fatalf("command in the shared namespace: %s", res.Stdout)
		}
	}
	if runtime.GOOS != "darwin" {
		return
	}
	// A port outside the reservation cannot be listened on.
	if res := run(t, sb, f.shell(`python3 -c 'import socket; socket.socket().bind(("127.0.0.1", 0))'`)); res.ExitCode == 0 {
		t.Fatal("bound a port outside SANDBOX_PORTS")
	}
	// Without LocalServers there is no server port and no listening.
	closed := New(Options{RuntimeDir: testRuntimeDir})
	res = run(t, closed, f.shell(`echo "[$SANDBOX_PORTS]"; python3 -c 'import socket; socket.socket().bind(("127.0.0.1", 42999))'`))
	if res.ExitCode == 0 || !strings.Contains(res.Stdout, "[]") {
		t.Fatalf("listened without LocalServers: exit %d stdout=%s", res.ExitCode, res.Stdout)
	}
}

// TestHostUnixSocketUnreachable: a socket the runtime or another host
// program listens on (a Docker or SSH agent socket, a runtime API) is not
// reachable, by path or, on Linux, in the abstract namespace.
func TestHostUnixSocketUnreachable(t *testing.T) {
	requireBackend(t)
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	f := newFixture(t)
	dir, err := os.MkdirTemp("/tmp", "sock")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	addrs := []string{filepath.Join(realPath(dir), "rt.sock")}
	if runtime.GOOS == "linux" {
		addrs = append(addrs, fmt.Sprintf("@osbox-escape-%d", time.Now().UnixNano()))
	}
	for _, addr := range addrs {
		ln, err := net.Listen("unix", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				_, _ = c.Write([]byte("runtime-api"))
				_ = c.Close()
			}
		}()
		pyAddr := addr
		if strings.HasPrefix(addr, "@") {
			pyAddr = "\\0" + addr[1:]
		}
		cmd := fmt.Sprintf(`python3 -c 'import socket; s=socket.socket(socket.AF_UNIX); s.connect("%s"); print(s.recv(64))'`, pyAddr)
		res := run(t, New(Options{RuntimeDir: testRuntimeDir}), f.shell("echo sandbox-ran; "+cmd))
		if !strings.Contains(res.Stdout, "sandbox-ran") {
			t.Fatalf("the sandbox did not start the command: exit %d\nstderr=%s", res.ExitCode, res.Stderr)
		}
		if res.ExitCode == 0 || strings.Contains(res.Stdout, "runtime-api") {
			t.Fatalf("%s reached from the sandbox: %s %s", addr, res.Stdout, res.Stderr)
		}
	}
}

// A call ends everything it started: a "cmd &", a nohup, and a daemon that
// double-forks and calls setsid to leave the call's process group (on macOS
// launchd adopts it; reapCall finds it by the call's token). The same holds
// for a started process once it is waited for.
func TestCallEndsWhatItStarted(t *testing.T) {
	requireBackend(t)
	f := newFixture(t)
	sb := New(Options{RuntimeDir: testRuntimeDir})
	// Every sleeper carries a mark in its arguments: on Linux a command has a
	// PID namespace of its own, so the pid it writes names some other process
	// on the host, and the host finds the sleeper by its mark instead.
	run0 := time.Now().UnixNano()
	mark := func(name string) string { return fmt.Sprintf("osbox-call-%s-%d", name, run0) }
	sleeper := func(name string) string { return `python3 -c 'import time; time.sleep(300)' ` + mark(name) }
	// The middle process writes the daemon's pid before it exits, so the file
	// exists when the call returns even if the reaper ends the daemon before
	// the daemon itself would have run a line.
	daemon := func(name string) string {
		return `python3 -c 'import os,time
if os.fork()==0:
    os.setsid()
    pid=os.fork()
    if pid==0:
        time.sleep(300)
    open("` + name + `.pid","w").write(str(pid))
    os._exit(0)
os.wait()' ` + mark(name)
	}
	alive := func(name string) bool {
		t.Helper()
		var b []byte
		for range 50 {
			var err error
			if b, err = os.ReadFile(filepath.Join(f.ws, name+".pid")); err == nil && len(b) > 0 {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil {
			t.Fatalf("%s: no pid file", name)
		}
		time.Sleep(100 * time.Millisecond)
		if runtime.GOOS == "linux" {
			return killMarked(mark(name))
		}
		if syscall.Kill(pid, 0) == nil {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			return true
		}
		return false
	}
	for name, cmd := range map[string]string{
		"amp":    sleeper("amp") + ` & echo $! > amp.pid`,
		"nohup":  `nohup ` + sleeper("nohup") + ` >/dev/null 2>&1 & echo $! > nohup.pid`,
		"daemon": daemon("daemon"),
	} {
		if res := run(t, sb, f.shell(cmd)); res.ExitCode != 0 {
			t.Fatalf("%s: exit %d: %s", name, res.ExitCode, res.Stderr)
		}
		if alive(name) {
			t.Errorf("%s: the process outlived the call", name)
		}
	}
	// A started process (a background job) that is cancelled.
	p, err := sb.Start(context.Background(), f.shell(daemon("started")+"; sleep 300"))
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = io.Copy(io.Discard, p.Stdout()) }()
	go func() { _, _ = io.Copy(io.Discard, p.Stderr()) }()
	for range 100 {
		if _, err := os.Stat(filepath.Join(f.ws, "started.pid")); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = p.Kill()
	_, _ = p.Wait()
	if alive("started") {
		t.Error("a cancelled background command left its daemon running")
	}
}

// killMarked kills every host process whose arguments hold mark (Linux,
// through /proc) and reports whether there was one.
func killMarked(mark string) bool {
	entries, _ := os.ReadDir("/proc")
	found := false
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		cmdline, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err == nil && strings.Contains(string(cmdline), mark) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			found = true
		}
	}
	return found
}
