// Package sessionquery gives an agent retrieval over its own conversation: the
// restored native checkpoint plus every message the run adds.
//
// It is the read path that makes compaction safe. Compaction is lossy on
// purpose: once the loop summarizes an older span, the detail is gone from the
// model's context — but the run still holds it, fully intact. Without a way back in, a long run reasons from a summary of a summary
// and re-runs tools it already ran to recover facts it already had. With this
// plugin, the context can shrink freely, because anything dropped is one query
// away.
//
// It is deliberately NOT part of compaction (a run may query without ever
// compacting, and a compacting run need not query), and a query is scoped to
// the run that owns it.
//
// Ported from deepseek-harness's session-query capability family
// (packages/session-query, MIT), whose reference provider is SQLite FTS.
package sessionquery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"

	"github.com/2found/2ai/core/agentcore"
)

// SessionQueryRequest is one retrieval request.
type SessionQueryRequest struct {
	// Query is free text. Empty means "return the most recent entries", which is
	// how a model browses rather than searches.
	Query string
	// Limit caps the matches returned. 0 uses defaultSessionQueryLimit.
	Limit int
	// ExcerptBytes caps each match's excerpt. 0 uses defaultSessionExcerptBytes.
	ExcerptBytes int
}

// SessionQueryResult is a page of matches.
type SessionQueryResult struct {
	Matches []SessionMatch
	// Searched is how many entries were considered, so the model can tell "no
	// matches in a big log" from "the log is nearly empty".
	Searched int
}

// SessionMatch is one hit.
type SessionMatch struct {
	Seq     int            `json:"seq"`
	Turn    int            `json:"turn,omitempty"`
	Role    agentcore.Role `json:"role,omitempty"`
	Excerpt string         `json:"excerpt"`
	// Score is the relevance score; higher is better: matched-token count,
	// then recency.
	Score float64 `json:"score,omitempty"`
}

const (
	defaultSessionQueryLimit   = 10
	defaultSessionExcerptBytes = 600
	maxSessionQueryLimit       = 50
)

// Plugin installs retrieval over the run's own conversation.
type Plugin struct {
	// Native enables retrieval over this run's original native checkpoint and
	// newly appended messages, including detail hidden by request compaction.
	// false declines every run.
	Native bool
	// MaxLimit caps what one query may return regardless of what the model asks
	// for. 0 uses maxSessionQueryLimit.
	MaxLimit int
}

// Name identifies the plugin and the extension it installs.
func (Plugin) Name() string { return "session_query" }

// Register adds the plugin as a run extension.
func (p Plugin) Register(r *agentcore.Registry) error {
	r.AddExtension(p)
	return nil
}

// BeginRun builds this run's index. Without Native there is nothing to search,
// so the plugin DECLINES rather than advertising a tool that can only ever
// answer "nothing".
func (p Plugin) BeginRun(_ context.Context, _ agentcore.RunInfo) (agentcore.Extension, error) {
	if !p.Native {
		return nil, nil
	}
	maxLimit := p.MaxLimit
	if maxLimit <= 0 {
		maxLimit = maxSessionQueryLimit
	}
	return &queryRun{maxLimit: maxLimit}, nil
}

// entry is one message the run has seen, in order.
type entry struct {
	seq     int
	turn    int
	message agentcore.Message
}

// queryRun is one run's index and retrieval policy.
type queryRun struct {
	maxLimit int
	mu       sync.RWMutex
	entries  []entry
}

// ObserveMessages indexes the restored checkpoint, host input and every
// appended message, so compaction cannot hide them from the search.
func (r *queryRun) ObserveMessages(_ context.Context, phase agentcore.ObservePhase, turn int, messages []agentcore.Message) {
	if phase != agentcore.PhaseRestore && phase != agentcore.PhaseExternalInput && phase != agentcore.PhaseAppend {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if phase == agentcore.PhaseRestore {
		r.entries = nil
	}
	for _, message := range messages {
		r.entries = append(r.entries, entry{seq: len(r.entries) + 1, turn: turn, message: message})
	}
}

// Search ranks this run's messages against the request.
func (r *queryRun) Search(ctx context.Context, req SessionQueryRequest) (SessionQueryResult, error) {
	if err := ctx.Err(); err != nil {
		return SessionQueryResult{}, err
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return searchEntries(r.entries, req), nil
}

// Name identifies the extension in composition diagnostics.
func (*queryRun) Name() string { return "session_query" }

// Tools contributes the retrieval tool.
func (r *queryRun) Tools() []agentcore.Tool { return []agentcore.Tool{&sessionQueryTool{policy: r}} }

// SelfGated exempts session_query from the permission gate: it reads this run's
// OWN conversation — text this agent already produced and was already shown —
// so it grants no capability the agent has not already exercised.
func (*sessionQueryTool) SelfGated() bool { return true }

// searchEntries is a bounded scan of one run's own messages: already scoped,
// so a scan is the right shape here and only here. Matching is token-AND over
// accent-folded, case-folded text: a query for "doanh thu" finds "Doanh Thu"
// and "doanh-thu", because a model that half-remembers a phrase should still
// find it.
func searchEntries(log []entry, req SessionQueryRequest) SessionQueryResult {
	tokens := foldTokens(req.Query)
	excerpt := req.ExcerptBytes
	if excerpt <= 0 {
		excerpt = defaultSessionExcerptBytes
	}

	var out []SessionMatch
	searched := 0
	for _, e := range log {
		text := e.message.Content
		if text == "" {
			continue
		}
		searched++
		score, ok := scoreTokens(text, tokens)
		if !ok {
			continue
		}
		out = append(out, SessionMatch{
			Seq:     e.seq,
			Turn:    e.turn,
			Role:    e.message.Role,
			Excerpt: agentcore.TruncateMiddle(text, excerpt),
			Score:   score,
		})
	}

	// Rank by score, then most recent first — a tie between two equally relevant
	// entries should surface the one the model saw last.
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].Seq > out[j].Seq
	})
	limit := req.Limit
	if limit <= 0 {
		limit = defaultSessionQueryLimit
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return SessionQueryResult{Matches: out, Searched: searched}
}

