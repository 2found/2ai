package osbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync"

	"github.com/2found/2ai/core/agentcore"
)

// process adapts a started sandboxed command to agentcore.SandboxProcess (the
// shape of 2ai's own host adapter). The caller reads stdout and stderr
// directly; Wait reports the exit status and releases the call.
type process struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
	stderr io.ReadCloser
	runCtx context.Context
	cancel context.CancelFunc
	l      *launch

	killOnce sync.Once
	waitOnce sync.Once
	res      agentcore.SandboxResult
	err      error
}

func startProcess(cmd *exec.Cmd, runCtx context.Context, cancel context.CancelFunc, l *launch) (*process, error) {
	fail := func(what string, err error) (*process, error) {
		cancel()
		return nil, fmt.Errorf("os sandbox: %s: %w", what, err)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fail("stdin pipe", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fail("stdout pipe", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return fail("stderr pipe", err)
	}
	if err := cmd.Start(); err != nil {
		return fail("start", err)
	}
	l.track(cmd.Process.Pid)
	return &process{
		cmd: cmd, stdin: stdin, stdout: stdout,
		stderr: &noteReader{ReadCloser: stderr, note: l.proxy.note},
		runCtx: runCtx, cancel: cancel, l: l,
	}, nil
}

func (p *process) Stdin() io.WriteCloser { return p.stdin }
func (p *process) Stdout() io.ReadCloser { return p.stdout }
func (p *process) Stderr() io.ReadCloser { return p.stderr }

func (p *process) Kill() error {
	var err error
	p.killOnce.Do(func() {
		p.cancel()
		err = killProcessGroup(p.cmd)
		p.l.reap()
	})
	return err
}

func (p *process) Wait() (agentcore.SandboxResult, error) {
	p.waitOnce.Do(func() {
		runErr := p.cmd.Wait()
		_ = killProcessGroup(p.cmd)
		p.l.reap()
		if err := p.runCtx.Err(); err != nil {
			p.res.Killed, p.res.KillReason = true, "cancelled"
			if errors.Is(err, context.DeadlineExceeded) {
				p.res.KillReason = deadlineReason
			}
		} else if runErr != nil {
			var ee *exec.ExitError
			if errors.As(runErr, &ee) {
				p.res.ExitCode = ee.ExitCode()
				if p.res.ExitCode < 0 {
					p.res.ExitCode = 128 + signalOf(ee)
				}
			} else {
				p.err = fmt.Errorf("os sandbox: %w", runErr)
			}
		}
		p.cancel()
		p.l.release()
	})
	return p.res, p.err
}
