package ai

import (
	"io"
	"net/http"
	"strings"
)

const (
	maxProviderErrorBody   = 64 << 10
	truncatedErrorBodyNote = "\n[provider error body truncated]"
)

// readProviderErrorBody bounds adversarial or accidental error pages. Provider
// errors are diagnostic metadata, not model output; retaining 64 KiB is ample
// while preventing a gateway from making one failed request consume unbounded
// process memory on either a laptop or a server worker.
func readProviderErrorBody(r io.Reader) []byte {
	data, _ := io.ReadAll(io.LimitReader(r, maxProviderErrorBody+1))
	if len(data) <= maxProviderErrorBody {
		return data
	}
	data = data[:maxProviderErrorBody]
	return append(data, truncatedErrorBodyNote...)
}

// providerStatusForCode maps a machine-readable error code an in-band error
// carries onto the HTTP status it stands for, or 0 for an unknown code.
func providerStatusForCode(code string) int {
	switch normalizeErrorCode(code) {
	case "bad_request", "invalid_request", "invalid_request_error":
		return http.StatusBadRequest
	case "unprocessable_entity":
		return http.StatusUnprocessableEntity
	case "authentication_error", "invalid_api_key", "invalid_token", "token_expired",
		"unauthenticated", "unauthorized":
		return http.StatusUnauthorized
	case "access_denied", "forbidden", "permission_denied", "permission_error":
		return http.StatusForbidden
	case "rate_limit_error", "rate_limit_exceeded", "rate_limit", "rate_limited",
		"rate_limit_reached", "ratelimit", "too_many_requests", "request_throttled",
		"throttled", "throttling", "throttling_error", "throttling_exception",
		"throttling_allocation_quota", "request_limit_exceeded", "retry_later":
		return http.StatusTooManyRequests
	case "overloaded_error", "server_overloaded", "model_overloaded", "overloaded",
		"service_unavailable", "server_busy", "high_demand", "capacity_exceeded":
		return http.StatusServiceUnavailable
	default:
		return 0
	}
}

func normalizeErrorCode(code string) string {
	code = strings.TrimSpace(code)
	if code == "" {
		return ""
	}
	var normalized strings.Builder
	lastUnderscore := false
	previousWasLowerOrDigit := false
	for _, r := range code {
		original := r
		if r >= 'A' && r <= 'Z' {
			if previousWasLowerOrDigit && !lastUnderscore {
				normalized.WriteByte('_')
			}
			r += 'a' - 'A'
		}
		switch r {
		case '-', '.', ' ', '\t':
			r = '_'
		}
		if r == '_' {
			if normalized.Len() == 0 || lastUnderscore {
				continue
			}
			lastUnderscore = true
			previousWasLowerOrDigit = false
		} else {
			lastUnderscore = false
			previousWasLowerOrDigit = original >= 'a' && original <= 'z' || original >= '0' && original <= '9'
		}
		normalized.WriteRune(r)
	}
	return strings.Trim(normalized.String(), "_")
}
