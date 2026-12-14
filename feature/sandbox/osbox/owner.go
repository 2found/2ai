package osbox

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// OwnerTag names the runtime that owns dataDir in every call it starts: a
// call's token is the tag, a dot and 128 random bits. Two runtimes on
// different data dirs never share a tag.
func OwnerTag(dataDir string) string {
	if dataDir == "" {
		return ""
	}
	if abs, err := filepath.Abs(dataDir); err == nil {
		dataDir = abs
	}
	h := sha256.Sum256([]byte(filepath.Clean(dataDir)))
	return hex.EncodeToString(h[:8])
}

// callsDir is where a runtime on dataDir records the process group of each
// call while it runs: one file per group, named by its id, holding its
// leader's start time. Only where a call can outlive its runtime (macOS).
func callsDir(dataDir string) string {
	if dataDir == "" || !recordsCalls {
		return ""
	}
	return filepath.Join(dataDir, "sandbox-calls")
}

// track records the call's process group, led by pid, until the call is
// released. A failure to record only loses the cleanup after a crash.
func (l *launch) track(pid int) {
	if l.calls == "" || pid <= 1 {
		return
	}
	start, ok := processStart(pid)
	if !ok || os.MkdirAll(l.calls, 0o700) != nil {
		return
	}
	path := filepath.Join(l.calls, strconv.Itoa(pid))
	if os.WriteFile(path, []byte(strconv.FormatInt(start, 10)), 0o600) != nil {
		return
	}
	l.cleanup = append(l.cleanup, func() { _ = os.Remove(path) })
}

// ReapOrphans kills the calls a previous runtime on dataDir left running when
// it died without ending them (SIGKILL, a crash), and counts the processes.
// Only the process that now owns dataDir (runtime.lock) may call it, before it
// starts a call of its own. It ends the process groups the dead runtime
// recorded (callsDir) and every process carrying its tag; a runtime on another
// data dir is never touched.
func ReapOrphans(dataDir string) int {
	tag := OwnerTag(dataDir)
	if tag == "" {
		return 0
	}
	n := 0
	if dir := callsDir(dataDir); dir != "" {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			path := filepath.Join(dir, e.Name())
			raw, err := os.ReadFile(path)
			pg, perr := strconv.Atoi(e.Name())
			start, serr := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
			if err == nil && perr == nil && serr == nil {
				n += reapGroup(pg, start)
			}
			_ = os.Remove(path)
		}
	}
	return n + reapOwner(tag)
}
