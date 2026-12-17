# ask

**Extension.** Ejectable — the loop never names it. Without it the agent can
only guess when it needs a human decision; with it the agent asks a structured
question and the run parks until the answer arrives.

## Model Experience

The legacy Go driver uses the dangling-call workflow below. The native engine
uses the Go argument preparer, which trims and bounds fields while retaining
valid UTF-8 at byte limits. The native engine emits an immutable waiting tool result; the host parks the run using
the settled effect receipt. A human answer is a new native user message on
resume, rather than a replacement of that result. The physical effect ID keeps
questions distinct even when a provider reuses a tool-call ID. An unanswered
resume makes no model request; the host's recorded message events keep an
answer from being delivered twice.

### A question parks the run

The model calls `ask` with a prompt, optional labeled options, and a `multi`
flag. A valid call returns `ErrParked`: the engine records a waiting tool
result, the run ends with `RunResult.Parked` and the question, and the host
settles the run as `waiting`.

#### Token effect

**Zero** while parked — no model call runs until the human answers.

#### KV cache effect

**Append-only.** The answer lands as a new user message on resume.

### The answer is the next user message

The host resumes the native checkpoint with the human's reply as a new user
message; the waiting tool result stays as it was recorded.

## What it cannot do

- **Ask on unattended runs.** The host advertises it only on chat-triggered
  runs; a scheduled, webhook, delegate, or manual run never sees the tool.
- **Ask twice in one call.** One question per call; a second question is a
  second call.
- **Block the process.** Parking ends the run — nothing waits in memory, so a
  restart while parked loses nothing: the question is in the checkpoint and the
  host delivers the answer when it arrives.
