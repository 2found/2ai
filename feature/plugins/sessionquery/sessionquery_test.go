package sessionquery

import (
	"context"
	"strings"
	"testing"

	"github.com/2found/2ai/core/agentcore"
)

// seedLog starts a native run's index holding the given messages, the way the
// loop restores a checkpoint.
func seedLog(t *testing.T, p Plugin, msgs ...agentcore.Message) *queryRun {
	t.Helper()
	ext, err := p.BeginRun(context.Background(), agentcore.RunInfo{})
	if err != nil || ext == nil {
		t.Fatalf("BeginRun = %v, %v", ext, err)
	}
	run := ext.(*queryRun)
	for i, m := range msgs {
		phase := agentcore.PhaseAppend
		if i == 0 {
			phase = agentcore.PhaseRestore
		}
		run.ObserveMessages(context.Background(), phase, i+1, []agentcore.Message{m})
	}
	return run
}

func queryPolicy(t *testing.T, msgs ...agentcore.Message) *queryRun {
	t.Helper()
	return seedLog(t, Plugin{Native: true}, msgs...)
}

func TestSessionQuery_FindsCompactedAwayDetail(t *testing.T) {
	p := queryPolicy(t,
		agentcore.Message{Role: agentcore.RoleUser, Content: "how many novels shipped in July?"},
		agentcore.Message{Role: agentcore.RoleAssistant, Content: "The July total was 1,284 novels across 12 sources."},
		agentcore.Message{Role: agentcore.RoleAssistant, Content: "Unrelated chatter about the weather."},
	)
	out, err := (&sessionQueryTool{policy: p}).Run(context.Background(), `{"query":"july total"}`)
	if err != nil {
		t.Fatalf("session_query: %v", err)
	}
	if !strings.Contains(out, "1,284") {
		t.Fatalf("expected the recovered figure, got %q", out)
	}
	if strings.Contains(out, "weather") {
		t.Fatalf("unrelated entry matched: %q", out)
	}
}

func TestSessionQuery_AllTokensMustMatch(t *testing.T) {
	p := queryPolicy(t,
		agentcore.Message{Role: agentcore.RoleAssistant, Content: "revenue was flat"},
		agentcore.Message{Role: agentcore.RoleAssistant, Content: "churn was up"},
		agentcore.Message{Role: agentcore.RoleAssistant, Content: "revenue and churn both moved"},
	)
	res, err := p.Search(context.Background(), SessionQueryRequest{Query: "revenue churn"})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(res.Matches) != 1 {
		t.Fatalf("token-AND should match exactly one entry, got %d", len(res.Matches))
	}
	if !strings.Contains(res.Matches[0].Excerpt, "both moved") {
		t.Fatalf("wrong match: %q", res.Matches[0].Excerpt)
	}
}

func TestSessionQuery_IgnoresCaseAndAccents(t *testing.T) {
	// The motivating case: Vietnamese content written with tones must be found
	// by a model that recalls the phrase without them, and vice versa.
	p := queryPolicy(t,
		agentcore.Message{Role: agentcore.RoleAssistant, Content: "Doanh thu tháng Bảy tăng 12%."},
	)
	for _, q := range []string{"doanh thu", "DOANH THU", "thang bay", "tháng bảy"} {
		res, err := p.Search(context.Background(), SessionQueryRequest{Query: q})
		if err != nil {
			t.Fatalf("Search(%q): %v", q, err)
		}
		if len(res.Matches) != 1 {
			t.Fatalf("query %q found %d matches, want 1 — accent/case folding is not working", q, len(res.Matches))
		}
	}
}

func TestSessionQuery_EmptyQueryBrowsesMostRecent(t *testing.T) {
	msgs := make([]agentcore.Message, 0, 20)
	for i := 0; i < 20; i++ {
		msgs = append(msgs, agentcore.Message{Role: agentcore.RoleAssistant, Content: strings.Repeat("entry ", 1) + string(rune('a'+i))})
	}
	p := queryPolicy(t, msgs...)
	res, err := p.Search(context.Background(), SessionQueryRequest{Limit: 5})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(res.Matches) != 5 {
		t.Fatalf("got %d matches, want the 5 most recent", len(res.Matches))
	}
	// Most recent first.
	if res.Matches[0].Seq < res.Matches[4].Seq {
		t.Fatal("browse order should be newest first")
	}
}

