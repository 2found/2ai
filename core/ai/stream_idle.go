package ai

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"time"
)

// streamIdleTimeout and firstTokenTimeout are the deadlines a streamed request
// gets when its host names none. They are variables only so a test can shrink
// them; production code reads DefaultStreamIdleTimeout and
// DefaultFirstTokenTimeout.
var (
	streamIdleTimeout = DefaultStreamIdleTimeout
	firstTokenTimeout = DefaultFirstTokenTimeout
)

// FailureKindNoResponse is the failure kind of a streamed request whose
// provider did not answer in time: no response headers, or no event, within
// the first-token deadline, or no further event within the idle deadline. It
// tells a host "the provider did not answer" apart from a severed connection
// (provider_transport) or a refusal. It is transient: the attempt is retried
// once on its rung and then the next fallback rung is tried.
const FailureKindNoResponse = "provider_no_response"

// noResponseAttempts is how many attempts a rung gets for a provider that does
// not answer. Every such attempt costs a whole deadline, and a provider that
// twice failed to answer within it rarely answers on the third try, so the
// ladder moves on instead of spending the run's budget on one rung.
const noResponseAttempts = 2

type firstTokenKey struct{}

// WithFirstTokenTimeout sets the first-token deadline of the streamed provider
// requests made with ctx: the time from sending a request to its first stream
// event, response headers included. Zero keeps the client's or the default
// deadline; a negative value turns it off. It overrides
// ClientSpec.FirstTokenTimeout, so a host can tighten one call (a reader
// waiting on a live chat) without changing its clients.
func WithFirstTokenTimeout(ctx context.Context, d time.Duration) context.Context {
	if d == 0 {
		return ctx
	}
	return context.WithValue(ctx, firstTokenKey{}, d)
}

func hasFirstTokenTimeout(ctx context.Context) bool {
	_, ok := ctx.Value(firstTokenKey{}).(time.Duration)
	return ok
}

func firstTokenTimeoutOf(ctx context.Context) time.Duration {
	if d, ok := ctx.Value(firstTokenKey{}).(time.Duration); ok {
		return d
	}
	return firstTokenTimeout
}

type noResponseStage uint8

const (
	stageHeaders noResponseStage = iota
	stageFirstEvent
	stageNextEvent
)

// noResponseError is the failure of a streamed request whose provider did not
// answer in time. It is a net.Error with Timeout() true, so every classifier
// that treats a transport timeout as transient (protocol.IsRetryable, the turn
// retry) treats it the same way, and nativeFailureKind names it
// FailureKindNoResponse. Its text avoids the words the account-limit pattern
// matches, which would make it permanent.
type noResponseError struct {
	wait  time.Duration
	stage noResponseStage
}

func (e *noResponseError) Error() string {
	switch e.stage {
	case stageHeaders:
		return fmt.Sprintf("Request timed out: the provider sent no response within %s", e.wait)
	case stageFirstEvent:
		return fmt.Sprintf("Request timed out: the provider sent no event within %s", e.wait)
	}
	return fmt.Sprintf("Request timed out: the provider stream sent no event for %s", e.wait)
}
func (e *noResponseError) Timeout() bool   { return true }
func (e *noResponseError) Temporary() bool { return true }

// noResponseCause returns the no-response error that cancelled ctx, or nil
// when ctx is live or was cancelled for any other reason. The SSE readers end
// quietly when their context is cancelled (the caller aborted, which is not a
// failure); a provider that did not answer is a failure and must surface.
func noResponseCause(ctx context.Context) error {
	var failure *noResponseError
	if errors.As(context.Cause(ctx), &failure) {
		return failure
	}
	return nil
}

