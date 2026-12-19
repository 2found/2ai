package agentcore

import (
	"context"
	"strings"
	"time"

	"github.com/2found/2ai/core/agentcore/engine"
	"github.com/2found/2ai/core/ai"
)

// failedTurnRetry decides whether a turn whose stream broke after it started
// is requested again. The fallback ladder retries a request only until its
// first output is committed downstream; past that point a broken stream ended
// the whole run, and a long task lost every turn before it to one network
// blip (a reasoning turn of several minutes is the usual victim).
//
// Requesting the turn again is safe when nothing the turn produced took
// effect or was shown as an answer: tools run only after a complete message,
// and the turn is retried only when its partial message holds no text (only
// thinking or a half-streamed tool call). Visible text would be followed by a
// second answer, so such a turn still ends the run. The errored message stays
// in the transcript, where every provider conversion skips it.
//
// A turn whose provider stopped answering (provider_no_response) is requested
// again from the next rung of the ladder, when there is one: the same rung
// would most likely stall again.
type failedTurnRetry struct {
	policy     RetryPolicy
	ladder     *ai.FallbackLadder
	candidates int
	used       int
	last       ai.FallbackAttempt
}

// observe records the request attempt that decided the turn's outcome.
func (r *failedTurnRetry) observe(attempt ai.FallbackAttempt) {
	r.last = attempt
}

// retry reports whether the failed turn is requested again, after waiting
// its backoff. It spends one of MaxAttempts-1 retries a run gets.
func (r *failedTurnRetry) retry(ctx context.Context, message *ai.Message) bool {
	attempt := r.last
	r.last = ai.FallbackAttempt{}
	if ctx.Err() != nil || message == nil || message.StopReason != "error" || r.used >= r.policy.Normalized().MaxAttempts-1 {
		return false
	}
	if !attempt.Outcome.Committed || attempt.Failure == nil || ai.IsContextOverflow(attempt.Failure) || !retryableTurnFailure(attempt.FailureKind) {
		return false
	}
	for _, block := range message.Content.Blocks.Values() {
		if block != nil && block.Type == "text" && strings.TrimSpace(block.Text) != "" {
			return false
		}
	}
	r.used++
	if attempt.FailureKind == ai.FailureKindNoResponse && r.ladder != nil {
		r.ladder.Skip(attempt.Rung, r.candidates)
	}
	delay := r.policy.Normalized().BaseDelay << (r.used - 1)
	if max := r.policy.Normalized().MaxDelay; max > 0 && delay > max {
		delay = max
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// retryableTurnFailure names the structural failure kinds a new request can
// cure: transport, a provider that stopped answering, protocol, decoding, a
// provider outage or throttle, and a failure nothing classified. An auth
// failure, a refusal, the host's own callback or a cancellation is final.
func retryableTurnFailure(kind string) bool {
	switch kind {
	case "unknown", "provider_transport", ai.FailureKindNoResponse, "provider_protocol", "provider_decode", "provider_unavailable", "provider_rate_limit":
		return true
	}
	return false
}

// decide turns a finished turn's decision into the engine's retry decision
// when the turn failed and may be requested again.
func (r *failedTurnRetry) decide(ctx context.Context, turn *engine.Turn, decision string, note func(string)) string {
	// The engine ends a failed turn on any other decision, so only an
	// explicit end outranks a retry.
	if turn == nil || turn.Message == nil || turn.Message.StopReason != "error" || decision == "end" {
		return decision
	}
	if !r.retry(ctx, turn.Message) {
		return decision
	}
	note("The model's response broke off before it finished; asking again")
	return engine.TurnRetry
}
