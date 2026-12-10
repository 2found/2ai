package agentcore

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	nativehost "github.com/2found/2ai/core/agentcore/host"
	"github.com/2found/2ai/core/ai"
)

// The recalled-memory block must not re-pay tokens for paraphrases of the same
// fact, but must keep genuinely distinct facts.
func TestDedupRecalledDropsParaphrasesKeepsDistinct(t *testing.T) {
	recalled := []MemoryEntry{
		{Kind: "learning", Content: "Top page by traffic is the homepage ('/'), followed by the novel details page for Kiem Lai ('/truyen/kiem-lai'), user profile ('/profile'), and admin novels manager ('/admin/novels')."},
		{Kind: "learning", Content: "The top page by traffic is the homepage ('/'), followed by the novel page '/truyen/kiem-lai' and user profile '/profile'."},
		{Kind: "learning", Content: "Top pages by traffic this week are the homepage (/), followed by the novel details page for kiem-lai (/truyen/kiem-lai), /profile, and admin pages (/admin/novels)."},
		{Kind: "preference", Content: "The user prefers stacked-area charts for time-series dashboards."},
	}
	got := dedupRecalled(recalled)
	if len(got) < 2 {
		t.Fatalf("dedup collapsed too much: %d kept", len(got))
	}
	// The distinct preference fact must survive.
	foundPref := false
	for _, m := range got {
		if strings.Contains(m.Content, "stacked-area") {
			foundPref = true
		}
	}
	if !foundPref {
		t.Fatal("dedup dropped a distinct fact (stacked-area preference)")
	}
	// At least one of the three traffic paraphrases must be dropped.
	if len(got) >= len(recalled) {
		t.Fatalf("expected paraphrases to be deduped, kept all %d", len(got))
	}
}

// Vietnamese paraphrases that differ only by diacritics / minor wording must be
// recognised as the same fact (accent folding), not kept as separate bullets.
func TestDedupRecalledFoldsVietnameseAccents(t *testing.T) {
	recalled := []MemoryEntry{
		{Kind: "learning", Content: "Trang có nhiều lượt truy cập nhất là trang chủ, sau đó là trang truyện Kiếm Lai và trang hồ sơ người dùng."},
		{Kind: "learning", Content: "Trang co nhieu luot truy cap nhat la trang chu, sau do la trang truyen Kiem Lai va trang ho so nguoi dung."},
		{Kind: "preference", Content: "Người dùng thích biểu đồ vùng xếp chồng cho dữ liệu theo thời gian."},
	}
	got := dedupRecalled(recalled)
	if len(got) != 2 {
		t.Fatalf("expected accent-only paraphrase to collapse to 2 bullets, got %d", len(got))
	}
}

func TestDedupRecalledNoFalsePositives(t *testing.T) {
	recalled := []MemoryEntry{
		{Kind: "learning", Content: "D7 retention is 22 percent for new readers."},
		{Kind: "learning", Content: "The payment conversion funnel drops most at the checkout step."},
		{Kind: "learning", Content: "Mobile accounts for 80 percent of sessions."},
	}
	if got := dedupRecalled(recalled); len(got) != 3 {
		t.Fatalf("distinct facts were wrongly deduped: %d/3 kept", len(got))
	}
}

// The recalled block is assembled into the system prefix and therefore charged
// on every turn of the run, so its size has to be bounded — nothing did that
// before. These pin both clamps, and that they clamp SIZE only: the block's
// heading and caveat wording are untouched.
func TestRecalledBlockClampsPerEntry(t *testing.T) {
	long := strings.Repeat("a", maxRecallEntryBytes*3)
	got := buildSystemPrompt(AgentDefinition{}, []MemoryEntry{{Kind: "fact", Content: long}}, nil)
	if !strings.Contains(got, "# Recalled memory") {
		t.Fatal("the recalled block is missing entirely")
	}
	if strings.Contains(got, long) {
		t.Fatal("a single memory was injected at full length; the per-entry clamp did not apply")
	}
	if !strings.Contains(got, "…[truncated]") {
		t.Error("the clamped entry does not say it was truncated")
	}
	// One over-long memory must not cost more than its own budget plus the
	// bullet's own few bytes of framing.
	if n := len(got); n > maxRecallEntryBytes+len(DefaultResponseFormatting)+512 {
		t.Errorf("prompt is %d bytes for one clamped memory — the clamp is not bounding the entry", n)
	}
}

