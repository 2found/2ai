// Package toolsearch defers groups of tools until the model asks for them.
//
// A host hands the plugin groups of tools (normally one group per connected MCP
// server). The model sees one prompt line per group and a single tool,
// tool_search. Calling it with keywords returns the matching tools' schemas and
// activates them: the native run declares them before its next turn, so the
// model calls them on the following turn. Tools nobody searched for never reach
// a request.
//
// The plugin knows nothing about MCP. Tools are agentcore.Tool values the host
// built; names must already be unique across groups and acceptable to the
// permission policy. Contributing a tool is not granting it: the host still
// permits tool_search and each tool by name.
package toolsearch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode"

	"github.com/2found/2ai/core/agentcore"
)

// ToolName is the stable name the model calls, and the name a policy must permit.
const ToolName = "tool_search"

// Defaults and ceilings.
const (
	DefaultMaxResults = 8
	maxQueryBytes     = 512
	maxResultBytes    = 48 << 10
	maxSelect         = 32
)

// Group is a set of deferred tools shown to the model as one prompt line.
type Group struct {
	// ID names the group in the prompt line and is matched by searches
	// (for example a connection id such as "gmail-founder"). Required.
	ID string
	// Summary completes the line: "<ID>: <n> tools - <Summary>". Optional.
	Summary string
	// Unavailable, when set, replaces the tool count in the line ("unavailable:
	// sign-in needed") and the group contributes no tools. The host words it.
	Unavailable string
	// Tools are the group's tools; each is deferred until activated.
	Tools []agentcore.Tool
}

// Plugin installs tool_search and defers the tools of its groups.
type Plugin struct {
	// Groups is the static set. Resolve, when set, replaces it for each run.
	Groups []Group
	// Resolve returns the groups for one run, so connections that differ per
	// agent or per user are bound at run start. An error aborts the run before
	// any model call; return a Group with Unavailable for a server that is down.
	Resolve func(ctx context.Context, info agentcore.RunInfo) ([]Group, error)
	// MaxResults bounds the tools one search returns and activates.
	// Zero means DefaultMaxResults.
	MaxResults int
}

// Name identifies the plugin.
func (Plugin) Name() string { return "toolsearch" }

// Register installs the run-scoped extension.
func (p Plugin) Register(r *agentcore.Registry) error {
	r.AddExtension(p)
	return nil
}

// BeginRun builds this run's state. It declines the run when there is nothing
// to defer.
func (p Plugin) BeginRun(ctx context.Context, info agentcore.RunInfo) (agentcore.Extension, error) {
	groups := p.Groups
	if p.Resolve != nil {
		var err error
		if groups, err = p.Resolve(ctx, info); err != nil {
			return nil, err
		}
	}
	run := &run{max: p.MaxResults, active: map[string]bool{}, owner: map[string]int{}}
	if run.max <= 0 {
		run.max = DefaultMaxResults
	}
	for gi, g := range groups {
		if strings.TrimSpace(g.ID) == "" {
			return nil, errors.New("toolsearch: group without an id")
		}
		run.groups = append(run.groups, g)
		if g.Unavailable != "" {
			continue
		}
		for _, t := range g.Tools {
			if t == nil {
				continue
			}
			name := t.Name()
			if name == ToolName {
				return nil, fmt.Errorf("toolsearch: group %q contributes a tool named %s", g.ID, ToolName)
			}
			if _, dup := run.owner[name]; dup {
				return nil, fmt.Errorf("toolsearch: tool %q appears in two groups", name)
			}
			run.owner[name] = gi
			run.tools = append(run.tools, t)
		}
	}
	if len(run.groups) == 0 {
		return nil, nil
	}
	return run, nil
}

// run is one run's instance: the groups and the set of activated tools.
type run struct {
	max    int
	groups []Group
	tools  []agentcore.Tool
	owner  map[string]int // tool name -> group index

	mu     sync.Mutex
	active map[string]bool
}

func (r *run) Name() string { return "toolsearch" }

// Tools contributes tool_search and every deferred tool (registered and gated,
// but undeclared until activated).
func (r *run) Tools() []agentcore.Tool {
	out := make([]agentcore.Tool, 0, len(r.tools)+1)
	out = append(out, &searchTool{run: r})
	return append(out, r.tools...)
}

