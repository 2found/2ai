//go:build !darwin && !linux

package osbox

import (
	"fmt"
	"os/exec"
	"runtime"
)

// Available reports why the os sandbox cannot run here: only macOS and Linux
// have one.
func Available() error {
	return fmt.Errorf("%w: there is no os sandbox on %s. Use the Docker backend (Docker installed and running). Nothing ran on this host", ErrUnavailable, runtime.GOOS)
}

func systemRoots() []string { return nil }
func defaultPath() []string { return nil }

func (s *Sandbox) platform(*launch, *Policy, *helperSpec, map[string]string, string, string, string, string, bool, Allowlist) error {
	return Available()
}

func setProcessGroup(*exec.Cmd)            {}
func killProcessGroup(cmd *exec.Cmd) error { return cmd.Process.Kill() }
func signalOf(*exec.ExitError) int         { return 0 }
