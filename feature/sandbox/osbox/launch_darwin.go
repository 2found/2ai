package osbox

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const sandboxExec = "/usr/bin/sandbox-exec"

var probe struct {
	once sync.Once
	err  error
}

// Available reports whether Seatbelt can confine a command here: it runs
// sandbox-exec once with a trivial profile. It fails, for one, when the
// runtime itself already runs inside a sandbox (a profile cannot be applied
// twice).
func Available() error {
	probe.once.Do(func() {
		cmd := exec.Command(sandboxExec, "-p", "(version 1)(allow default)", "--", "/usr/bin/true")
		cmd.Env = []string{}
		cmd.WaitDelay = 5 * time.Second
		out, err := cmd.CombinedOutput()
		if err != nil {
			probe.err = fmt.Errorf("%w: %s does not work here (%v: %s). Run the host outside any other sandbox, or use the Docker backend. Nothing ran on this host", ErrUnavailable, sandboxExec, err, strings.TrimSpace(string(out)))
		}
	})
	return probe.err
}

func systemRoots() []string { return darwinRoots() }

// darwinRoots adds the selected Xcode to the system roots: /usr/bin/swift,
// clang, git and make are shims that run the tool from the developer
// directory xcode-select reports, which is inside an app bundle under
// /Applications when Xcode (not only the Command Line Tools) is selected.
// The bundle holds tools and SDKs, nothing of the user's; xcrun refuses to
// run them unless it can read the system-wide record of the accepted Xcode
// license, which holds only license versions.
var darwinRoots = sync.OnceValue(func() []string {
	roots := append([]string{}, darwinReadRoots...)
	cmd := exec.Command("/usr/bin/xcode-select", "-p")
	cmd.Env = []string{}
	cmd.WaitDelay = 2 * time.Second
	if out, err := cmd.Output(); err == nil {
		if app := xcodeBundle(strings.TrimSpace(string(out))); app != "" {
			roots = append(roots, app, "/Library/Preferences/com.apple.dt.Xcode.plist")
		}
	}
	return roots
})

// xcodeBundle is the app bundle a developer directory lives in, or "" when
// it is not inside an app directly under /Applications.
func xcodeBundle(dir string) string {
	dir = filepath.Clean(dir)
	rest, ok := strings.CutPrefix(dir, "/Applications/")
	if !ok {
		return ""
	}
	name, _, _ := strings.Cut(rest, "/")
	if !strings.HasSuffix(name, ".app") || name == ".app" {
		return ""
	}
	return "/Applications/" + name
}

func defaultPath() []string {
	return []string{"/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"}
}

// platform builds the macOS command line: the helper applies the limits and
// becomes sandbox-exec, which applies the profile and becomes the command.
// Seatbelt cannot move a path, so the command runs in the workspace's real
// directory; its network is the loopback port of its own egress proxy.
func (s *Sandbox) platform(l *launch, p *Policy, spec *helperSpec, env map[string]string, _ string, hostWorkdir, _ string, helper string, network bool, allow Allowlist) error {
	p.Read = append(append([]string{}, darwinRoots()...), p.Read...)
	if network {
		ln, port, err := listenLoopback()
		if err != nil {
			return fmt.Errorf("os sandbox: egress proxy: %w", err)
		}
		l.proxy = startProxy(ln, allow, s.opts.OnDenied, s.opts.AllowHint)
		p.ProxyPort = port
		proxyEnv(env, fmt.Sprintf("http://127.0.0.1:%d", port))
	}
	spec.userProc = true
	spec.argv = append([]string{sandboxExec, "-p", Seatbelt(*p), "--"}, spec.argv...)
	l.argv = append([]string{helper, HelperArg}, helperArgs(*spec)...)
	l.env = envList(env)
	l.dir = hostWorkdir
	return nil
}
