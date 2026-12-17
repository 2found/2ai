package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/2found/2ai/core/ai"
	"github.com/2found/2ai/core/jsonjs"
)

type InitialState struct {
	SystemPrompt  string
	Model         json.RawMessage
	ThinkingLevel string
	Tools         []*Tool
	Messages      []*ai.Message
}

// AgentConfig configures the stateful wrapper. Config supplies the shared loop
// hooks and stream options; state overrides its model fields.
type AgentConfig struct {
	Config
	StreamFn                   StreamFn
	PrepareNextTurnWithContext func(context.Context, *Turn) (*TurnUpdate, error)
}

type AgentOptions struct {
	InitialState InitialState
	AgentConfig
}

// State snapshots scalar fields while retaining live message/tool collections
// and message objects. List operations are synchronized; callers synchronize
// concurrent item edits.
type State struct {
	Model            json.RawMessage `json:"model,omitempty"`
	ThinkingLevel    string          `json:"thinkingLevel"`
	Tools            *ToolList       `json:"tools"`
	Messages         *MessageList    `json:"messages"`
	IsStreaming      bool            `json:"isStreaming"`
	StreamingMessage *ai.Message     `json:"streamingMessage,omitempty"`
	PendingToolCalls *ToolCallSet    `json:"pendingToolCalls"`
	ErrorMessage     *string         `json:"errorMessage,omitempty"`
}

// Listener has identity independently of its Go callback. Subscribing the same
// pointer twice is idempotent, as with Pi's Set of listener functions.
type Listener struct {
	Handle func(context.Context, Event) error
}

type activeRun struct {
	ctx             context.Context
	stopParent      func() bool
	snapshotFailure error
}

// Agent owns transcript state and awaited subscriptions. It invokes the
// native Go loop directly; no worker process or legacy Agent is involved.
type Agent struct {
	mu             sync.Mutex
	state          State
	messages       *MessageList
	options        AgentConfig
	listeners      map[*Listener]uint64
	nextListenerID uint64
	active         *activeRun
}

const defaultModel = `{"id":"unknown","name":"unknown","api":"unknown","provider":"unknown","baseUrl":"","reasoning":false,"input":[],"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0},"contextWindow":0,"maxTokens":0}`

// Pi assigns its module-level EMPTY_USAGE object to every wrapper failure.
// Retained failure messages therefore share usage across runs and agents.
// Callers must synchronize concurrent edits to these shared message objects.
var failureUsage = &ai.Usage{}

func NewAgent(options AgentOptions) (*Agent, error) {
	initial := options.InitialState
	state := State{Model: slices.Clone(initial.Model), ThinkingLevel: initial.ThinkingLevel,
		Tools: NewList(initial.Tools...), PendingToolCalls: &ToolCallSet{}}
	messages := append([]*ai.Message{}, initial.Messages...)
	if state.Model == nil || bytes.Equal(bytes.TrimSpace(state.Model), []byte("null")) {
		state.Model = json.RawMessage(defaultModel)
	}
	if state.ThinkingLevel == "" {
		state.ThinkingLevel = "off"
	}
	declarations, err := declareTools(state.Tools)
	if err != nil {
		return nil, err
	}
	baseline := ai.CreateInitialSystemMessage(initial.SystemPrompt, declarations)
	if baseline != nil && (len(messages) == 0 || messages[0] == nil || messages[0].Role != "system") {
		messages = append([]*ai.Message{baseline}, messages...)
	}
	// The source creates state before resolving the stream fallback. Invalid
	// initial tool declarations therefore take precedence over a missing stream.
	configured, err := normalizeAgentConfig(options.AgentConfig)
	if err != nil {
		return nil, err
	}
	return &Agent{state: state, messages: NewList(messages...), options: configured, listeners: map[*Listener]uint64{}}, nil
}

func normalizeAgentConfig(options AgentConfig) (AgentConfig, error) {
	if options.StreamFn == nil && options.AdmitRequest == nil {
		return options, errNoStream
	}
	if options.ConvertToLLM == nil {
		options.ConvertToLLM = defaultConvertToLLM
	}
	if options.ToolExecution == "" {
		options.ToolExecution = "parallel"
	}
	return options, nil
}

