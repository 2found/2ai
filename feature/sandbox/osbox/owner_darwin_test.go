package osbox

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// leaderEnv makes the test binary act as a call's group leader: it starts
// /bin/sleep in its own group, prints its pid and waits. macOS hides the
// environment of an Apple platform binary such as /bin/sleep, so only the
// leader carries a token the reaper can read: the sleep is found through the
// group, as a bash call's command is.
const leaderEnv = "OSBOX_TEST_GROUP_LEADER"

func init() {
	if os.Getenv(leaderEnv) != "1" {
		return
	}
	cmd := exec.Command("/bin/sleep", "60")
	if err := cmd.Start(); err != nil {
		os.Exit(2)
	}
	os.Stdout.WriteString(strconv.Itoa(cmd.Process.Pid) + "\n")
	_ = cmd.Wait()
	os.Exit(0)
}

func gone(pid int) bool {
	for range 250 {
		if syscall.Kill(pid, 0) != nil {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// A runtime killed outright leaves its calls running (launchd adopts them).
// The next runtime on the same data dir ends exactly those, with everything in
// their process group; a call tagged for another data dir, a live runtime's,
// is never touched.
func TestReapOrphansEndsOnlyThisDataDirsCalls(t *testing.T) {
	mine, theirs := t.TempDir(), t.TempDir()
	start := func(dataDir string) (leader *exec.Cmd, sleep int) {
		cmd := exec.Command(os.Args[0], "-test.run=^$")
		cmd.Env = append(os.Environ(), leaderEnv+"=1", callEnv+"="+OwnerTag(dataDir)+"."+randomToken())
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); _ = cmd.Wait() })
		line, _ := bufio.NewReader(out).ReadString('\n')
		pid, err := strconv.Atoi(strings.TrimSpace(line))
		if err != nil {
			t.Fatalf("leader printed %q", line)
		}
		return cmd, pid
	}
	orphan, orphanSleep := start(mine)
	live, liveSleep := start(theirs)
	done := make(chan struct{})
	go func() { _ = orphan.Wait(); close(done) }()

	if n := ReapOrphans(mine); n < 1 {
		t.Fatalf("ReapOrphans killed %d processes, want the orphan", n)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the orphan of this data dir still runs")
	}
	if !gone(orphanSleep) {
		t.Fatal("the platform binary in the orphan's group still runs")
	}
	if live.Process.Signal(syscall.Signal(0)) != nil || syscall.Kill(liveSleep, 0) != nil {
		t.Fatal("a call of another data dir was ended")
	}
	if OwnerTag(mine) == OwnerTag(theirs) || OwnerTag("") != "" || ReapOrphans("") != 0 {
		t.Fatal("owner tags must tell data dirs apart and name none for no dir")
	}
}

// A call's command is a platform binary (bash, sleep): its environment is
// hidden, so after a crash only the process group the call recorded finds
// it. A recorded id now held by another process (a reused pid) is not the
// call's and is left alone.
func TestReapOrphansEndsRecordedGroupsOnly(t *testing.T) {
	dataDir := t.TempDir()
	start := func() *exec.Cmd {
		cmd := exec.Command("/bin/sh", "-c", "/bin/sleep 60 & wait")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); _ = cmd.Wait() })
		return cmd
	}
	call, reused := start(), start()
	l := &launch{calls: callsDir(dataDir)}
	l.track(call.Process.Pid)
	if len(l.cleanup) != 1 {
		t.Fatal("the call's group was not recorded")
	}
	// The other group's id recorded with another leader's start time.
	if err := os.WriteFile(filepath.Join(callsDir(dataDir), strconv.Itoa(reused.Process.Pid)), []byte("42"), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond) // the sleep is in the group
	done := make(chan struct{})
	go func() { _ = call.Wait(); close(done) }()
	if n := ReapOrphans(dataDir); n < 2 {
		t.Fatalf("ReapOrphans killed %d processes, want the shell and its sleep", n)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the recorded call still runs")
	}
	if reused.Process.Signal(syscall.Signal(0)) != nil {
		t.Fatal("a process that reused a recorded id was ended")
	}
	if left, _ := os.ReadDir(callsDir(dataDir)); len(left) != 0 {
		t.Fatalf("records left after the reap: %d", len(left))
	}
}
