// Package ai owns provider transports, native transcripts, stream events,
// OAuth/account pools and model catalogs. The native engine consumes its
// AssistantMessageEventStream and lossless Message types directly.
//
// The native providers include Codex Responses, Antigravity, Gemini-compatible
// Completions and Claude Code/Anthropic Messages. Provider-neutral client
// contracts and retry/error classification live in
// core/ai/protocol, below both this package and agentcore. Neither ai nor protocol
// imports the agent runtime.
//
// NativeProvider dispatches native transports; FallbackProvider composes them
// with bounded retries and ordered fallback under the same StreamFn contract.
// Durable hosts bind selection and usage callbacks through FallbackProvider.Run;
// retry/fallback never replays a request after visible content has escaped.
//
// NewNativeClient binds a host ClientSpec (vendor, credential, endpoint) to
// these native transports. New lists a provider row's live models (ListModels)
// with the same vendor endpoints and credentials; it runs nothing.
//
// Conversation-scoped provider state can cache endpoint capabilities or
// account-specific transport state. It is an optimization, not durable agent
// history; an empty cache must remain correct, and account rotation selectively
// clears account-scoped records.
package ai