func defaultConvertToLLM(messages *MessageList) (*MessageList, error) {
	if messages == nil {
		return nil, jsonjs.PropertyReadError(true, "messages.filter")
	}
	// An own data property shadows Array.prototype.filter before species
	// construction or callback reads. Message-valued properties are not callable.
	if value, present := messages.GetProperty("filter"); present {
		kind := "an instance of Object"
		if value == nil {
			kind = "null"
		}
		return nil, fmt.Errorf(`messages.filter is not a function. (In 'messages.filter((message) => message.role === "system" || message.role === "user" || message.role === "assistant" || message.role === "toolResult")', 'messages.filter' is %s)`, kind)
	}
	result := NewList[*ai.Message]()
	// Array.filter skips holes and creates a new dense collection. Snapshot
	// indexed membership while retaining the message objects.
	input := messages.Clone()
	for _, index := range input.Keys() {
		message := input.Get(index)
		if message == nil {
			return nil, jsonjs.PropertyReadError(true, "message.role")
		}
		switch message.Role {
		case "system", "user", "assistant", "toolResult":
			result.Append(message)
		}
	}
	return result, nil
}

func (a *Agent) State() State {
	a.mu.Lock()
	defer a.mu.Unlock()
	state := a.state
	state.Messages = a.messages
	return state
}

func (a *Agent) Subscribe(listener *Listener) func() {
	a.mu.Lock()
	if _, exists := a.listeners[listener]; !exists {
		a.nextListenerID++
		a.listeners[listener] = a.nextListenerID
	}
	a.mu.Unlock()
	return func() { a.mu.Lock(); delete(a.listeners, listener); a.mu.Unlock() }
}

const busyPrompt = "Agent is already processing a prompt. Wait for completion."

// Prompt accepts text, message values/references, native slices or a MessageList.
// A MessageList preserves live prompt membership during initial event delivery;
// native slice inputs copy membership. Both retain their message objects.
// Images accompany text input. Their list membership is copied, while the
// supplied block objects remain shared with events, history and requests.
// A nil image argument is an explicitly present null entry.
// It blocks until the run and its listeners settle. Admission errors are
// returned directly; run failures become Pi's assistant failure lifecycle.
func (a *Agent) Prompt(ctx context.Context, input any, images ...*ai.ContentBlock) error {
	a.mu.Lock()
	if a.active != nil {
		a.mu.Unlock()
		return errors.New(busyPrompt)
	}
	now := a.options.Config.now
	a.mu.Unlock()
	var messages *MessageList
	switch input := input.(type) {
	case string:
		content := make([]*ai.ContentBlock, 1, len(images)+1)
		content[0] = &ai.ContentBlock{Type: "text", Text: input}
		for _, image := range images {
			if image == nil {
				image = ai.NullContentBlock()
			}
			content = append(content, image)
		}
		messages = NewList(&ai.Message{Role: "user", Content: ai.BlockReferences(content...), Timestamp: now()})
	case ai.Message:
		messages = NewList(&input)
	case *ai.Message:
		messages = NewList(input)
	case []ai.Message:
		messages = NewList(MessagePointers(input)...)
	case []*ai.Message:
		messages = NewList(input...)
	case *MessageList:
		messages = input
	default:
		return fmt.Errorf("engine: unsupported prompt input %T", input)
	}
	a.mu.Lock()
	if a.active != nil {
		a.mu.Unlock()
		return errors.New(busyPrompt)
	}
	active, current, config, stream := a.beginRun(ctx)
	a.mu.Unlock()
	return a.run(active, current, config, stream, messages)
}

// beginRun is called with mu held. No user callbacks run during admission.
func (a *Agent) beginRun(parent context.Context) (*activeRun, Context, Config, StreamFn) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(parent))
	if parent.Err() != nil {
		cancel()
	}
	active := &activeRun{ctx: ctx, stopParent: context.AfterFunc(parent, cancel)}
	a.active = active
	a.state.IsStreaming, a.state.StreamingMessage, a.state.ErrorMessage = true, nil, nil
	var current Context
	active.snapshotFailure = catchFailure(func() error {
		current = Context{Messages: a.messages.Clone(), Tools: a.state.Tools.Clone()}
		return nil
	})
	config := a.options.Config
	config.Model = a.state.Model
	config.setThinkingLevel(a.state.ThinkingLevel)
	config.Options = make(map[string]any, len(a.options.Options)+1)
	for key, value := range a.options.Options {
		config.Options[key] = value
	}
	config.Options["transport"] = "auto"
	// The wrapper owns no steering or follow-up queue: Pi's wrapper replaced
	// these with its own (here always empty) queues.
	config.GetSteeringMessages, config.GetFollowUpMessages = nil, nil
	config.PrepareNextTurn = nil
	if prepare := a.options.PrepareNextTurnWithContext; prepare != nil {
		config.PrepareNextTurn = func(turn *Turn) (*TurnUpdate, error) { return prepare(active.ctx, turn) }
	}
	return active, current, config, a.options.StreamFn
}

