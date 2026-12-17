package sandbox

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/2found/2ai/core/agentcore"
)

// newTestSandbox returns a DockerSandbox, skipping the test when docker or the
// sandbox image is unavailable (CI without a runtime, offline, etc.).
func newTestSandbox(t *testing.T) *DockerSandbox {
	t.Helper()
	sb := NewDockerSandbox()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if !sb.Available(ctx) {
		t.Skip("docker not available — skipping isolation integration test")
	}
	// Ensure the image is present; pull once if not. Skip if the pull fails
	// (offline) rather than failing the suite.
	if exec.CommandContext(ctx, "docker", "image", "inspect", sb.Image()).Run() != nil {
		pull, pcancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer pcancel()
		if out, err := exec.CommandContext(pull, "docker", "pull", sb.Image()).CombinedOutput(); err != nil {
			t.Skipf("cannot pull %s (%v): %s", sb.Image(), err, out)
		}
	}
	return sb
}

func sh(sb *DockerSandbox, t *testing.T, script string, lim agentcore.SandboxLimits) agentcore.SandboxResult {
	t.Helper()
	res, err := sb.Exec(context.Background(), agentcore.SandboxExec{
		Argv:        []string{"/bin/sh", "-c", script},
		Constraints: lim,
	})
	if err != nil {
		t.Fatalf("Exec(%q): %v", script, err)
	}
	return res
}

// The headline guarantee: a secret in the HOST process environment is invisible
// inside the sandbox. This is exactly the agentray risk — agent in-process can
// read os.Getenv (DB creds, API keys); sandboxed, it cannot.
func TestDockerSandboxDoesNotLeakHostEnv(t *testing.T) {
	sb := newTestSandbox(t)
	os.Setenv("AGENTRAY_FAKE_SECRET", "leak-me-please")
	defer os.Unsetenv("AGENTRAY_FAKE_SECRET")

	res := sh(sb, t, "printenv; cat /proc/self/environ 2>/dev/null | tr '\\0' '\\n'", agentcore.SandboxLimits{})
	if strings.Contains(res.Stdout, "leak-me-please") || strings.Contains(res.Stdout, "AGENTRAY_FAKE_SECRET") {
		t.Fatalf("host secret leaked into sandbox env:\n%s", res.Stdout)
	}
}

// Only explicitly-passed env reaches the container.
func TestDockerSandboxPassesExplicitEnvOnly(t *testing.T) {
	sb := newTestSandbox(t)
	res, err := sb.Exec(context.Background(), agentcore.SandboxExec{
		Argv: []string{"/bin/sh", "-c", "echo $GREETING"},
		Env:  map[string]string{"GREETING": "hello-sandbox"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Stdout, "hello-sandbox") {
		t.Fatalf("explicit env not visible: %q", res.Stdout)
	}
}

// Default is no network: egress must fail.
func TestDockerSandboxNoNetworkByDefault(t *testing.T) {
	sb := newTestSandbox(t)
	res := sh(sb, t, "wget -q -T 3 -O- http://1.1.1.1 >/dev/null 2>&1 && echo HAS_NET || echo NO_NET", agentcore.SandboxLimits{})
	if !strings.Contains(res.Stdout, "NO_NET") {
		t.Fatalf("expected no network egress, got: %q", res.Stdout)
	}
}

// Root filesystem is read-only; only the workdir is writable.
func TestDockerSandboxReadOnlyRoot(t *testing.T) {
	sb := newTestSandbox(t)
	res := sh(sb, t,
		"touch /etc/should_fail 2>/dev/null && echo ROOT_WRITABLE || echo ROOT_RO; "+
			"touch /work/ok 2>/dev/null && echo WORK_WRITABLE || echo WORK_RO",
		agentcore.SandboxLimits{})
	if !strings.Contains(res.Stdout, "ROOT_RO") {
		t.Fatalf("expected read-only root, got: %q", res.Stdout)
	}
	if !strings.Contains(res.Stdout, "WORK_WRITABLE") {
		t.Fatalf("expected writable workdir, got: %q", res.Stdout)
	}
}

// Non-zero exit codes propagate as results, not errors.
func TestDockerSandboxExitCode(t *testing.T) {
	sb := newTestSandbox(t)
	res := sh(sb, t, "exit 7", agentcore.SandboxLimits{})
	if res.ExitCode != 7 {
		t.Fatalf("exit code = %d, want 7", res.ExitCode)
	}
}

// A command exceeding its timeout is killed and reported.
func TestDockerSandboxTimeoutKills(t *testing.T) {
	sb := newTestSandbox(t)
	res := sh(sb, t, "sleep 30", agentcore.SandboxLimits{TimeoutSeconds: 2})
	if !res.Killed {
		t.Fatalf("expected killed result, got %+v", res)
	}
}