// ToolDeferred withholds a group tool until tool_search activates it.
func (r *run) ToolDeferred(name string) bool {
	if _, ok := r.owner[name]; !ok {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.active[name]
}

// SystemPrompt is the standing cost: one line per group. It is fixed for the
// run, so it never invalidates the prompt prefix.
func (r *run) SystemPrompt() string {
	var b strings.Builder
	b.WriteString("Deferred tools: these tool groups are not loaded. Call " + ToolName +
		" with keywords (or select:name,name) to load the ones you need; they become callable on your next turn.\n")
	for _, g := range r.groups {
		fmt.Fprintf(&b, "- %s: ", clean(g.ID, 80))
		switch {
		case g.Unavailable != "":
			fmt.Fprintf(&b, "unavailable (%s)", clean(g.Unavailable, 120))
		case g.Summary != "":
			fmt.Fprintf(&b, "%d tools - %s", len(g.Tools), clean(g.Summary, 160))
		default:
			fmt.Fprintf(&b, "%d tools", len(g.Tools))
		}
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n")
}

type nativeState struct {
	Active []string `json:"active"`
}

// NativeState checkpoints the activated names so a resumed run keeps declaring
// the tools its transcript already used.
func (r *run) NativeState() (json.RawMessage, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	names := make([]string, 0, len(r.active))
	for name := range r.active {
		names = append(names, name)
	}
	sort.Strings(names)
	return json.Marshal(nativeState{Active: names})
}

// RestoreNativeState re-activates checkpointed tools that still exist.
func (r *run) RestoreNativeState(raw json.RawMessage) error {
	var st nativeState
	if err := json.Unmarshal(raw, &st); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, name := range st.Active {
		if _, ok := r.owner[name]; ok {
			r.active[name] = true
		}
	}
	return nil
}

func (r *run) activate(names []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, n := range names {
		r.active[n] = true
	}
}

type searchTool struct{ run *run }

func (*searchTool) Name() string { return ToolName }

// Bookkeeping refunds a turn spent only on searching against MaxTurns; the
// tool-call budget still bounds a search loop.
func (*searchTool) Bookkeeping() bool { return true }

func (t *searchTool) Schema() agentcore.ToolSchema {
	return agentcore.ToolSchema{
		Name: ToolName,
		Description: "Load deferred tools. Pass keywords (matched against tool names, descriptions and group ids) " +
			"or \"select:name1,name2\" for exact names. Matching tools are returned with their schemas and become " +
			"callable on your next turn. The groups you can search are listed in the system prompt.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query":       map[string]any{"type": "string", "maxLength": maxQueryBytes, "description": "Keywords, or select:name1,name2."},
				"max_results": map[string]any{"type": "integer", "minimum": 1, "description": "Most tools to load (default " + fmt.Sprint(DefaultMaxResults) + ")."},
			},
			"required": []string{"query"},
		},
	}
}

func (t *searchTool) Run(_ context.Context, args string) (string, error) {
	var in struct {
		Query      string `json:"query"`
		MaxResults int    `json:"max_results"`
	}
	if err := json.Unmarshal([]byte(args), &in); err != nil {
		return "", fmt.Errorf("%s: invalid arguments: %w", ToolName, err)
	}
	query := strings.TrimSpace(in.Query)
	if query == "" {
		return "", fmt.Errorf("%s: query is required", ToolName)
	}
	limit := t.run.max
	if in.MaxResults > 0 && in.MaxResults < limit {
		limit = in.MaxResults
	}
	matches := t.run.match(query, limit)
	if len(matches) == 0 {
		return "No deferred tool matches " + fmt.Sprintf("%q", clean(query, 80)) + ".\n" + t.run.unavailableNote() + "Try other keywords, or a group id from the system prompt.", nil
	}
	names := make([]string, len(matches))
	for i, m := range matches {
		names[i] = m.Name()
	}
	t.run.activate(names)
	return render(matches), nil
}

// match returns up to limit tools best matching the query.
func (r *run) match(query string, limit int) []agentcore.Tool {
	if rest, ok := strings.CutPrefix(query, "select:"); ok {
		var out []agentcore.Tool
		for _, name := range strings.Split(rest, ",") {
			name = strings.TrimSpace(name)
			if gi, ok := r.owner[name]; ok && len(out) < min(limit, maxSelect) {
				out = append(out, r.find(gi, name))
			}
		}
		return out
	}
	terms := tokens(query)
	if len(terms) == 0 {
		return nil
	}
	type scored struct {
		tool  agentcore.Tool
		score int
		order int
	}
	var hits []scored
	for order, tool := range r.tools {
		schema := tool.Schema()
		name := strings.ToLower(tool.Name())
		desc := strings.ToLower(schema.Description)
		group := strings.ToLower(r.groups[r.owner[tool.Name()]].ID)
		score := 0
		for _, term := range terms {
			switch {
			case name == term:
				score += 10
			case strings.Contains(name, term):
				score += 4
			case strings.Contains(group, term):
				score++
			case strings.Contains(desc, term):
				score += 2
			default:
				score -= 100 // every term must hit somewhere
			}
		}
		if score > 0 {
			hits = append(hits, scored{tool, score, order})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].score > hits[j].score })
	out := make([]agentcore.Tool, 0, min(limit, len(hits)))
	for _, h := range hits {
		if len(out) == limit {
			break
		}
		out = append(out, h.tool)
	}
	return out
}

func (r *run) find(group int, name string) agentcore.Tool {
	for _, t := range r.groups[group].Tools {
		if t != nil && t.Name() == name {
			return t
		}
	}
	return nil
}

func (r *run) unavailableNote() string {
	var parts []string
	for _, g := range r.groups {
		if g.Unavailable != "" {
			parts = append(parts, g.ID+" ("+clean(g.Unavailable, 80)+")")
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "Unavailable groups: " + strings.Join(parts, ", ") + ".\n"
}

// render lists each loaded tool with its schema, bounded as a whole.
func render(tools []agentcore.Tool) string {
	var b strings.Builder
	b.WriteString("Loaded " + fmt.Sprint(len(tools)) + " tool(s); call them on your next turn:\n")
	for _, t := range tools {
		schema := t.Schema()
		params, _ := json.Marshal(schema.Parameters)
		entry := fmt.Sprintf("\n%s\n%s\nparameters: %s\n", t.Name(), schema.Description, params)
		if b.Len()+len(entry) > maxResultBytes {
			b.WriteString("\n(" + t.Name() + " and any further matches loaded; their schemas were omitted for size and are in your tool list next turn)\n")
			continue
		}
		b.WriteString(entry)
	}
	return b.String()
}

func tokens(s string) []string {
	fields := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && r != '-' })
	return slices.Compact(fields)
}

// clean collapses whitespace and bounds a string that reaches the prompt, so a
// server-supplied label cannot inject structure or bloat the line.
func clean(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > max {
		s = strings.ToValidUTF8(s[:max], "") + "..."
	}
	return s
}
