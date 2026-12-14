package osbox

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

var probe struct {
	once  sync.Once
	bwrap string
	err   error
}

const hostPath = "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// Available reports whether bubblewrap can confine a command here: it must be
// installed and able to create user namespaces (some distributions restrict
// them for unprivileged users, Ubuntu 24.04 through AppArmor) and mount a
// fresh /proc (a container with masked /proc paths cannot).
func Available() error {
	probe.once.Do(func() {
		path, err := exec.LookPath("bwrap")
		if err != nil {
			probe.err = fmt.Errorf("%w: bubblewrap (bwrap) is not installed. Install it (apt install bubblewrap, dnf install bubblewrap) or use the Docker backend. Nothing ran on this host", ErrUnavailable)
			return
		}
		cmd := exec.Command(path, "--unshare-all", "--die-with-parent", "--ro-bind", "/", "/", "--proc", "/proc", "--dev", "/dev", "true")
		cmd.Env = []string{hostPath}
		cmd.WaitDelay = 5 * time.Second
		if out, err := cmd.CombinedOutput(); err != nil {
			probe.err = fmt.Errorf("%w: bubblewrap cannot create a sandbox here (%v: %s). Allow unprivileged user namespaces (on Ubuntu 24.04 an AppArmor profile for bwrap, or sysctl kernel.apparmor_restrict_unprivileged_userns=0); inside a container, run it with --security-opt systempaths=unconfined and seccomp/AppArmor that allow user namespaces; or use the Docker backend. Nothing ran on this host", ErrUnavailable, err, strings.TrimSpace(string(out)))
			return
		}
		probe.bwrap = path
	})
	return probe.err
}

func systemRoots() []string { return linuxReadRoots }

func defaultPath() []string {
	return []string{"/usr/local/bin", "/usr/bin", "/bin", "/usr/local/sbin", "/usr/sbin", "/sbin"}
}

// hostRoots are the system roots present on this host.
func hostRoots() []readRoot {
	var out []readRoot
	for _, r := range linuxReadRoots {
		info, err := os.Lstat(r)
		if err != nil {
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			if target, err := os.Readlink(r); err == nil {
				out = append(out, readRoot{Path: r, Link: target})
			}
			continue
		}
		if info.IsDir() {
			out = append(out, readRoot{Path: r})
		}
	}
	return out
}

// platform builds the Linux command line: bubblewrap builds the namespaces
// and the filesystem view, then starts the helper inside it, which applies
// the limits (counted inside the new user namespace) and becomes the
// command, or with network serves the loopback bridge to the egress proxy
// socket beside it.
func (s *Sandbox) platform(l *launch, p *Policy, spec *helperSpec, env map[string]string, workdir, hostWorkdir, workspace string, helper string, network bool, allow Allowlist) error {
	var enter []string
	if pid, release, err := s.sharedNet(workspace, helper); err == nil {
		l.cleanup = append(l.cleanup, release)
		_, nsenter := sharedNetTools()
		enter = []string{nsenter, "--user", "--net", "--preserve-credentials", "-t", strconv.Itoa(pid), "--"}
		p.SharedNet, p.UID, p.GID = true, os.Getuid(), os.Getgid()
	}
	socket := ""
	if network {
		dir, err := os.MkdirTemp("", "osbox-egress-")
		if err != nil {
			return fmt.Errorf("os sandbox: egress proxy: %w", err)
		}
		l.cleanup = append(l.cleanup, func() { _ = os.RemoveAll(dir) })
		socket = filepath.Join(dir, "egress.sock")
		ln, err := net.Listen("unix", socket)
		if err != nil {
			return fmt.Errorf("os sandbox: egress proxy: %w", err)
		}
		l.proxy = startProxy(ln, allow, s.opts.OnDenied, s.opts.AllowHint)
		// In a shared namespace two calls cannot both hold one port: the
		// bridge takes a free one and the helper names it to the command.
		listen := sandboxProxy
		if p.SharedNet {
			listen = sandboxProxyAny
		}
		proxyEnv(env, "http://"+listen)
		spec.socket, spec.listen = sandboxSocket, listen
	}
	args := append(append(enter, probe.bwrap), bwrapArgs(*p, hostRoots(), helper, socket, workdir, env)...)
	args = append(append(args, "--", sandboxHelper, HelperArg), helperArgs(*spec)...)
	l.argv = args
	l.env = []string{hostPath}
	l.dir = p.Tmp
	return nil
}
