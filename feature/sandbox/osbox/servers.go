package osbox

import (
	"fmt"
	"math/rand/v2"
	"net"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// A command's local servers (a dev server, a test fixture) listen on
// loopback ports its workspace holds, named in Options.PortsEnv (PORT is
// the first), and its clients reach them directly.
//
// On Linux the workspace's commands share a network namespace of their own
// (netns_linux.go): its loopback is nobody else's, every port works, and
// the ports variable only suggests ports. On macOS Seatbelt has no such
// namespace, so loopback is the host's (its own API, local databases): a
// command reaches only
// the ports reserved for its workspace, and only when Options.LocalServers
// is set, because a server there can also bind the wildcard address and be
// reached from the local network.

// ServerPortCount is how many ports a workspace holds.
const ServerPortCount = 8

// loopbackNoProxy keeps loopback off the egress proxy.
const loopbackNoProxy = "localhost,127.0.0.1,::1"

// linuxServerPorts are suggestions: every port is the command's own.
var linuxServerPorts = []int{8000, 8001, 8002, 8003, 8004, 8005, 8006, 8007}

// The macOS band reserved ports come from: below the ephemeral range
// (49152-65535), so a host program that asks the system for any free port
// never lands on one, and clear of well-known development ports.
const (
	serverBandLow  = 42000
	serverBandHigh = 47999
)

// AnyLoopbackPort reports whether a command may bind any loopback port,
// port 0 (an ephemeral one) included: on Linux, where loopback is the
// workspace's own. On macOS only the reserved ports open.
func AnyLoopbackPort() bool { return runtime.GOOS == "linux" && sharesNetwork() }

// ServesLocally reports whether commands may run local servers here, given
// Options.LocalServers.
func ServesLocally(localServers bool) bool {
	if runtime.GOOS == "linux" {
		return sharesNetwork()
	}
	return localServers
}

// serverPorts are the ports reserved for workspace (a writable mount's
// source), nil
// when its commands may not run servers. The same workspace gets the same
// ports for the Sandbox's life; no two workspaces share one.
func (s *Sandbox) serverPorts(workspace string) []int {
	if workspace == "" {
		return nil
	}
	if runtime.GOOS == "linux" {
		return linuxServerPorts
	}
	if !s.opts.LocalServers {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if got, ok := s.ports[workspace]; ok {
		return got
	}
	if s.ports == nil {
		s.ports = map[string][]int{}
	}
	taken := map[int]bool{}
	for _, ports := range s.ports {
		for _, p := range ports {
			taken[p] = true
		}
	}
	got := reservePorts(taken, ServerPortCount)
	if len(got) > 0 {
		s.ports[workspace] = got
	}
	return got
}

// reservePorts picks n ports of the band that nothing on this host listens
// on now and that are not taken. A port that is free now can still be
// bound by a host program later; a host's docs should name that.
func reservePorts(taken map[int]bool, n int) []int {
	span := serverBandHigh - serverBandLow + 1
	start := rand.IntN(span)
	var out []int
	for i := 0; i < span && len(out) < n; i++ {
		port := serverBandLow + (start+i)%span
		if taken[port] || !portFree(port) {
			continue
		}
		out = append(out, port)
	}
	return out
}

// portFree reports that no program listens on port: nothing answers on
// loopback (IPv4 or IPv6, which a wildcard listener also answers), and a
// listener on 127.0.0.1 can be opened.
func portFree(port int) bool {
	for _, host := range []string{"127.0.0.1", "::1"} {
		if c, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), 50*time.Millisecond); err == nil {
			c.Close()
			return false
		}
	}
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return false
	}
	ln.Close()
	return true
}

// serverEnv tells the command its ports in name and, when direct, keeps
// loopback off the proxy.
func serverEnv(env map[string]string, name string, ports []int, direct bool) {
	list := make([]string, len(ports))
	for i, p := range ports {
		list[i] = strconv.Itoa(p)
	}
	env[name] = strings.Join(list, ",")
	if env["PORT"] == "" {
		env["PORT"] = fmt.Sprint(ports[0])
	}
	if direct {
		env["NO_PROXY"], env["no_proxy"] = loopbackNoProxy, loopbackNoProxy
	}
}
