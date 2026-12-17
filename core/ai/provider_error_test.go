package ai

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProviderHTTPErrorBodyIsBounded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(strings.Repeat("x", maxProviderErrorBody*2)))
	}))
	defer srv.Close()

	_, err := listOpenAIModels(context.Background(), srv.Client(), srv.URL, "key")
	if err == nil {
		t.Fatal("list succeeded, want HTTP error")
	}
	if !strings.Contains(err.Error(), "provider error body truncated") {
		t.Fatalf("error body was not visibly bounded: len=%d", len(err.Error()))
	}
	if len(err.Error()) > maxProviderErrorBody+256 {
		t.Fatalf("error retained too much body: len=%d", len(err.Error()))
	}
}

func TestProviderStatusForCodeAcceptsCamelCaseAndSeparators(t *testing.T) {
	for code, want := range map[string]int{
		"ThrottlingAllocationQuota": http.StatusTooManyRequests,
		"rateLimitError":            http.StatusTooManyRequests,
		"rate-limit-exceeded":       http.StatusTooManyRequests,
		"authentication_error":      http.StatusUnauthorized,
		"PERMISSION_DENIED":         http.StatusForbidden,
		"overloaded_error":          http.StatusServiceUnavailable,
		"invalid_request_error":     http.StatusBadRequest,
		"something_else":            0,
		"":                          0,
	} {
		if got := providerStatusForCode(code); got != want {
			t.Errorf("providerStatusForCode(%q) = %d, want %d", code, got, want)
		}
	}
}