// streamWatch is the one liveness watch of every streamed provider request.
// It enforces two deadlines and cancels the request (cancel is the
// cause-carrying cancel of the context the request was built with, the only
// thing that unblocks a dial, a header wait or a Read in progress) with a
// *noResponseError when either passes:
//
//   - first token: from sending the request to its first stream event, the
//     response headers included. The http.Client cannot do this: its
//     ResponseHeaderTimeout is not set on a host's client or the default one,
//     and an OpenAI-compatible gateway that holds its headers until the
//     upstream's first chunk (CLIProxyAPI does) waited out the run.
//   - idle: how long the body may go without an event once the headers are in.
//     Only time inside Read counts, so a slow consumer never trips it.
//
// On an SSE body an event is a field line (data:, event:, id:); a comment line
// (": keepalive") is not. A gateway's keep-alive says the gateway is alive,
// not that the provider behind it is: a gateway that sent a comment every 15 s
// over a stalled upstream kept a reader's run waiting ten minutes, because the
// idle watch counted the comments as life. On a body that is not SSE any byte
// counts. A buffered (non-streamed) completion is not watched: its headers
// arrive only once the model has finished.
type streamWatch struct {
	cancel   context.CancelCauseFunc
	idle     time.Duration
	sse      bool
	first    *time.Timer
	headers  atomic.Bool
	answered atomic.Bool
	failure  atomic.Pointer[noResponseError]
	// Read-side state, owned by the body's single reader.
	silent  time.Duration
	midLine bool
}

// watchStream starts the clock of one streamed request. Call it right before
// the request is sent, with the cancel of the request's own context. A nil
// watch is valid everywhere and watches nothing.
func watchStream(ctx context.Context, cancel context.CancelCauseFunc, sse bool) *streamWatch {
	w := &streamWatch{cancel: cancel, idle: streamIdleTimeout, sse: sse}
	if d := firstTokenTimeoutOf(ctx); d > 0 {
		w.first = time.AfterFunc(d, func() {
			if w.answered.Load() {
				return
			}
			stage := stageHeaders
			if w.headers.Load() {
				stage = stageFirstEvent
			}
			w.fail(&noResponseError{wait: d, stage: stage})
		})
	}
	return w
}

func (w *streamWatch) fail(err *noResponseError) {
	if w.failure.CompareAndSwap(nil, err) {
		w.cancel(err)
	}
}

// err ends a request that failed: it stops the clock and returns the watch's
// failure when the watch cut the request, else fallback. A request error after
// a cut is the cut's symptom, never its cause.
func (w *streamWatch) err(fallback error) error {
	if w != nil {
		w.stop()
		if failure := w.failure.Load(); failure != nil {
			return failure
		}
	}
	return fallback
}

// gotHeaders marks the response headers received.
func (w *streamWatch) gotHeaders() {
	if w != nil {
		w.headers.Store(true)
	}
}

// stop ends the first-token clock; the request is settled or abandoned.
func (w *streamWatch) stop() {
	if w != nil && w.first != nil {
		w.first.Stop()
	}
}

func (w *streamWatch) answer() {
	if w.answered.CompareAndSwap(false, true) {
		w.stop()
	}
}

// body watches a response body; the headers have arrived. Once the watch cut
// the request, every Read returns its *noResponseError.
func (w *streamWatch) body(body io.ReadCloser) io.ReadCloser {
	if w == nil || body == nil {
		return body
	}
	w.gotHeaders()
	return &watchedBody{ReadCloser: body, w: w}
}

// scan reports whether p carries an event: on SSE the start of a line that is
// neither blank nor a comment, otherwise any byte.
func (w *streamWatch) scan(p []byte) bool {
	if !w.sse {
		return len(p) > 0
	}
	event := false
	for _, c := range p {
		if c == '\n' || c == '\r' {
			w.midLine = false
			continue
		}
		if !w.midLine {
			w.midLine = true
			event = event || c != ':'
		}
	}
	return event
}

type watchedBody struct {
	io.ReadCloser
	w *streamWatch
}

func (b *watchedBody) Read(p []byte) (int, error) {
	w := b.w
	if failure := w.failure.Load(); failure != nil {
		return 0, failure
	}
	var timer *time.Timer
	fired := make(chan struct{})
	if w.idle > 0 {
		stage := stageNextEvent
		if !w.answered.Load() {
			stage = stageFirstEvent
		}
		timer = time.AfterFunc(w.idle-w.silent, func() {
			w.fail(&noResponseError{wait: w.idle, stage: stage})
			close(fired)
		})
	}
	started := time.Now()
	n, err := b.ReadCloser.Read(p)
	if timer != nil && !timer.Stop() {
		<-fired // the timer ran; let it finish so the verdict below is settled
	}
	if w.scan(p[:n]) {
		w.silent = 0
		w.answer()
	} else {
		w.silent += time.Since(started)
	}
	if err != nil {
		if failure := w.failure.Load(); failure != nil {
			return n, failure
		}
	}
	return n, err
}

func (b *watchedBody) Close() error {
	b.w.stop()
	return b.ReadCloser.Close()
}
