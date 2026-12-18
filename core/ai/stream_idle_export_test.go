package ai

import "time"

// SetStreamIdleTimeoutForTest shrinks the idle deadline of every streamed
// provider path until the returned function restores it. Tests that use it
// must not run in parallel.
func SetStreamIdleTimeoutForTest(d time.Duration) (restore func()) {
	old := streamIdleTimeout
	streamIdleTimeout = d
	return func() { streamIdleTimeout = old }
}

// SetFirstTokenTimeoutForTest shrinks the default first-token deadline of
// every streamed provider path until the returned function restores it. Tests
// that use it must not run in parallel.
func SetFirstTokenTimeoutForTest(d time.Duration) (restore func()) {
	old := firstTokenTimeout
	firstTokenTimeout = d
	return func() { firstTokenTimeout = old }
}
