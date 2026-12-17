package ai

import (
	"context"
	"encoding/json"
	"errors"
)

// Tests drive the native transports directly; production reaches them through
// NativeClient and the simple-mode entry points.

func testStreamAnthropic(ctx context.Context, rawModel json.RawMessage, transcript TranscriptContext, options AnthropicStreamOptions) *AssistantMessageEventStream {
	return streamAnthropic(ctx, rawModel, transcript, options, nil)
}

func testStreamCodexResponses(ctx context.Context, rawModel json.RawMessage, transcript TranscriptContext, options CodexResponsesStreamOptions) *AssistantMessageEventStream {
	return streamCodexResponses(ctx, rawModel, transcript, options, false)
}

func testStreamCodexResponsesSSE(ctx context.Context, rawModel json.RawMessage, transcript TranscriptContext, options CodexResponsesStreamOptions) *AssistantMessageEventStream {
	return streamCodexResponses(ctx, rawModel, transcript, options, true)
}

func testBuildOpenAICompletionsSimpleOptions(rawModel json.RawMessage, transcript TranscriptContext, rawOptions json.RawMessage) (json.RawMessage, error) {
	return buildOpenAISimpleOptions(rawModel, transcript, rawOptions, true)
}

func testBuildOpenAIResponsesSimpleOptions(rawModel json.RawMessage, transcript TranscriptContext, rawOptions json.RawMessage) (json.RawMessage, error) {
	return buildOpenAISimpleOptions(rawModel, transcript, rawOptions, false)
}

func testSupportedThinkingLevels(rawModel json.RawMessage) ([]string, error) {
	var model completionsModel
	if err := json.Unmarshal(rawModel, &model); err != nil {
		return nil, err
	}
	return supportedThinkingLevels(model), nil
}

// testResolveSamplingParams applies model defaults, effective-thinking-level
// defaults, then request overrides. A nil result means no sampling object.
func testResolveSamplingParams(rawModel json.RawMessage, thinkingLevel string, requestParams json.RawMessage) (json.RawMessage, error) {
	var model completionsModel
	if err := json.Unmarshal(rawModel, &model); err != nil {
		return nil, err
	}
	if len(requestParams) > 0 && !json.Valid(requestParams) {
		return nil, errors.New("invalid sampling parameters JSON")
	}
	params := resolveSamplingParams(model, thinkingLevel, requestParams)
	if params == nil {
		return nil, nil
	}
	return json.Marshal(params)
}
