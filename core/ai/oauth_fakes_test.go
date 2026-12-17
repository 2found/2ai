package ai

import (
	"context"
	"net/http"
)

// fakeTokenSource is a TokenSource that hands out queued tokens and records
// every Report call so tests can see which account served and how it fared.
type fakeTokenSource struct {
	tokens    []OAuthToken
	acquireN  int
	acquireEr error
	reports   []fakeReport
}

type fakeReport struct {
	tok OAuthToken
	err error
}

func (s *fakeTokenSource) Acquire(context.Context) (OAuthToken, error) {
	if s.acquireEr != nil {
		return OAuthToken{}, s.acquireEr
	}
	tok := s.tokens[s.acquireN%len(s.tokens)]
	s.acquireN++
	return tok, nil
}

func (s *fakeTokenSource) Report(_ context.Context, tok OAuthToken, err error) {
	s.reports = append(s.reports, fakeReport{tok: tok, err: err})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
