package agentcore

import "context"

// promptStream runs one prompt like Prompt and streams it to sink.
func promptStream(a *Agent, ctx context.Context, userInput string, sink StreamSink) (RunResult, error) {
	return a.RunNative(ctx, NativeRun{Input: []Message{{Role: RoleUser, Content: userInput, Directive: true}}, Task: userInput, Sink: sink})
}
