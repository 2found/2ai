package sandbox

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/2found/2ai/core/agentcore"
)

// hangingDocker is a fake docker CLI whose workload command ("run --rm") hangs
// until killed, while bookkeeping calls return at once.
func hangingDocker(t *testing.T) fakeDocker {
	return newFakeDocker(t, "", `case "$1 $2" in "run --rm") exec sleep 30 ;; esac`)
}

// Killing the docker CLI does not stop the container, so a one-shot run that
// times out must be removed in the daemon, and the result must say why.
func TestDockerExecTimeoutRemovesContainer(t *testing.T) {
	fake := hangingDocker(t)
	sb := NewDockerSandbox(WithDockerBinary(fake.bin))
	start := time.Now()
	res, err := sb.Exec(context.Background(), agentcore.SandboxExec{
		Argv:        []string{"sleep", "30"},
		Constraints: agentcore.SandboxLimits{TimeoutSeconds: 0.3},
	})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if !res.Killed || res.KillReason != "exceeded 0.3s timeout" {
		t.Fatalf("result = %+v, want killed by the timeout", res)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("Exec took %v after the deadline", time.Since(start))
	}
	// The timeout can kill the fake CLI before its shell logs the "run" line,
	// so the run's name is checked only when it was logged.
	name := "agentray-sbx-"
	for _, c := range fake.calls(t) {
		if f := strings.Fields(c); len(f) > 4 && f[0] == "run" && f[3] == "--name" {
			name = f[4]
		}
	}
	if fake.called(t, "rm -f "+name) == 0 {
		t.Fatalf("container %q not removed; calls:\n%s", name, strings.Join(fake.calls(t), "\n"))
	}
}

// A caller's cancellation is an error (the run was abandoned, not finished),
// and still removes the container.
func TestDockerStartCancelRemovesContainer(t *testing.T) {
	fake := hangingDocker(t)
	sb := NewDockerSandbox(WithDockerBinary(fake.bin))
	ctx, cancel := context.WithCancel(context.Background())
	proc, err := sb.Start(ctx, agentcore.SandboxExec{Argv: []string{"sleep", "30"}})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	_ = proc.Stdin().Close()
	go func() { _, _ = io.Copy(io.Discard, proc.Stdout()) }()
	go func() { _, _ = io.Copy(io.Discard, proc.Stderr()) }()
	time.AfterFunc(100*time.Millisecond, cancel)
	res, _ := proc.Wait()
	if !res.Killed || res.KillReason != "cancelled" {
		t.Fatalf("result = %+v, want cancelled", res)
	}
	if fake.called(t, "rm -f agentray-sbx-") == 0 {
		t.Fatalf("container not removed; calls:\n%s", strings.Join(fake.calls(t), "\n"))
	}
}
