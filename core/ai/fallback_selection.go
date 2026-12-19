package ai

import (
	"context"
	"sync"
	"time"
)

// FallbackLadder is a host's sticky rung with bounded recovery. Falling back
// keeps later requests on the rung that worked, and after RecoverAfter on it,
// or RecoverAfterSuccesses requests served by it, the next request probes the
// rungs above it once before using it. A failed probe restarts both counts.
// It is safe for concurrent requests.
type FallbackLadder struct {
	RecoverAfter          time.Duration // zero means 5 minutes
	RecoverAfterSuccesses int           // zero means 8
	Now                   func() time.Time

	mu        sync.Mutex
	rung      int
	since     time.Time
	successes int
}

// Rung reports the rung later requests start from.
func (l *FallbackLadder) Rung() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.rung
}

// Resume restores a rung from a checkpoint; its recovery clock starts now.
func (l *FallbackLadder) Resume(rung int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.move(max(rung, 0))
}

// Bind sets the request's Start and Probe and wraps Commit to record which
// rung served it.
func (l *FallbackLadder) Bind(request FallbackRequest) FallbackRequest {
	l.mu.Lock()
	rung := min(l.rung, max(request.Candidates-1, 0))
	request.Start, request.Probe = rung, 0
	if rung > 0 && l.due() {
		request.Start, request.Probe = 0, rung
	}
	l.mu.Unlock()
	commit, probe := request.Commit, request.Probe
	request.Commit = func(ctx context.Context, index int) error {
		if commit != nil {
			if err := commit(ctx, index); err != nil {
				return err
			}
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		switch {
		case index != l.rung || probe > 0 && index >= probe: // moved, or the probe failed
			l.move(index)
		case index > 0:
			l.successes++
		}
		return nil
	}
	return request
}

// Skip moves later requests past rung when requests start there and a lower
// rung exists, and reports whether it moved. A host calls it when a rung's
// stream stopped answering after its output began: the fallback ladder cannot
// move past a committed attempt, so the turn is requested again, and starting
// it on the rung that just stalled costs another whole idle deadline (a
// gateway over a provider out of quota stalled every retry of a reader's live
// chat for two minutes). The recovery probe returns to the rung later.
func (l *FallbackLadder) Skip(rung, candidates int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if rung != l.rung || rung+1 >= candidates {
		return false
	}
	l.move(rung + 1)
	return true
}

func (l *FallbackLadder) due() bool {
	after, successes := l.RecoverAfter, l.RecoverAfterSuccesses
	if after <= 0 {
		after = 5 * time.Minute
	}
	if successes <= 0 {
		successes = 8
	}
	return l.successes >= successes || l.now().Sub(l.since) >= after
}

func (l *FallbackLadder) move(rung int) {
	l.rung, l.since, l.successes = rung, l.now(), 0
}

func (l *FallbackLadder) now() time.Time {
	if l.Now != nil {
		return l.Now()
	}
	return time.Now()
}
