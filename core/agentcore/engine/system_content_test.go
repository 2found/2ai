package engine_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/2found/2ai/core/ai"
)

func systemContentMessage(t *testing.T, pattern, role string, stamp any) *ai.Message {
	t.Helper()
	fields := map[string]any{"role": role, "content": []any{}, "timestamp": stamp, "sections": map[string]any{"first": "section", "removed": nil}}
	if stamp == "missing" {
		delete(fields, "timestamp")
	}
	text := map[string]any{"type": "text", "text": "body"}
	switch pattern {
	case "null_slot":
		fields["content"] = []any{nil}
	case "text_null":
		fields["content"] = []any{text, nil}
	case "null_text":
		fields["content"] = []any{nil, text}
	case "text":
		fields["content"] = "body"
	case "null":
		fields["content"] = nil
	case "missing":
		delete(fields, "content")
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	var message ai.Message
	if err := json.Unmarshal(raw, &message); err != nil {
		t.Fatal(err)
	}
	if pattern == "hole" {
		message.Content = ai.BlockReferences(nil)
	}
	if pattern == "hole_text" {
		message.Content = ai.BlockReferences(nil, &ai.ContentBlock{Type: "text", Text: "body"})
	}
	return &message
}

func systemReadFailure(value any) string {
	if err, ok := value.(error); ok {
		var wrapped *json.MarshalerError
		for errors.As(err, &wrapped) {
			err = wrapped.Err
		}
		return err.Error()
	}
	return fmt.Sprint(value)
}

func TestPiSystemContent(t *testing.T) {
	raw, err := os.ReadFile("testdata/pi-system-content.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		UpstreamCommit string
		Helpers        []struct {
			Pattern, Operation string
			Expected           json.RawMessage
		}
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.UpstreamCommit != "eeac84ca92498ac18b6832754d01aef1d3c5f654" || len(fixture.Helpers) != 36 {
		t.Fatal("unexpected system-content oracle coverage")
	}
	for _, tc := range fixture.Helpers {
		t.Run("helper/"+tc.Pattern+"/"+tc.Operation, func(t *testing.T) {
			message := systemContentMessage(t, tc.Pattern, "system", 1)
			var value, problem any
			func() {
				defer func() {
					if failure := recover(); failure != nil {
						problem = systemReadFailure(failure)
					}
				}()
				switch tc.Operation {
				case "content":
					value = ai.ContentText(message.Content, "|")
				case "system":
					value = ai.GetSystemMessageText(*message)
				case "update":
					value = ai.RenderSystemMessageUpdate(*message)
				case "current":
					value = ai.GetCurrentSystemMessage([]ai.Message{*message})
				}
			}()
			assertStateListJSON(t, map[string]any{"value": value, "error": problem}, tc.Expected)
		})
	}
}