func TestRecalledBlockClampsTotalSize(t *testing.T) {
	// Distinct facts (dedup must not be what removes them), each near the
	// per-entry cap, so together they blow the block budget several times over.
	var recalled []MemoryEntry
	for i := 0; i < 40; i++ {
		recalled = append(recalled, MemoryEntry{
			Kind:    "fact",
			Content: fmt.Sprintf("fact number %d: ", i) + strings.Repeat(string(rune('a'+i%26)), maxRecallEntryBytes/2),
		})
	}
	got := buildSystemPrompt(AgentDefinition{}, recalled, nil)
	bullets := strings.Count(got, "\n- (fact) ")
	if bullets == 0 {
		t.Fatal("the whole block was clamped away; the budget must still admit what fits")
	}
	if bullets == len(recalled) {
		t.Fatal("every memory was injected; the block budget did not apply")
	}
	if n := len(got); n > maxRecallBlockBytes+len(DefaultResponseFormatting)+2048 {
		t.Errorf("prompt is %d bytes, want the recalled block held near its %d-byte budget", n, maxRecallBlockBytes)
	}
}

// Clamping runs AFTER dedup, so a paraphrase cannot spend budget a distinct
// fact further down the list needed. Without that ordering the near-duplicates
// below would consume the block and the distinct fact would be cut.
func TestRecalledBlockClampsAfterDedup(t *testing.T) {
	filler := strings.Repeat("the homepage is the top page by traffic and always has been. ", 8)
	var recalled []MemoryEntry
	for i := 0; i < 30; i++ {
		recalled = append(recalled, MemoryEntry{Kind: "learning", Content: filler})
	}
	const distinct = "checkout conversion drops most at the address step"
	recalled = append(recalled, MemoryEntry{Kind: "fact", Content: distinct})

	got := buildSystemPrompt(AgentDefinition{}, recalled, nil)
	if !strings.Contains(got, distinct) {
		t.Fatal("thirty paraphrases of one learning spent the whole block budget and cut the distinct fact")
	}
}

