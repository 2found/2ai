package ai

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"
)

// Timeouts for the chat providers. There are two knobs, they do different jobs,
// and which of them applies depends on whether the request is STREAMED.
//
// Go's http.Client.Timeout is absolute: it covers dialing, the response headers,
// AND the full body read. For a chat provider the body IS the model generating —
// a turn that produces a complete HTML page can legitimately spend minutes
// there. Sizing that cap like a handshake (the old 120s) does not protect
// against a dead gateway; it kills the slowest *healthy* turns, and because the
// kill is deterministic the retry ladder then reproduces it on every attempt.
//
// ResponseHeaderTimeout looks like the safe replacement — time to first response
// header is a real liveness signal — but only on an SSE request. There the
// gateway writes its 200 immediately and the tokens follow, so headers precede
// generation. On a NON-streamed completion the response is a single buffered
// JSON document: headers do not leave the gateway until generation has finished,
// so a "header" deadline is a generation deadline wearing a disguise. Bench #4
// proved it — the first turn generated 9.5k tokens, the header deadline fired at
// exactly 60.3s, and the (successful) retry then spent 135s regenerating the
// same answer: 60s of dead wall clock and a doubled bill for a healthy call.
//
// So: the absolute cap applies to both paths and is sized for the slowest
// legitimate turn; the header deadline applies to the streamed path ONLY.
const (
	// DefaultChatTimeout bounds one chat exchange end to end, body included.
	DefaultChatTimeout = 10 * time.Minute
	// DefaultResponseHeaderTimeout bounds the wait for response headers on a
	// STREAMED request — the "is this gateway alive" check the absolute cap was
	// mistakenly doing. It is meaningless on a buffered completion.
	DefaultResponseHeaderTimeout = 60 * time.Second
	// DefaultStreamIdleTimeout bounds how long a STREAMED response body may
	// stay silent once its headers have arrived. The two knobs above leave
	// this gap: the header deadline ends when the 200 arrives and the absolute
	// cap equals a whole run, so a gateway that sends its headers and then
	// nothing (every upstream account in quota cooldown, a proxy that lost the
	// upstream) held a run until the run's own cap aborted it, and the retry
	// and fallback ladder never ran. A body that is silent for this long is
	// treated like a header timeout: a transient transport failure, retried on
	// the rung and then escalated.
	//
	// 120s, because both sides are real. Too short cuts a healthy turn: a
	// reasoning model behind a gateway that does not stream its reasoning is
	// silent from the first request byte to the first token, which at high
	// effort takes tens of seconds and occasionally past a minute, and the cut
	// is deterministic so every retry would reproduce it (the 120s chat
	// timeout this file once had). Too long wastes the run: a stall costs
	// attempts x this on every rung before the next fallback is reached, and
	// the default policy has three attempts. 120s is above the 100s at which
	// Cloudflare itself gives up on a silent origin (HTTP 524), so a
	// gateway behind it that is merely slow has already been answered by it;
	// it is well above Anthropic's ping cadence (about every 15s) and any
	// gateway that streams reasoning deltas, none of which is ever silent
	// for 10s; and it leaves a 600s run room for a stalled rung plus its
	// fallbacks. Any stream event resets the clock, so a slow but alive
	// stream is never cut, however long it runs. An SSE comment does not: it
	// is a gateway's keep-alive, sent while the upstream behind it may have
	// stalled. Applies only to streamed requests; a buffered completion's
	// body is already complete.
	DefaultStreamIdleTimeout = 120 * time.Second
	// DefaultFirstTokenTimeout bounds a STREAMED request from the moment it
	// is sent to its first stream event, the response headers included. The
	// idle deadline starts only once the headers are in, and a gateway that
	// holds its headers until the upstream's first chunk (measured on
	// CLIProxyAPI: headers and the first event arrive together, 3 s for a
	// short answer, 50 s for a reasoning one) leaves the header wait bounded
	// only by the 600 s request timeout of the OpenAI, Anthropic, Codex and
	// Pi transports, which equals a run. Sized like the idle deadline and for
	// the same reason: a reasoning model that does not stream its reasoning
	// is silent until its first token, and a cut that is too short is
	// deterministic. A failure is FailureKindNoResponse: retried once on the
	// rung, then the next fallback. A host overrides it per client
	// (ClientSpec.FirstTokenTimeout) or per call (WithFirstTokenTimeout).
	DefaultFirstTokenTimeout = 120 * time.Second
)

// setOptionalBearerAuth adds a Bearer credential only when one exists. Several
// OpenAI-compatible local engines accept unauthenticated requests; sending an
// empty `Authorization: Bearer ` header can make an otherwise valid local call
// fail at a proxy or middleware layer.
func setOptionalBearerAuth(req *http.Request, apiKey string) {
	if key := strings.TrimSpace(apiKey); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
}

// NewChatHTTPClient builds the HTTP client for NON-streamed chat completions: a
// generous absolute deadline and no header deadline, because the headers of a
// buffered completion arrive only once the model has finished. A zero timeout
// uses DefaultChatTimeout.
//
// Exported so a caller that knows its own latency envelope can size the cap
// itself rather than inheriting a default chosen for the slowest case.
func NewChatHTTPClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = DefaultChatTimeout
	}
	// Clone the stock transport so connection pooling, proxy support and HTTP/2
	// stay at their defaults.
	return &http.Client{Timeout: timeout, Transport: http.DefaultTransport.(*http.Transport).Clone()}
}

// NewStreamHTTPClient builds the HTTP client for SSE chat requests: the same
// absolute cap plus the header deadline, which is honest here — an SSE gateway
// flushes its headers before the first token, so a silent wait past
// DefaultResponseHeaderTimeout means the endpoint is not answering at all.
func NewStreamHTTPClient(timeout time.Duration) *http.Client {
	c := NewChatHTTPClient(timeout)
	c.Transport.(*http.Transport).ResponseHeaderTimeout = DefaultResponseHeaderTimeout
	return c
}

// isTimeout reports whether err is a deadline expiry rather than a severed
// connection, checking the net.Error contract and os.ErrDeadlineExceeded, which
// is what Client.Timeout surfaces on a body read.
func isTimeout(err error) bool {
	if errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ne interface{ Timeout() bool }
	return errors.As(err, &ne) && ne.Timeout()
}
