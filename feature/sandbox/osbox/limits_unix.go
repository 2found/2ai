//go:build unix

package osbox

import (
	"fmt"
	"os"
	"runtime"

	"golang.org/x/sys/unix"
)

// applyLimits sets l on this process; exec keeps them for the command and
// every process it starts. CPU gets a soft limit (SIGXCPU) and a hard one a
// few seconds later (SIGKILL). userProc adds the user's current process count
// to the process limit, because macOS counts RLIMIT_NPROC per user, not per
// sandbox. Memory is RLIMIT_DATA on Linux (address-space limits break
// runtimes that reserve large virtual ranges, such as V8); macOS enforces
// neither, so there memory stays bounded only by the timeout.
func applyLimits(l Limits, userProc bool) error {
	set := func(name string, res int, soft, hard uint64) error {
		var cur unix.Rlimit
		if err := unix.Getrlimit(res, &cur); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if cur.Max != unix.RLIM_INFINITY {
			hard = min(hard, cur.Max)
			soft = min(soft, hard)
		}
		if err := unix.Setrlimit(res, &unix.Rlimit{Cur: soft, Max: hard}); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		return nil
	}
	if l.CPUSeconds > 0 {
		if err := set("cpu", unix.RLIMIT_CPU, uint64(l.CPUSeconds), uint64(l.CPUSeconds)+5); err != nil {
			return err
		}
	}
	if l.FileBytes > 0 {
		if err := set("file size", unix.RLIMIT_FSIZE, uint64(l.FileBytes), uint64(l.FileBytes)); err != nil {
			return err
		}
	}
	if l.Procs > 0 {
		n := uint64(l.Procs)
		if userProc {
			n += uint64(userProcesses(os.Getuid()))
		}
		if err := set("processes", unix.RLIMIT_NPROC, n, n); err != nil {
			return err
		}
	}
	if l.MemoryMB > 0 && runtime.GOOS == "linux" {
		bytes := uint64(l.MemoryMB) << 20
		if err := set("memory", unix.RLIMIT_DATA, bytes, bytes); err != nil {
			return err
		}
	}
	return nil
}
