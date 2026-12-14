package osbox

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAllowlist(t *testing.T) {
	a := NewAllowlist([]string{"pypi.org", "api.example.com:8443", "10.0.0.5", " ", "PyPI.org"})
	cases := []struct {
		host, port  string
		ok, exact   bool
		description string
	}{
		{"pypi.org", "443", true, true, "listed host"},
		{"files.pypi.org", "443", true, false, "subdomain"},
		{"notpypi.org", "443", false, false, "suffix without a dot"},
		{"pypi.org", "22", false, false, "port-less entry is 80/443 only"},
		{"api.example.com", "8443", true, true, "explicit port"},
		{"api.example.com", "443", false, false, "explicit port only"},
		{"10.0.0.5", "443", true, true, "listed IP"},
		{"5.0.0.10", "443", false, false, "other IP"},
		{"pypi.org.", "443", true, true, "trailing dot"},
	}
	for _, c := range cases {
		ok, exact := a.Permits(c.host, c.port)
		if ok != c.ok || exact != c.exact {
			t.Errorf("%s: Permits(%s, %s) = %v, %v", c.description, c.host, c.port, ok, exact)
		}
	}
	star := NewAllowlist([]string{"*"})
	if ok, exact := star.Permits("example.com", "443"); !ok || exact {
		t.Errorf(`"*" should admit a public name, not exactly`)
	}
	if ok, _ := star.Permits("1.2.3.4", "443"); ok {
		t.Error(`"*" admitted an IP literal`)
	}
	if !NewAllowlist(nil).Empty() || NewAllowlist([]string{"*"}).Empty() {
		t.Error("Empty")
	}
	if !a.Covers("files.pypi.org") || a.Covers("example.com") {
		t.Error("Covers")
	}
}

// TestProxy drives the egress proxy directly: an allowed loopback upstream
// listed exactly, a refused host, and a suffix rule that may not reach
// loopback.
func TestProxy(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "upstream-ok")
	}))
	defer upstream.Close()
	u, _ := url.Parse(upstream.URL)
	var denied []string
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	p := startProxy(ln, NewAllowlist([]string{u.Host, "localhost"}), func(h string) { denied = append(denied, h) }, "Ask the operator.")
	defer p.stop()
	proxyURL, _ := url.Parse("http://" + ln.Addr().String())
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}, Timeout: 10 * time.Second}

	resp, err := client.Get(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "upstream-ok" {
		t.Fatalf("allowed: %d %s", resp.StatusCode, body)
	}

	resp, err = client.Get("http://example.com/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "egress_denied: example.com") || !strings.Contains(string(body), "is not allowed. Ask the operator.") {
		t.Fatalf("refused: %d %s", resp.StatusCode, body)
	}

	// CONNECT to a refused host.
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(c, "CONNECT evil.test:443 HTTP/1.1\r\nHost: evil.test:443\r\n\r\n")
	r, err := http.ReadResponse(bufio.NewReader(c), nil)
	c.Close()
	if err != nil || r.StatusCode != http.StatusForbidden {
		t.Fatalf("CONNECT refused: %v %v", r, err)
	}
	if !slices.Equal(denied, []string{"example.com", "evil.test"}) {
		t.Fatalf("denied = %v", denied)
	}
	if n := p.note(); !strings.Contains(n, "egress_denied: example.com") || !strings.Contains(n, "egress_denied: evil.test") || strings.Count(n, "the request was refused. Ask the operator.") != 2 {
		t.Fatalf("note = %q", n)
	}

	// A name that resolves to loopback through a suffix rule is refused.
	sub := startProxy(mustListen(t), NewAllowlist([]string{"localtest.me"}), nil, "")
	defer sub.stop()
	ok, exact := sub.allow.Permits("x.localtest.me", "443")
	if !ok || exact {
		t.Fatal("suffix rule")
	}
	if _, why, _ := sub.dial(context.Background(), "127.0.0.1", "443", false); why == "" {
		t.Fatal("a non-exact rule reached loopback")
	}
}

func mustListen(t *testing.T) net.Listener {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return ln
}

func TestSeatbeltProfile(t *testing.T) {
	p := Policy{
		Read:      []string{"/usr"},
		Mounts:    []Mount{{Source: `/w/a "b"`, Target: "/workspace"}},
		Tmp:       "/t",
		Protected: []string{`/w/a "b"/.host`},
		ProxyPort: 4242,
	}
	got := Seatbelt(p)
	for _, want := range []string{
		"(deny default)",
		`(subpath "/w/a \"b\"")`,
		`(require-all (subpath "/w/a \"b\"") (require-not (subpath "/w/a \"b\"/.host")))`,
		`(allow network-outbound (remote ip "localhost:4242"))`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("profile lacks %s:\n%s", want, got)
		}
	}
	if strings.Contains(Seatbelt(Policy{}), "network") {
		t.Error("offline profile allows network")
	}
}

