package ai

import (
	"testing"
	"time"
)

func publicationAwait[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(5 * time.Second):
		t.Fatal("publication did not settle")
		var zero T
		return zero
	}
}