func (a *Agent) run(active *activeRun, current Context, config Config, stream StreamFn, prompts *MessageList) (err error) {
	defer func() {
		active.stopParent()
		a.mu.Lock()
		a.state.IsStreaming, a.state.StreamingMessage = false, nil
		a.state.PendingToolCalls = &ToolCallSet{}
		a.active = nil
		a.mu.Unlock()
	}()
	// Pi does not abort a successfully settled signal. Detach the parent
	// registration at settlement without cancelling a signal retained by a
	// subscriber. This also avoids retaining every run in a long-lived parent.
	err = catchFailure(func() error {
		if active.snapshotFailure != nil {
			return active.snapshotFailure
		}
		_, err := Run(active.ctx, prompts, current, config, a.processEvent, stream)
		return err
	})
	if err == nil {
		return nil
	}
	return a.handleFailure(active, err, config.now())
}

func catchFailure(fn func() error) (err error) {
	defer func() {
		if value := recover(); value != nil {
			err = failureError(value)
		}
	}()
	return fn()
}

func (a *Agent) handleFailure(active *activeRun, failure error, timestamp int64) error {
	a.mu.Lock()
	modelRaw := a.state.Model
	a.mu.Unlock()
	modelRaw = bytes.TrimSpace(modelRaw)
	if len(modelRaw) == 0 || bytes.Equal(modelRaw, []byte("null")) {
		return jsonjs.PropertyReadError(len(modelRaw) != 0, "this._state.model.api")
	}
	// Property reads on JSON primitives return undefined. Object properties
	// retain their raw values, including null and malformed identity fields.
	var model map[string]json.RawMessage
	if modelRaw[0] == '{' {
		if err := json.Unmarshal(modelRaw, &model); err != nil {
			return err
		}
	} else {
		var primitive any
		if err := json.Unmarshal(modelRaw, &primitive); err != nil {
			return err
		}
	}
	stopReason := "error"
	if active.ctx.Err() != nil {
		stopReason = "aborted"
	}
	fields := map[string]any{"role": "assistant", "content": ai.BlockContent(ai.ContentBlock{Type: "text", Text: ""}),
		"usage": &ai.Usage{}, "stopReason": stopReason, "timestamp": timestamp, "errorMessage": json.RawMessage(jsonjs.QuoteString(failure.Error()))}
	for field, property := range map[string]string{"api": "api", "provider": "provider", "model": "id"} {
		if value, present := model[property]; present {
			fields[field] = value
		}
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	message := &ai.Message{}
	if err := json.Unmarshal(raw, message); err != nil {
		return err
	}
	// Assign the shared object after decoding identity fields: constructing a
	// failure must neither clone nor serialize usage retained by another caller.
	message.Usage = failureUsage
	for _, event := range []Event{{Type: "message_start", Message: message}, {Type: "message_end", Message: message},
		{Type: "turn_end", Message: message, ToolResults: NewList[*ai.Message]()}} {
		if err := catchFailure(func() error { return a.processEvent(event) }); err != nil {
			return err
		}
	}
	return catchFailure(func() error {
		return a.processEvent(Event{Type: "agent_end", Messages: NewList(message)})
	})
}

func (a *Agent) processEvent(event Event) error {
	a.mu.Lock()
	switch event.Type {
	case "message_start", "message_update":
		a.state.StreamingMessage = event.Message
	case "message_end":
		a.state.StreamingMessage = nil
		a.messages.Append(event.Message)
	case "tool_execution_start":
		a.state.PendingToolCalls = a.state.PendingToolCalls.with(event.ToolCallID)
	case "tool_execution_end":
		a.state.PendingToolCalls = a.state.PendingToolCalls.without(event.ToolCallID)
	case "turn_end":
		if event.Message.Role == "assistant" && event.Message.ErrorMessage != nil && *event.Message.ErrorMessage != "" {
			text := *event.Message.ErrorMessage
			a.state.ErrorMessage = &text
		} else if event.Message.Role == "assistant" && event.Message.StopReason != "error" {
			// A failed turn requested again (TurnRetry) has recovered. In Pi
			// an errored turn is always the last, so this never fires there.
			a.state.ErrorMessage = nil
		}
	case "agent_end":
		a.state.StreamingMessage = nil
	}
	active := a.active
	a.mu.Unlock()
	if active == nil {
		return errors.New("Agent listener invoked outside active run")
	}
	// Iterate the live set in insertion order. A listener removed before its
	// turn is skipped; one added by an earlier listener sees the same event.
	var last uint64
	for {
		a.mu.Lock()
		var next *Listener
		var id uint64
		for listener, candidate := range a.listeners {
			if candidate > last && (next == nil || candidate < id) {
				next, id = listener, candidate
			}
		}
		a.mu.Unlock()
		if next == nil {
			return nil
		}
		if err := next.Handle(active.ctx, event); err != nil {
			return err
		}
		last = id
	}
}
