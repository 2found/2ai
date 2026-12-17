package ai

import (
	"errors"
	"net/http"
	"strings"

	"github.com/2found/2ai/core/ai/protocol"
)

// The OAuth account pools (native_oauth_pool.go, codex_native_pool.go) retry a
// logical request on the next account when the vendor rejects a credential.
// These helpers bound that rotation and classify which failures rotate.

// maxOAuthAuthAttempts is a hard safety ceiling for one logical provider
// operation. A healthy pool normally succeeds in one or two attempts; the
// larger ceiling lets a deliberately large server-side account pool rotate
// past revoked siblings without creating an unbounded request loop.
const maxOAuthAuthAttempts = 64

type oauthAttemptState struct {
	attempts int
	seen     map[string]struct{}
	lastAuth error
}

func newOAuthAttemptState() *oauthAttemptState {
	return &oauthAttemptState{seen: make(map[string]struct{})}
}

func (s *oauthAttemptState) accept(tok OAuthToken) bool {
	if s.attempts >= maxOAuthAuthAttempts || strings.TrimSpace(tok.AccessToken) == "" {
		return false
	}
	// A refreshed bearer for the same account is a valid next attempt, while an
	// exact account+bearer cycle proves the source has no new credential to offer.
	identity := tok.AccountID + "\x00" + tok.AccessToken
	if _, duplicate := s.seen[identity]; duplicate {
		return false
	}
	s.seen[identity] = struct{}{}
	s.attempts++
	return true
}

func isOAuthAuthFailure(err error) bool {
	var providerErr *protocol.ProviderError
	if !errors.As(err, &providerErr) {
		return false
	}
	switch providerErr.Status {
	case http.StatusUnauthorized:
		return true
	case http.StatusForbidden:
		// Some vendors encode a transient concurrency cap as 403. Let the normal
		// backoff layer handle that instead of burning a healthy sibling account.
		return !isOAuthConcurrencyCap(err)
	default:
		return false
	}
}

func isOAuthConcurrencyCap(err error) bool {
	var providerErr *protocol.ProviderError
	if !errors.As(err, &providerErr) || providerErr.Status != http.StatusForbidden {
		return false
	}
	return strings.Contains(strings.ToLower(providerErr.Message), "concurren")
}
