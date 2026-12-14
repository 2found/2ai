//go:build !darwin

package osbox

import "time"

// userProcesses is only needed where RLIMIT_NPROC counts per user across the
// whole machine (macOS); on Linux the sandbox's own user namespace starts the
// count at zero.
func userProcesses(int) int { return 0 }

// reapCall has nothing to do off macOS: on Linux the call runs in its own PID
// namespace under bubblewrap's --die-with-parent, so the kernel ends every
// process in it, a daemon that called setsid included, when the call ends.
func reapCall(string, time.Time) {}

// reapOwner has nothing to do off macOS for the same reason: a call's
// processes die with the runtime that started them.
func reapOwner(string) int { return 0 }

// recordsCalls is false: nothing outlives the runtime to record.
const recordsCalls = false

func processStart(int) (int64, bool) { return 0, false }
func reapGroup(int, int64) int       { return 0 }
