package ai

import (
	"context"
)

func oauthCancelCause(ctx context.Context) error {
	cause := context.Cause(ctx)
	if cause == context.Canceled {
		name := "AbortError"
		return &OAuthDiagnosticError{Name: &name, Message: "The operation was aborted.", Code: 20}
	}
	if cause == context.DeadlineExceeded {
		name := "TimeoutError"
		return &OAuthDiagnosticError{Name: &name, Message: "The operation timed out.", Code: 23}
	}
	return cause
}