func TestSessionQuery_LimitIsCapped(t *testing.T) {
	msgs := make([]agentcore.Message, 0, 100)
	for i := 0; i < 100; i++ {
		msgs = append(msgs, agentcore.Message{Role: agentcore.RoleAssistant, Content: "match me"})
	}
	p := seedLog(t, Plugin{Native: true, MaxLimit: 3}, msgs...)
	out, err := (&sessionQueryTool{policy: p}).Run(context.Background(), `{"query":"match","limit":999}`)
	if err != nil {
		t.Fatalf("session_query: %v", err)
	}
	if !strings.HasPrefix(out, "3 match(es)") {
		t.Fatalf("MaxLimit not enforced: %q", out[:40])
	}
}

func TestSessionQuery_NoMatchesIsExplicit(t *testing.T) {
	p := queryPolicy(t, agentcore.Message{Role: agentcore.RoleAssistant, Content: "nothing relevant"})
	out, err := (&sessionQueryTool{policy: p}).Run(context.Background(), `{"query":"zzzzz"}`)
	if err != nil {
		t.Fatalf("session_query: %v", err)
	}
	if !strings.Contains(out, "No entries matched") || !strings.Contains(out, "searched 1") {
		t.Fatalf("a miss must distinguish 'no match' from 'empty log': %q", out)
	}

	empty := queryPolicy(t)
	out, _ = (&sessionQueryTool{policy: empty}).Run(context.Background(), `{"query":"x"}`)
	if !strings.Contains(out, "No searchable history") {
		t.Fatalf("empty log should say so: %q", out)
	}
}

func TestSessionQuery_ExcerptIsBounded(t *testing.T) {
	p := queryPolicy(t, agentcore.Message{Role: agentcore.RoleAssistant, Content: "needle " + strings.Repeat("x", 50_000)})
	res, err := p.Search(context.Background(), SessionQueryRequest{Query: "needle", ExcerptBytes: 200})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(res.Matches[0].Excerpt) > 200 {
		t.Fatalf("excerpt is %d bytes — retrieval must not blow the context it was meant to save",
			len(res.Matches[0].Excerpt))
	}
}

func TestSessionQuery_DeclinedWithoutNative(t *testing.T) {
	ext, err := Plugin{}.BeginRun(context.Background(), agentcore.RunInfo{})
	if err != nil || ext != nil {
		t.Fatalf("without Native there is nothing to search, so no tool: %v, %v", ext, err)
	}
}

func TestSessionQuery_RestoreReplacesTheIndex(t *testing.T) {
	p := queryPolicy(t, agentcore.Message{Role: agentcore.RoleAssistant, Content: "stale draft"})
	p.ObserveMessages(context.Background(), agentcore.PhaseRestore, 1, []agentcore.Message{{Role: agentcore.RoleAssistant, Content: "fresh checkpoint"}})
	res, _ := p.Search(context.Background(), SessionQueryRequest{Query: "draft"})
	if len(res.Matches) != 0 || res.Searched != 1 {
		t.Fatalf("a restore must replace what the run indexed before: %+v", res)
	}
}

func TestSessionQuery_CancelledContextSurfaces(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p := queryPolicy(t, agentcore.Message{Role: agentcore.RoleAssistant, Content: "x"})
	if _, err := (&sessionQueryTool{policy: p}).Run(ctx, `{"query":"x"}`); err == nil {
		t.Fatal("a cancelled search must surface, not read as 'no results'")
	}
}

func TestSessionQuery_MalformedArguments(t *testing.T) {
	p := queryPolicy(t, agentcore.Message{Role: agentcore.RoleAssistant, Content: "hi"})
	tool := &sessionQueryTool{policy: p}
	if _, err := tool.Run(context.Background(), `not json`); err == nil {
		t.Fatal("malformed arguments must error")
	}
	// An empty argument object (or empty string) is a valid browse request.
	if _, err := tool.Run(context.Background(), ``); err != nil {
		t.Fatalf("empty arguments should browse, got %v", err)
	}
	if _, err := tool.Run(context.Background(), `{}`); err != nil {
		t.Fatalf("empty object should browse, got %v", err)
	}
}

func TestFoldText(t *testing.T) {
	cases := map[string]string{
		"Tháng Bảy": "thang bay",
		"CAFÉ":      "cafe",
		"plain":     "plain",
		"Đơn":       "đon", // đ is a distinct letter, not a combining mark
	}
	for in, want := range cases {
		if got := foldText(in); got != want {
			t.Errorf("foldText(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFoldTokens_DedupesAndDropsPunctuation(t *testing.T) {
	got := foldTokens("Doanh-thu, doanh THU!")
	if len(got) != 2 || got[0] != "doanh" || got[1] != "thu" {
		t.Fatalf("foldTokens = %v, want [doanh thu]", got)
	}
	if len(foldTokens("   ")) != 0 {
		t.Fatal("blank query must produce no tokens")
	}
}
