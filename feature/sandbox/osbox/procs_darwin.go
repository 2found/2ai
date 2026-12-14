package osbox

import (
	"bytes"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// userProcesses is how many processes uid runs now.
func userProcesses(uid int) int {
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.uid", uid)
	if err != nil {
		return 0
	}
	return len(procs)
}

// reapCall kills what a call left running outside its process group. macOS
// has no PID namespace: a command that calls setsid (a daemon's double fork)
// leaves the group the call is killed as, is adopted by launchd and would
// outlive the call, the conversation and the runtime. Every process the call
// starts inherits its token in the environment (callEnv), so the runtime's
// user's processes started since the call began are searched for it. A
// command that scrubs its own environment before detaching is not found; the
// sandbox still confines what it can reach.
func reapCall(token string, since time.Time) {
	if token == "" {
		return
	}
	killCarrying([]byte("\x00"+callEnv+"="+token+"\x00"), since)
}

// reapOwner kills every call a runtime on owner's data dir started that is
// still running: a runtime killed outright (SIGKILL, a crash, power) never
// ends its calls, and launchd adopts them. Its count is what it killed.
func reapOwner(owner string) int {
	return killCarrying([]byte("\x00"+callEnv+"="+owner+"."), time.Time{})
}

// killCarrying SIGKILLs every process of the runtime's user, started since
// since, whose environment holds needle, and the process group it is in,
// until a pass finds none. It counts the processes it signalled. The group
// matters: macOS hides an Apple platform binary's environment (/bin/sleep,
// /bin/sh) from kern.procargs2, so such a process is found only through the
// call's process group, which its tagged leader opened (setProcessGroup) or a
// daemon opened with setsid.
func killCarrying(needle []byte, since time.Time) int {
	self := os.Getpid()
	own := syscall.Getpgrp()
	killed := 0
	// A process caught mid-fork can add a child after its kill: search again
	// until a pass finds nothing.
	for range 8 {
		procs, err := unix.SysctlKinfoProcSlice("kern.proc.uid", os.Getuid())
		if err != nil {
			return killed
		}
		found := false
		for _, kp := range procs {
			pid := int(kp.Proc.P_pid)
			if pid <= 1 || pid == self {
				continue
			}
			start := time.Unix(int64(kp.Proc.P_starttime.Sec), int64(kp.Proc.P_starttime.Usec)*1000)
			if start.Before(since) {
				continue
			}
			raw, err := unix.SysctlRaw("kern.procargs2", pid)
			if err != nil || !bytes.Contains(raw, needle) {
				continue
			}
			_ = syscall.Kill(pid, syscall.SIGKILL)
			if pg := int(kp.Eproc.Pgid); pg > 1 && pg != own {
				_ = syscall.Kill(-pg, syscall.SIGKILL)
			}
			killed++
			found = true
		}
		if !found {
			return killed
		}
		time.Sleep(5 * time.Millisecond)
	}
	return killed
}

// recordsCalls is true: a call's command (bash, sleep) is an Apple platform
// binary whose environment kern.procargs2 hides, so after a crash only its
// recorded process group finds it.
const recordsCalls = true

// processStart is when pid started, in microseconds since the epoch.
func processStart(pid int) (int64, bool) {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || int(kp.Proc.P_pid) != pid {
		return 0, false
	}
	return kp.Proc.P_starttime.Sec*1_000_000 + int64(kp.Proc.P_starttime.Usec), true
}

// reapGroup kills process group pg if it is still the call that recorded it
// and counts its members. Its leader started at leaderStart: a leader alive
// with another start time is a new process that reused the id (the group is
// not the call's); a leader gone leaves a group that can only be the call's,
// since an id is not reused while its group has members.
func reapGroup(pg int, leaderStart int64) int {
	if pg <= 1 || pg == syscall.Getpgrp() {
		return 0
	}
	if start, alive := processStart(pg); alive && start != leaderStart {
		return 0
	}
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.pgrp", pg)
	if err != nil || len(procs) == 0 {
		return 0
	}
	for range 8 {
		if syscall.Kill(-pg, syscall.SIGKILL) != nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	return len(procs)
}
