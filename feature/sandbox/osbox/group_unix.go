//go:build darwin || linux

package osbox

import (
	"os/exec"
	"syscall"
	"time"
)

// setProcessGroup makes the command lead a new process group, so the whole
// tree it starts is signalled as one when the call ends.
func setProcessGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// killProcessGroup SIGKILLs the group until it is empty: a member caught
// mid-fork can add a child after the first signal. It falls back to the
// process when the group is already gone.
func killProcessGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
		return cmd.Process.Kill()
	}
	for range 50 {
		time.Sleep(2 * time.Millisecond)
		if syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) != nil {
			break
		}
	}
	return nil
}

// signalOf is the signal that ended the process, 0 when none did.
func signalOf(ee *exec.ExitError) int {
	if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return int(ws.Signal())
	}
	return 0
}
