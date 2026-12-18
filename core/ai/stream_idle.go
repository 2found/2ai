package ai

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"time"
)

// streamIdleTimeout is the idle deadline a streamed response body gets. It is a
// variable only so a test can shrink it; production code reads
// DefaultStreamIdleTimeout.
var streamIdleTimeout = DefaultStreamIdleTimeout

// streamIdleError is the failure of a streamed response that went silent. It
// is a net.Error with Timeout() true, so every classifier that already treats a
// transport timeout as transient (protocol.IsRetryable, the failure kind
// "provider_transport", the turn retry) treats this the same way; it is not
// wrapped in anything that would hide that. Its text avoids the words the
// account-limit pattern matches, which would make it permanent.
type streamIdleError struct{ idle time.Duration }

func (e *streamIdleError) Error() string {
	return fmt.Sprintf("Request timed out: the provider stream was silent for %s", e.idle)
}
func (e *streamIdleError) Timeout() bool   { return true }
func (e *streamIdleError) Temporary() bool { return true }

// streamIdleCause returns the idle error that cancelled ctx, or nil when ctx is
// live or was cancelled for any other reason. The SSE readers end quietly when
// their context is cancelled (the caller aborted, which is not a failure); an
// idle cancel is a failure and must surface.
func streamIdleCause(ctx context.Context) error {
	var idle *streamIdleError
	if errors.As(context.Cause(ctx), &idle) {
		return idle
	}
	return nil
}

// watchStreamBody makes a streamed response body fail when it goes silent. One
// Read that waits longer than idle without receiving a byte cancels the request
// (cancel is the cause-carrying cancel of the context the request was built
// with, which is the only thing that unblocks a Read in progress) and every
// Read from then on returns the *streamIdleError. Any byte counts as life: SSE
// comments, Anthropic `ping` events and reasoning deltas all reset the clock by
// the Read that receives them. Time spent outside Read, in the consumer, is not
// counted, so a slow consumer never trips it. idle <= 0 returns body unchanged.
//
// This is the one idle mechanism of every streamed provider path. The
// http.Client's Timeout and ResponseHeaderTimeout cannot do this job: the
// first is absolute and the second ends when the headers arrive, so a gateway
// that sends its 200 and then nothing waited out the whole run.
func watchStreamBody(body io.ReadCloser, idle time.Duration, cancel context.CancelCauseFunc) io.ReadCloser {
	if idle <= 0 || body == nil {
		return body
	}
	return &idleBody{ReadCloser: body, idle: idle, cancel: cancel, err: &streamIdleError{idle: idle}}
}

type idleBody struct {
	io.ReadCloser
	idle    time.Duration
	cancel  context.CancelCauseFunc
	err     *streamIdleError
	tripped atomic.Bool
}

func (b *idleBody) Read(p []byte) (int, error) {
	if b.tripped.Load() {
		return 0, b.err
	}
	fired := make(chan struct{})
	timer := time.AfterFunc(b.idle, func() {
		b.tripped.Store(true)
		b.cancel(b.err)
		close(fired)
	})
	n, err := b.ReadCloser.Read(p)
	if !timer.Stop() {
		<-fired // the timer ran; let it finish so the verdict below is settled
		if err != nil {
			return n, b.err
		}
	}
	return n, err
}