func TestBwrapArgs(t *testing.T) {
	p := Policy{
		Read:      []string{"/opt/tools"},
		Mounts:    []Mount{{Source: "/data/ws", Target: "/workspace"}},
		Tmp:       "/data/tmp1",
		Protected: []string{"/data/ws/.host", "/data/ws/.git/hooks"},
	}
	args := strings.Join(bwrapArgs(p, []readRoot{{Path: "/usr"}, {Path: "/bin", Link: "usr/bin"}}, "/osbox", "/s/egress.sock", "/workspace", map[string]string{"HOME": "/workspace"}), " ")
	for _, want := range []string{
		"--unshare-all --cap-drop ALL --die-with-parent --new-session --clearenv",
		"--ro-bind /usr /usr", "--symlink usr/bin /bin", "--ro-bind-try /opt/tools /opt/tools",
		"--bind /data/tmp1 /tmp", "--bind /data/ws /workspace",
		"--ro-bind /data/ws/.host /workspace/.host", "--ro-bind /data/ws/.git/hooks /workspace/.git/hooks",
		"--ro-bind /osbox /run/osbox/helper", "--bind /s/egress.sock /run/osbox/egress.sock",
		"--remount-ro / --chdir /workspace", "--setenv HOME /workspace",
	} {
		if !strings.Contains(args, want) {
			t.Errorf("bwrap args lack %q:\n%s", want, args)
		}
	}
	// In a workspace's shared network namespace bubblewrap makes every
	// namespace but the network, and maps the command to the runtime's user.
	p.SharedNet, p.UID, p.GID = true, 1500, 1501
	args = strings.Join(bwrapArgs(p, nil, "/osbox", "", "/workspace", nil), " ")
	if strings.Contains(args, "--unshare-all") || strings.Contains(args, "--unshare-net") || !strings.Contains(args, "--unshare-user --unshare-ipc --unshare-pid --unshare-uts --unshare-cgroup-try --uid 1500 --gid 1501 --cap-drop ALL") {
		t.Errorf("shared-namespace bwrap args:\n%s", args)
	}
}

func TestBridgeEnv(t *testing.T) {
	got := bridgeEnv([]string{"HTTP_PROXY=http://127.0.0.1:0", "NO_PROXY=localhost", "X=127.0.0.1:0"}, "127.0.0.1:0", "127.0.0.1:40123")
	want := []string{"HTTP_PROXY=http://127.0.0.1:40123", "NO_PROXY=localhost", "X=127.0.0.1:0"}
	if !slices.Equal(got, want) {
		t.Fatalf("bridgeEnv = %v", got)
	}
}

func TestProtectedPaths(t *testing.T) {
	root := t.TempDir()
	if got := protectedPaths(root, testRuntimeDir); !slices.Equal(got, []string{filepath.Join(root, ".host")}) {
		t.Fatalf("no .git: %v", got)
	}
	_ = os.MkdirAll(filepath.Join(root, ".git"), 0o755)
	_ = os.WriteFile(filepath.Join(root, ".git", "config"), nil, 0o644)
	got := protectedPaths(root, testRuntimeDir)
	if !slices.Contains(got, filepath.Join(root, ".git", "hooks")) || !slices.Contains(got, filepath.Join(root, ".git", "config")) {
		t.Fatalf(".git dir: %v", got)
	}
	if info, err := os.Stat(filepath.Join(root, ".git", "hooks")); err != nil || !info.IsDir() {
		t.Fatal("hooks/ was not created ahead of the command")
	}
	wt := t.TempDir()
	_ = os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: /elsewhere"), 0o644)
	if got := protectedPaths(wt, testRuntimeDir); !slices.Contains(got, filepath.Join(wt, ".git")) {
		t.Fatalf(".git file: %v", got)
	}
}

func TestHelperArgsRoundTrip(t *testing.T) {
	spec := helperSpec{limits: Limits{CPUSeconds: 9, FileBytes: 10, Procs: 11, MemoryMB: 12}, userProc: true, socket: "/s", listen: "127.0.0.1:3128", argv: []string{"sh", "-c", "--cpu=1"}}
	got, err := parseHelper(helperArgs(spec)[1:])
	if err != nil {
		t.Fatal(err)
	}
	if got.limits != spec.limits || !got.userProc || got.socket != "/s" || got.listen != spec.listen || !slices.Equal(got.argv, spec.argv) {
		t.Fatalf("round trip: %+v", got)
	}
	if _, err := parseHelper([]string{"--cpu=1"}); err == nil {
		t.Fatal("no command accepted")
	}
}

// testRuntimeDir stands for the host's own directory in a workspace
// (Options.RuntimeDir).
const testRuntimeDir = ".host"

// TestHostOptions checks the names a host supplies and their neutral
// defaults: the runtime dir (none unless named, never outside the
// workspace), the git identity (one line), the ports variable.
func TestHostOptions(t *testing.T) {
	s := New(Options{RuntimeDir: " ../x ", GitName: "A\nB"})
	if s.opts.RuntimeDir != "" || s.opts.PortsEnv != DefaultPortsEnv || s.opts.GitName != "A B" || s.opts.GitEmail != DefaultGitEmail {
		t.Fatalf("defaults = %+v", s.opts)
	}
	if got := (Options{}).Protected(); !slices.Equal(got, []string{".git/hooks", ".git/config"}) {
		t.Fatalf("protected without a runtime dir = %v", got)
	}
	if got := (Options{RuntimeDir: testRuntimeDir}).Protected(); len(got) != 3 || got[0] != testRuntimeDir {
		t.Fatalf("protected = %v", got)
	}
	if got := protectedPaths(t.TempDir(), ""); len(got) != 0 {
		t.Fatalf("a plain folder without a runtime dir protects %v", got)
	}
	env := map[string]string{}
	serverEnv(env, "HOST_PORTS", []int{8000, 8001}, true)
	if env["HOST_PORTS"] != "8000,8001" || env["PORT"] != "8000" || env[DefaultPortsEnv] != "" {
		t.Fatalf("server env = %v", env)
	}
	tmp := t.TempDir()
	env = map[string]string{}
	gitIdentity(env, tmp, t.TempDir(), "Bot", "bot@example.invalid")
	b, err := os.ReadFile(filepath.Join(tmp, ".gitconfig"))
	if err != nil || !strings.Contains(string(b), "name = Bot\n") || !strings.Contains(string(b), "email = bot@example.invalid\n") || env["GIT_CONFIG_GLOBAL"] == "" {
		t.Fatalf("git identity = %q, %v, %v", b, err, env)
	}
}
