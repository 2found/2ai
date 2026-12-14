package osbox

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
)

// HelperArg is the hidden first argument that turns the host binary into
// the sandbox helper: it applies the call's resource limits to itself, then
// becomes the command (exec), or on Linux with network first starts the
// loopback bridge to the egress proxy socket and runs the command beside it.
// Only the sandbox invokes it.
const HelperArg = "__osbox-helper"

// helperLinked records that this binary dispatches HelperArg (MaybeRunHelper
// ran), so re-executing it as the helper cannot start anything else: a test
// binary without the hook would run its tests instead.
var helperLinked atomic.Bool

// MaybeRunHelper runs the helper and never returns when this process was
// started as one; otherwise it marks the binary as able to serve as the
// helper and returns. The host's main calls it first thing, and so must the
// TestMain of any package whose tests run the os sandbox for real.
func MaybeRunHelper() {
	if len(os.Args) > 2 && os.Args[1] == HelperArg && os.Args[2] == "run" {
		os.Exit(runHelper(os.Args[3:]))
	}
	if len(os.Args) > 2 && os.Args[1] == HelperArg && os.Args[2] == "hold" {
		os.Exit(runHold())
	}
	helperLinked.Store(true)
}

// helperSpec is what the helper does, parsed from its arguments.
type helperSpec struct {
	limits   Limits
	userProc bool   // nproc counts on top of the user's current processes (macOS: RLIMIT_NPROC is per user)
	socket   string // Linux: the egress proxy socket inside the sandbox
	listen   string // Linux: where the bridge listens for the command
	argv     []string
}

// helperArgs renders spec as the helper's arguments after HelperArg.
func helperArgs(spec helperSpec) []string {
	l := spec.limits
	args := []string{"run",
		"--cpu=" + strconv.Itoa(l.CPUSeconds), "--fsize=" + strconv.FormatInt(l.FileBytes, 10),
		"--nproc=" + strconv.Itoa(l.Procs), "--memory=" + strconv.Itoa(l.MemoryMB)}
	if spec.userProc {
		args = append(args, "--nproc-user")
	}
	if spec.socket != "" {
		args = append(args, "--bridge="+spec.socket+","+spec.listen)
	}
	return append(append(args, "--"), spec.argv...)
}

func parseHelper(args []string) (helperSpec, error) {
	var s helperSpec
	for i, a := range args {
		if a == "--" {
			s.argv = args[i+1:]
			if len(s.argv) == 0 {
				return s, fmt.Errorf("no command")
			}
			return s, nil
		}
		name, value, _ := strings.Cut(strings.TrimPrefix(a, "--"), "=")
		var err error
		switch name {
		case "cpu":
			s.limits.CPUSeconds, err = strconv.Atoi(value)
		case "fsize":
			s.limits.FileBytes, err = strconv.ParseInt(value, 10, 64)
		case "nproc":
			s.limits.Procs, err = strconv.Atoi(value)
		case "memory":
			s.limits.MemoryMB, err = strconv.Atoi(value)
		case "nproc-user":
			s.userProc = true
		case "bridge":
			var ok bool
			s.socket, s.listen, ok = strings.Cut(value, ",")
			if !ok {
				err = fmt.Errorf("bridge is socket,address")
			}
		default:
			err = fmt.Errorf("unknown flag %q", a)
		}
		if err != nil {
			return s, err
		}
	}
	return s, fmt.Errorf("no command")
}

// bridgeEnv points variables naming the requested bridge address (the proxy
// variables, "127.0.0.1:0" in a shared namespace) at the one it got.
func bridgeEnv(env []string, asked, got string) []string {
	if asked == got {
		return env
	}
	out := make([]string, len(env))
	for i, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		out[i] = k + "=" + strings.ReplaceAll(v, "//"+asked, "//"+got)
	}
	return out
}
