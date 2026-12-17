package agentcore

import (
	"bytes"
	"encoding/json"
	"fmt"

	nativehost "github.com/2found/2ai/core/agentcore/host"
	"github.com/2found/2ai/core/ai"
)

// nativeCheckpointRevision versions the native checkpoint: the opaque state a
// host stores between runs, the transcript as its stored bytes plus the run
// state the loop owns.
const nativeCheckpointRevision = "eeac84ca92498ac18b6832754d01aef1d3c5f654"

type nativeQuestion struct {
	CallID string          `json:"callId"`
	Args   json.RawMessage `json:"args"`
}

type nativeCheckpoint struct {
	Question      *nativeQuestion            `json:"question,omitempty"`
	Revision      string                     `json:"revision"`
	Model         json.RawMessage            `json:"model"`
	Messages      json.RawMessage            `json:"messages"`
	Summary       json.RawMessage            `json:"summary,omitempty"`
	Cleared       json.RawMessage            `json:"cleared,omitempty"`
	Goal          string                     `json:"goal,omitempty"`
	GoalRevisions []GoalRevision             `json:"goalRevisions,omitempty"`
	Plugins       map[string]json.RawMessage `json:"plugins,omitempty"`
}

// readNativeCheckpoint decodes state into checkpoint and returns its
// transcript as the stored elements (splitStoredMessages): everything but the
// transcript is decoded, and the transcript is validated as JSON in one pass
// without being decoded. A state whose "messages" member another key could
// shadow under encoding/json's case-insensitive matching is decoded whole, as
// before. An error is the first of decoding and splitting.
func readNativeCheckpoint(state json.RawMessage, checkpoint *nativeCheckpoint) ([]json.RawMessage, error) {
	start, end, ok, err := nativehost.LocateMember(state, "messages")
	if err != nil || !ok {
		if err := json.Unmarshal(state, checkpoint); err != nil {
			return nil, err
		}
		return splitStoredMessages(checkpoint.Messages)
	}
	stored, err := splitStoredMessages(state[start:end:end])
	if err != nil {
		return nil, err
	}
	rest := make([]byte, 0, len(state)-(end-start)+2)
	rest = append(append(append(rest, state[:start]...), "[]"...), state[end:]...)
	if err := json.Unmarshal(rest, checkpoint); err != nil {
		return nil, err
	}
	checkpoint.Messages = state[start:end:end]
	return stored, nil
}

// splitStoredMessages is a checkpoint's transcript as its stored elements. A
// null transcript is empty, as json.Unmarshal reads it.
func splitStoredMessages(raw json.RawMessage) ([]json.RawMessage, error) {
	if string(bytes.Trim(raw, " \t\r\n")) == "null" {
		return nil, nil
	}
	return nativehost.SplitMessages(raw)
}

// nativeHistory is the engine's history for stored messages. The engine reads
// a message's role, and a system message's sections and tool declarations;
// so a user, assistant or tool result message in the shape 2ai writes becomes
// a role-only stand-in (stubbed), and only the others are decoded.
func nativeHistory(stored []json.RawMessage, transcript *nativehost.Transcript) ([]*ai.Message, []bool, error) {
	history := make([]*ai.Message, len(stored))
	stubbed := make([]bool, len(stored))
	stubs := make([]ai.Message, 0, len(stored))
	for i, raw := range stored {
		if role, ok := transcript.PlainRole(i); ok && (role == "user" || role == "assistant" || role == "toolResult") {
			stubs = append(stubs, ai.Message{Role: role})
			history[i], stubbed[i] = &stubs[len(stubs)-1], true
			continue
		}
		if string(raw) == "null" {
			continue // as a decoded []*ai.Message holds it
		}
		message := new(ai.Message)
		if err := json.Unmarshal(raw, message); err != nil {
			return nil, nil, err
		}
		history[i] = message
	}
	return history, stubbed, nil
}

// writeNativeCheckpoint is json.Marshal(checkpoint) with messages as its
// transcript, written as they are rather than re-encoded: a stored message
// keeps its stored bytes, and one the run settled is json.Marshal's encoding
// already. For messages in that encoding the result is json.Marshal's.
func writeNativeCheckpoint(checkpoint nativeCheckpoint, messages []json.RawMessage) (json.RawMessage, error) {
	head, err := json.Marshal(struct {
		Question *nativeQuestion `json:"question,omitempty"`
		Revision string          `json:"revision"`
		Model    json.RawMessage `json:"model"`
	}{checkpoint.Question, checkpoint.Revision, checkpoint.Model})
	if err != nil {
		return nil, err
	}
	tail, err := json.Marshal(struct {
		Summary       json.RawMessage            `json:"summary,omitempty"`
		Cleared       json.RawMessage            `json:"cleared,omitempty"`
		Goal          string                     `json:"goal,omitempty"`
		GoalRevisions []GoalRevision             `json:"goalRevisions,omitempty"`
		Plugins       map[string]json.RawMessage `json:"plugins,omitempty"`
	}{checkpoint.Summary, checkpoint.Cleared, checkpoint.Goal, checkpoint.GoalRevisions, checkpoint.Plugins})
	if err != nil {
		return nil, err
	}
	size := len(head) + len(`,"messages":[]`) + len(tail)
	for _, raw := range messages {
		size += len(raw) + 1
	}
	out := make([]byte, 0, size)
	out = append(out, head[:len(head)-1]...)
	out = append(out, `,"messages":[`...)
	for i, raw := range messages {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(out, raw...)
	}
	out = append(out, ']')
	if len(tail) > 2 {
		out = append(out, ',')
		out = append(out, tail[1:]...)
	} else {
		out = append(out, '}')
	}
	return out, nil
}

// joinRawMessages encodes a JSON array of already encoded messages.
func joinRawMessages(messages []json.RawMessage) json.RawMessage {
	size := 2
	for _, raw := range messages {
		size += len(raw) + 1
	}
	out := make([]byte, 0, size)
	out = append(out, '[')
	for i, raw := range messages {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(out, raw...)
	}
	return append(out, ']')
}

// nativePluginState collects every extension's checkpoint state.
func (h *ToolHost) nativePluginState() (map[string]json.RawMessage, error) {
	plugins := make(map[string]json.RawMessage)
	for _, ext := range h.exts.all {
		if state, ok := ext.(NativeStateContributor); ok {
			raw, err := state.NativeState()
			if err != nil {
				return nil, fmt.Errorf("checkpoint %s: %w", ext.Name(), err)
			}
			plugins[ext.Name()] = raw
		}
	}
	return plugins, nil
}