// TestSystemPromptAdvertisesHeadersNotBodies verifies progressive disclosure:
// all enabled skill headers are listed, but no body is inlined and the loader is
// not called up front.
func TestSystemPromptAdvertisesHeadersNotBodies(t *testing.T) {
	var loaderCalls int
	recorder := &nativeRecorder{}
	faux := recordedNativeProvider(recorder, AssistantText("done"))
	agent, err := New(Config{
		NativeProvider: faux,
		Model:          "test",
		Definition: AgentDefinition{
			Soul:   "identity",
			Agents: "mission",
			Skills: []Skill{
				{ID: "query", Name: "query-runner", Description: "use for query reporting", Enabled: true},
				{ID: "email", Name: "emailer", Description: "use for outbound email", Enabled: true},
				{ID: "off", Name: "disabled-skill", Description: "never advertised", Enabled: false},
			},
			SkillLoader: func(_ context.Context, ids []string) (map[string]string, error) {
				loaderCalls++
				return map[string]string{"query": "steps for running safe queries"}, nil
			},
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if _, err := agent.Prompt(context.Background(), "please help with query reporting"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	if loaderCalls != 0 {
		t.Fatalf("loader must not run during perceive, got %d calls", loaderCalls)
	}
	var system string
	for _, m := range recorder.all()[0].Messages {
		if m.Role == RoleSystem {
			system = m.Content
		}
	}
	// All enabled headers present; disabled one absent.
	for _, want := range []string{"id: query", "query-runner", "id: email", "emailer"} {
		if !strings.Contains(system, want) {
			t.Fatalf("system prompt missing header %q: %q", want, system)
		}
	}
	if strings.Contains(system, "disabled-skill") {
		t.Fatalf("disabled skill advertised: %q", system)
	}
	// No bodies inlined.
	if strings.Contains(system, "steps for running safe queries") {
		t.Fatalf("system prompt should not inline skill bodies: %q", system)
	}
}

// TestReadSkillRoundTrip verifies the model can pull exactly one body on demand
// via read_skill, even under the default-deny policy, and the loader is asked for
// only that skill.
func TestReadSkillRoundTrip(t *testing.T) {
	var loadedIDs []string
	faux := scriptedNativeProvider(
		AssistantToolCall("c1", readSkillToolName, `{"id":"query"}`),
		AssistantText("loaded and done"),
	)
	agent, err := New(Config{
		NativeProvider: faux,
		Model:          "test",
		Definition: AgentDefinition{
			Skills: []Skill{
				{ID: "query", Name: "query-runner", Description: "use for query reporting", Enabled: true},
				{ID: "email", Name: "emailer", Description: "use for outbound email", Enabled: true},
			},
			SkillLoader: func(_ context.Context, ids []string) (map[string]string, error) {
				loadedIDs = append(loadedIDs, ids...)
				return map[string]string{
					"query": "steps for running safe queries",
					"email": "steps for sending email",
				}, nil
			},
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	res, err := agent.Prompt(context.Background(), "anything")
	if err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	// Loader asked for exactly the one requested skill.
	if len(loadedIDs) != 1 || loadedIDs[0] != "query" {
		t.Fatalf("loaded IDs = %v, want [query]", loadedIDs)
	}
	// The tool result fed back to the model carries that one body.
	var sawBody bool
	for _, m := range res.Messages {
		if m.Role == RoleTool && m.Name == readSkillToolName && strings.Contains(m.Content, "steps for running safe queries") {
			sawBody = true
		}
		if strings.Contains(m.Content, "steps for sending email") {
			t.Fatalf("unrequested skill body entered context: %q", m.Content)
		}
	}
	if !sawBody {
		t.Fatalf("read_skill body never reached the model: %+v", res.Messages)
	}
	// The call was allowed despite default-deny policy.
	for _, tr := range res.Tools {
		if tr.Tool == readSkillToolName && !tr.Allowed {
			t.Fatalf("read_skill was blocked by policy: %+v", tr)
		}
	}
}

// TestReadSkillServesPreloadedBody verifies a preloaded body is returned without
// a loader configured.
func TestReadSkillServesPreloadedBody(t *testing.T) {
	faux := scriptedNativeProvider(
		AssistantToolCall("c1", readSkillToolName, `{"id":"sql-runner"}`),
		AssistantText("done"),
	)
	agent, err := New(Config{
		NativeProvider: faux,
		Model:          "test",
		Definition: AgentDefinition{
			Skills: []Skill{{Name: "sql-runner", Description: "sql helper", Body: "preloaded body", Enabled: true}},
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	res, err := agent.Prompt(context.Background(), "need sql help")
	if err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	var sawBody bool
	for _, m := range res.Messages {
		if m.Role == RoleTool && strings.Contains(m.Content, "preloaded body") {
			sawBody = true
		}
	}
	if !sawBody {
		t.Fatalf("preloaded body not returned by read_skill: %+v", res.Messages)
	}
}

// A recalled bullet the request still carries verbatim is not repeated; one
// only a compaction summary covers is, since the summary may have dropped it.
func TestNativeRecalledMemorySkipsOnlyVisibleBullets(t *testing.T) {
	recalled := []MemoryEntry{{ID: "a", Kind: "fact", Content: "alpha"}, {ID: "b", Kind: "fact", Content: "bravo"}}
	block := func(content string) *ai.Message {
		return &ai.Message{Role: "user", Content: ai.TextContent(content)}
	}
	decoded := []*ai.Message{block("# Recalled memory\n- (fact, id a) alpha\n"), block("hi"), block("# Recalled memory\n- (fact, id b) bravo\n")}
	stored := make([]json.RawMessage, len(decoded))
	for i, message := range decoded {
		stored[i], _ = json.Marshal(message)
	}
	// A resumed run holds plain stored messages as role-only stand-ins; the
	// bullets are read from their stored bytes.
	stubbed, stubbedFlags := make([]*ai.Message, len(decoded)), make([]bool, len(decoded))
	for i := range stubbed {
		stubbed[i], stubbedFlags[i] = &ai.Message{Role: "user"}, true
	}
	for _, history := range []struct {
		messages []*ai.Message
		stubbed  []bool
	}{{decoded, make([]bool, len(decoded))}, {stubbed, stubbedFlags}} {
		if got := nativeRecalledMemory(recalled, history.messages, stored, history.stubbed, nil); got != nil {
			t.Fatalf("every bullet is visible, got %q", ai.ContentText(got.Content))
		}
		summary, _ := json.Marshal(nativehost.Summary{PrefixCount: 2})
		got := nativeRecalledMemory(recalled, history.messages, stored, history.stubbed, summary)
		if got == nil || got.Role != "user" {
			t.Fatal("a summarized bullet was not re-injected")
		}
		if text := ai.ContentText(got.Content); !strings.Contains(text, "(fact, id a) alpha") || strings.Contains(text, "bravo") {
			t.Fatalf("memory = %q", text)
		}
	}
}

// Parallel subagents each assemble their recalled memory. The accent fold
// once shared one stateful transformer and panicked under that concurrency.
func TestDedupRecalledIsSafeConcurrently(t *testing.T) {
	recalled := []MemoryEntry{{Content: "Người dùng thích màu xanh dương khi thiết kế giao diện."}, {Content: "Long là kỹ sư phần mềm làm việc với Go."}, {Content: "Truyện Kiếm Lai được đọc nhiều nhất tuần này."}}
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 200 {
				if got := dedupRecalled(recalled); len(got) != 3 {
					t.Errorf("dedupRecalled kept %d entries", len(got))
					return
				}
			}
		}()
	}
	wg.Wait()
}

// A host chooses the formatting section: the default offers ```chart fences,
// the markdown one does not, "none" leaves the section out, and any other text
// replaces it.
func TestResponseFormattingIsTheHostsChoice(t *testing.T) {
	cases := []struct {
		formatting string
		want, not  []string
	}{
		// The library's own text names no host's domain: every agent gets it.
		{"", []string{"# Response formatting", "```chart", "markdown table"}, []string{"novel"}},
		{MarkdownResponseFormatting, []string{"# Response formatting", "markdown table", "Do not wrap the whole reply"}, []string{"```chart", "pie", "novel"}},
		{NoResponseFormatting, nil, []string{"# Response formatting"}},
		{"# Output\nPlain text only.", []string{"# Output\nPlain text only."}, []string{"# Response formatting"}},
	}
	for _, c := range cases {
		got := buildSystemPrompt(AgentDefinition{Soul: "You are a tester.", ResponseFormatting: c.formatting}, nil, []Skill{{ID: "s", Name: "s", Description: "d", Enabled: true}})
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("formatting %q: prompt lacks %q:\n%s", c.formatting, w, got)
			}
		}
		for _, n := range c.not {
			if strings.Contains(got, n) {
				t.Errorf("formatting %q: prompt has %q:\n%s", c.formatting, n, got)
			}
		}
		if !strings.Contains(got, "# Available skills") || strings.Contains(got, "\n\n\n") {
			t.Errorf("formatting %q: sections around it broke:\n%q", c.formatting, got)
		}
	}
}

// The authored mission is held to its budget; the host's own instructions
// follow it in the same section and are never cut by a long mission.
func TestHostInstructionsFollowTheMissionOutsideItsBudget(t *testing.T) {
	mission := strings.Repeat("m", maxAlwaysLoadedBytes*2)
	got := buildSystemPrompt(AgentDefinition{Agents: mission, Host: "HOST-RULES-END"}, nil, nil)
	if strings.Contains(got, mission) || !strings.Contains(got, "…[truncated]\nHOST-RULES-END") {
		t.Fatalf("mission clamp or host placement wrong:\n%.200s…%s", got, got[len(got)-80:])
	}
	only := buildSystemPrompt(AgentDefinition{Host: "HOST"}, nil, nil)
	if !strings.Contains(only, "# Mission & Context\nHOST") || (AgentDefinition{Host: "x"}).IsZero() {
		t.Fatalf("host-only definition: %q", only)
	}
}
