package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

var portableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,63}$`)

// A gateway in front of a Gemini-class backend rewrites a function name that
// starts with a digit and never restores it. The caller must still see the
// tool it declared, and the gateway must see nothing to rewrite.
func TestToolNamesSurviveAGatewayThatRewritesThem(t *testing.T) {
	const tool = "2found-hub_radar_scan"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Tools []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Tools) != 2 {
			t.Errorf("decode request: %v %+v", err, req)
			return
		}
		for _, item := range req.Tools {
			if !portableName.MatchString(item.Function.Name) {
				t.Errorf("tool %q is not portable", item.Function.Name)
			}
		}
		name := req.Tools[0].Function.Name
		if name[0] >= '0' && name[0] <= '9' {
			name = "_" + name // the gateway's own repair
		}
		call := fmt.Sprintf(`{"index":0,"id":"call_1","type":"function","function":{"name":%q,"arguments":"{}"}}`, name)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[%s]}}]}\n\n", call)
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()
	client, err := NewNativeClient(ClientSpec{Name: "gateway", APIKey: "key", BaseURL: server.URL, Compat: DefaultCompat()})
	if err != nil {
		t.Fatal(err)
	}
	candidate, err := client.Candidate("lite", 100_000)
	if err != nil {
		t.Fatal(err)
	}
	object := json.RawMessage(`{"type":"object","properties":{}}`)
	transcript := NormalizeContext(Context{
		Messages: []Message{{Role: "user", Content: TextContent("scan")}},
		Tools:    []Tool{{Name: tool, Description: "Scan the radar.", Parameters: object}, {Name: "data-pool_query", Parameters: object}},
	})
	stream, err := candidate.Stream(context.Background(), candidate.Model, transcript, map[string]any{"maxTokens": 1024})
	if err != nil {
		t.Fatal(err)
	}
	result, err := stream.Result(context.Background())
	if err != nil || result.StopReason != "toolUse" {
		t.Fatalf("result = %+v, %v", result, err)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"name":"`+tool+`"`) || strings.Contains(string(encoded), `"_`+tool) {
		t.Fatalf("model call came back as %s, want %q", encoded, tool)
	}
}

func TestPortableToolNamesStayDistinctAndReversible(t *testing.T) {
	long := strings.Repeat("a", 80)
	tools := []string{"2a", "_2a", "web.search", "plain_tool", long + "x", long + "y"}
	names := toolWireNamesFor(tools)
	seen := map[string]string{}
	for _, tool := range tools {
		wire := names.toWire(tool)
		if !portableName.MatchString(wire) {
			t.Errorf("%q -> %q is not portable", tool, wire)
		}
		if other, ok := seen[wire]; ok {
			t.Errorf("%q and %q share wire name %q", other, tool, wire)
		}
		seen[wire] = tool
		if back := names.fromWire(wire); back != tool {
			t.Errorf("%q -> %q -> %q", tool, wire, back)
		}
	}
	if names.toWire("plain_tool") != "plain_tool" || names.toWire("_2a") != "_2a" {
		t.Error("a portable name was renamed")
	}
}

func TestPortableCompletionsBodyIsUntouchedOrFullyRenamed(t *testing.T) {
	clean := json.RawMessage(`{"model":"m","tools":[{"type":"function","function":{"name":"read","parameters":{"z":1,"a":2}}}],"messages":[{"role":"tool","name":"read","content":"<ok>"}]}`)
	out, _, err := portableCompletionsToolNames(clean)
	if err != nil || string(out) != string(clean) {
		t.Fatalf("portable body changed: %s %v", out, err)
	}
	body := json.RawMessage(`{"model":"m","tool_choice":{"type":"function","function":{"name":"2x"}},"tools":[{"type":"function","function":{"name":"2x","parameters":{}}}],"messages":[{"role":"system","tools":[{"type":"custom","custom":{"name":"9y"}}]},{"role":"assistant","tool_calls":[{"id":"c","type":"function","function":{"name":"2x","arguments":"{}"}}]},{"role":"tool","name":"2x","tool_call_id":"c","content":"ok"}]}`)
	out, names, err := portableCompletionsToolNames(body)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), `"2x"`) || strings.Contains(string(out), `"9y"`) || strings.Count(string(out), `"_2x"`) != 4 || !strings.Contains(string(out), `"_9y"`) {
		t.Fatalf("not every site was renamed: %s", out)
	}
	if names.fromWire("_2x") != "2x" || names.fromWire("_9y") != "9y" {
		t.Fatal("renames do not map back")
	}
}