// scoreTokens reports whether text matches every query token, and how strongly.
// An empty token list matches everything with score 0, which is how a
// query-less request degrades to "most recent entries".
func scoreTokens(text string, tokens []string) (float64, bool) {
	if len(tokens) == 0 {
		return 0, true
	}
	folded := foldText(text)
	score := 0.0
	for _, tok := range tokens {
		n := strings.Count(folded, tok)
		if n == 0 {
			return 0, false
		}
		// Diminishing returns: an entry mentioning a term twenty times is not
		// twenty times more relevant than one mentioning it twice.
		score += 1 + float64(n-1)/10
	}
	return score, true
}

// foldTokens splits a query into folded, deduplicated tokens.
func foldTokens(q string) []string {
	fields := strings.FieldsFunc(foldText(q), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	seen := map[string]bool{}
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if f == "" || seen[f] {
			continue
		}
		seen[f] = true
		out = append(out, f)
	}
	return out
}

// foldText lowercases and strips combining marks, so accented and unaccented
// spellings compare equal (Vietnamese content is the motivating case: a model
// recalling "doanh thu" must match "doanh thu" written with tones).
func foldText(s string) string {
	t := transform.Chain(norm.NFD, runes.Remove(runes.In(unicode.Mn)), norm.NFC)
	folded, _, err := transform.String(t, s)
	if err != nil {
		folded = s
	}
	return strings.ToLower(folded)
}

// sessionQueryToolName is the built-in tool. Like read_skill / read_spill /
// job it bypasses the permission gate: it can only return text this run
// already produced or was given.
const sessionQueryToolName = "session_query"

// sessionQueryTool is the model-facing retrieval tool.
type sessionQueryTool struct {
	policy *queryRun
}

func (t *sessionQueryTool) Name() string { return sessionQueryToolName }

// Parallel: a pure read, safe to run alongside other parallel-eligible calls.
func (t *sessionQueryTool) Parallel() bool { return true }

func (t *sessionQueryTool) Schema() agentcore.ToolSchema {
	return agentcore.ToolSchema{
		Name:   sessionQueryToolName,
		Strict: agentcore.ToolStrictEnabled,
		Description: "Search this session's own history, including parts that were summarized away by compaction. " +
			"Use it to recover a detail you no longer see in context — an earlier query result, a number, a decision — " +
			"instead of re-running the tool that produced it. Matching ignores case and accents and requires every " +
			"word in the query to appear. Omit 'query' to list the most recent entries.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query": map[string]any{
					"type":        "string",
					"description": "Words that must all appear in the entry. Omit to browse the most recent entries.",
				},
				"limit": map[string]any{
					"type":        "integer",
					"description": fmt.Sprintf("Maximum matches to return (default %d).", defaultSessionQueryLimit),
				},
			},
		},
	}
}

func (t *sessionQueryTool) Run(ctx context.Context, args string) (string, error) {
	if t.policy == nil {
		return "", errNoSessionQuery
	}
	var in struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	if strings.TrimSpace(args) != "" {
		if err := json.Unmarshal([]byte(args), &in); err != nil {
			return "", fmt.Errorf("invalid arguments: %w", err)
		}
	}
	limit := in.Limit
	if limit <= 0 {
		limit = defaultSessionQueryLimit
	}
	if limit > t.policy.maxLimit {
		limit = t.policy.maxLimit
	}
	res, err := t.policy.Search(ctx, SessionQueryRequest{Query: in.Query, Limit: limit})
	if err != nil {
		return "", err
	}
	return renderSessionMatches(in.Query, res), nil
}

// renderSessionMatches formats a result page for the model.
func renderSessionMatches(query string, res SessionQueryResult) string {
	if len(res.Matches) == 0 {
		if res.Searched == 0 {
			return "No searchable history yet in this session."
		}
		return fmt.Sprintf("No entries matched %q (searched %d entries).", query, res.Searched)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d match(es) of %d searched entries:\n", len(res.Matches), res.Searched)
	for _, m := range res.Matches {
		fmt.Fprintf(&b, "\n--- turn %d, message", m.Turn)
		if m.Role != "" {
			fmt.Fprintf(&b, " (%s)", m.Role)
		}
		b.WriteString("\n")
		b.WriteString(m.Excerpt)
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// errNoSessionQuery is returned when the tool runs without its run, which
// should be impossible (the loop only registers it with one).
var errNoSessionQuery = errors.New("agentcore: session query is not configured for this run")
