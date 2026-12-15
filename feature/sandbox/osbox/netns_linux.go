package osbox

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// A workspace's commands on Linux share one network namespace, so a server
// one call starts in the background answers the next call on 127.0.0.1. The
// namespace is held by a small process (unshare: a user namespace mapping
// the runtime's user to root, and a network namespace with only loopback),
// and every call enters it with nsenter before bubblewrap builds the rest of
// its sandbox, with a user namespace of its own mapped back to the runtime's
// user, so the command holds no capability. Nothing else is in the
// namespace: the host's loopback, its other interfaces and other workspaces
// stay unreachable, and egress still goes through the call's proxy bridge.
//
// Without util-linux's unshare and nsenter, or when the holder cannot start,
// each call gets a network namespace of its own as before: a server then
// lives only inside the call that starts it.

// holdIdle is how long a holder outlives the last call that used it.
const holdIdle = 30 * time.Minute

type netHolder struct {
	cmd    *exec.Cmd
	pid    int
	active int
	last   time.Time
	dead   chan struct{}
}

var nsTools struct {
	once             sync.Once
	unshare, nsenter string
}

// sharedNetTools are unshare and nsenter, "" when either is missing.
func sharedNetTools() (string, string) {
	nsTools.once.Do(func() {
		u, err1 := exec.LookPath("unshare")
		n, err2 := exec.LookPath("nsenter")
		if err1 == nil && err2 == nil {
			nsTools.unshare, nsTools.nsenter = u, n
		}
	})
	return nsTools.unshare, nsTools.nsenter
}

// sharesNetwork reports whether calls can share a workspace's namespace.
func sharesNetwork() bool {
	netProbe.once.Do(func() { netProbe.ok = probeSharedNet() })
	return netProbe.ok
}

var netProbe struct {
	once sync.Once
	ok   bool
}

// probeSharedNet starts one holder and stops it. Having unshare and nsenter
// is not enough: a host can let a process make a user namespace yet deny it
// the capability to bring loopback up inside (Ubuntu 24.04's AppArmor
// default for unprivileged user namespaces). There every call falls back to
// a namespace of its own, so a workspace's servers must not be promised.
func probeSharedNet() bool {
	unshare, _ := sharedNetTools()
	if unshare == "" {
		return false
	}
	helper, err := helperPath()
	if err != nil {
		return false
	}
	h, err := startHolder(unshare, helper)
	if err != nil {
		return false
	}
	_ = h.cmd.Process.Kill()
	<-h.dead
	return true
}

// maxHolders bounds the namespaces held at once (two processes each); past
// it a call gets a namespace of its own, as without util-linux.
const maxHolders = 64

// sharedNet returns the pid of the holder of a workspace's namespace,
// starting it when needed, and a release the call runs when it ends. A
// holder that cannot start returns an error and the call falls back to a
// namespace of its own.
func (s *Sandbox) sharedNet(workspace, helper string) (int, func(), error) {
	unshare, _ := sharedNetTools()
	if unshare == "" || workspace == "" {
		return 0, nil, fmt.Errorf("no shared network")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.holders == nil {
		s.holders = map[string]*netHolder{}
	}
	s.reapHolders()
	h := s.holders[workspace]
	if h != nil {
		select {
		case <-h.dead:
			h = nil
		default:
		}
	}
	if h == nil {
		if len(s.holders) >= maxHolders {
			return 0, nil, fmt.Errorf("%d network namespaces held", maxHolders)
		}
		var err error
		if h, err = startHolder(unshare, helper); err != nil {
			return 0, nil, err
		}
		s.holders[workspace] = h
	}
	h.active++
	return h.pid, func() {
		s.mu.Lock()
		h.active--
		h.last = time.Now()
		s.mu.Unlock()
	}, nil
}

// reapHolders stops holders idle past holdIdle. Callers hold s.mu.
func (s *Sandbox) reapHolders() {
	for dir, h := range s.holders {
		select {
		case <-h.dead:
			delete(s.holders, dir)
			continue
		default:
		}
		if h.active == 0 && time.Since(h.last) > holdIdle {
			_ = h.cmd.Process.Kill()
			delete(s.holders, dir)
		}
	}
}

// startHolder runs the helper in hold mode under unshare and waits for it
// to report loopback up.
func startHolder(unshare, helper string) (*netHolder, error) {
	cmd := exec.Command(unshare, "--user", "--map-root-user", "--net", "--", helper, HelperArg, "hold")
	cmd.Env = []string{hostPath}
	cmd.Dir = "/"
	// The holder dies with the runtime; it holds a namespace, nothing else.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	h := &netHolder{cmd: cmd, pid: cmd.Process.Pid, last: time.Now(), dead: make(chan struct{})}
	ready := make(chan bool, 1)
	go func() {
		line, _ := bufio.NewReader(out).ReadString('\n')
		ready <- strings.TrimSpace(line) == "ready"
	}()
	go func() { _ = cmd.Wait(); close(h.dead) }()
	select {
	case ok := <-ready:
		if ok {
			return h, nil
		}
	case <-time.After(5 * time.Second):
	}
	_ = cmd.Process.Kill()
	<-h.dead
	return nil, fmt.Errorf("network namespace holder did not start: %s", strings.TrimSpace(stderr.String()))
}

// runHold is the holder: root of its own user namespace, it brings loopback
// up, says so, and becomes a sleep that only holds the namespace (a Go
// process would cost megabytes per workspace).
func runHold() int {
	if err := loopbackUp(); err != nil {
		fmt.Fprintln(os.Stderr, "osbox hold: loopback:", err)
		return 126
	}
	fmt.Println("ready")
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		fmt.Fprintln(os.Stderr, "osbox hold:", err)
		return 126
	}
	err = syscall.Exec(sleep, []string{"sleep", strconv.Itoa(1<<31 - 1)}, []string{hostPath})
	fmt.Fprintln(os.Stderr, "osbox hold:", err)
	return 126
}

func loopbackUp() error {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	ifr, err := unix.NewIfreq("lo")
	if err != nil {
		return err
	}
	if err := unix.IoctlIfreq(fd, unix.SIOCGIFFLAGS, ifr); err != nil {
		return err
	}
	ifr.SetUint16(ifr.Uint16() | unix.IFF_UP)
	return unix.IoctlIfreq(fd, unix.SIOCSIFFLAGS, ifr)
}
