# agentcore

Native runs support the [safe producer observer](../telemetry/SAFE.md) attached
to the execution context. Host-approved model bindings belong to AI candidates;
`NativeRun.SafeToolLabels` binds public tool IDs. Main, compaction, advisor,
memory and child calls preserve their categories. Detached child/deferred
memory work uses independent safe execution IDs with known or explicitly
unknown/coalesced origins. Parent usage is comparison-only reconciliation,
never added again to child/attempt totals. Custom aggregate-only callbacks have
unavailable physical-attempt coverage.

The server uses the native Go engine by default. Execution lives in
[`engine/`](engine/), provider transcripts and transports in [`ai`](../ai/),
and recording in [`telemetry`](../telemetry/). Application composition,
credentials and persistence adapters stay in the consuming application.

The supported completion scope is Codex, Antigravity, Gemini and Claude Code.
TypeScript source, worker transport, fixture generators and Bun build tooling
have been removed. Go tests consume recorded JSON fixtures; the Pi license
remains in [`engine/LICENSE.pi`](engine/LICENSE.pi).

The root owns host composition, governed tool dispatch and plugins. All run
entry points execute the native engine. Provider contracts live in
`core/ai/protocol` so the facade can depend on the engine without an import cycle.
Package boundaries follow ownership and dependency direction; no additional
interface hierarchy is needed.


## Run entry points

Every run executes the native engine. `RunNative` takes an opaque prior
checkpoint (`NativeRun.State`) and newly authored user/system input, composes
the plugins and governed tools around `engine.Agent`, and returns the next
checkpoint in `RunResult.NativeState`; `Prompt` is a one-shot convenience over
it. The host stores the checkpoint with its answer: 2ai keeps no session log of
its own. Display `Messages` are output only, and hold only the messages the run
added (on a fresh run, its system prompt too); `Restored` counts the stored
messages before them.

Soot composes with `Build` (through [`compose/preset`](../../compose/preset/))
and runs both conversations and case work with `RunNative`. Its provider factory
builds `ai.NativeClient` candidates under `ai.FallbackProvider`. Native
retry/fallback lives there: the runtime binds model selection and accounting to
its callbacks, and an `ai.FallbackLadder` (`NativeRun.Fallback`, or one private
to the run resumed on the checkpoint's model) brings a run that fell back
returning to the primary once it recovers. `ai.NativeProvider` owns native
transport dispatch, and `engine.StreamFn` aliases the shared `ai.StreamFn`
contract. Native child runs go through `subagent.Plugin.RunFork`; ephemeral
subagents continue corrections from `NativeState`, preserving their original
transcript.

A resumed run reads the stored transcript in place, so its cost follows the
messages it sends and adds, not the length of the thread. `NativeRun.State` is
validated in one pass (JSON and every tool batch) and split into each message's
stored bytes; a message in the shape 2ai writes is read without being decoded,
and the engine holds a role-only stand-in for it. The next `NativeState` carries
every stored message back as its exact stored bytes, and encodes only the
messages the run settled. A summary records a digest of its prefix's stored
bytes (`prefix_raw_digest`) beside the semantic `prefix_digest`; a summary
without one, as older checkpoints hold, is matched by the semantic digest and
gains the raw one. What still reads the whole transcript: a request view that is
not compacted (the provider is sent all of it), a `TransformContext` hook, and
a message observer at `PhaseRestore`, which projects every stored message.

Shared native compaction and transcript-checkpoint utilities live in
[`host/`](host/); application persistence and credentials remain in the consumer.
The same package owns host-input conversion and display projections. Native
request observers receive the final transformed provider view; successful
compaction emits a rebase before the request observation, and settled messages
emit append observations. This keeps advisor and other existing `RunObserver`
plugins informed without giving them control over native history. Integration
tests exercise memory, todo, advisor and compaction through the native engine.

Native compaction has three steps, cheapest first, all over the request view;
the authoritative transcript is never rewritten.

1. **Tool-result clearing** (`CompactionSettings.ClearToolResults`, on by
   default). Old tool results become a one-line placeholder that names the
   call and, when the archive saved the result, its `read_spill` locator.
   The five most recent results, errors' first 300 bytes and `read_skill`
   results are kept. The boundary is persisted in `NativeState`, so every
   later request repeats the same bytes and the prompt cache still reads the
   prefix. It moves only when that saves at least `ClearAtLeast`, and only
   once the request is past `Trigger` or the cache has gone cold.
2. **Summary**, when the cleared view still exceeds the budget.
3. **Preview** of a single result still too large for the window.

A native summary is a structured handoff: goal, the user's messages,
decisions, work done, identifiers, errors, pending work, current state and next
step. The summarizer reads the compacted prefix as bounded role-labelled text
without thinking signatures, usage records or image bytes, and a later
compaction extends the earlier handoff instead of rereading it, copying the
user's corrections forward word for word. The current task stays pinned after
the summary. The summary is followed by a capped reattachment (at most 8192
tokens, and an eighth of the budget): an extension implementing
`CompactionReattacher` restores what it needs (the todo plugin reattaches a
plan the summary folded away), and skills loaded with `read_skill` are
reattached by default.
`CompactionSettings.Instructions` adds a host or user focus.
`Config.CompactionProvider` (or `CompactionPlugin.Provider`) sends standalone
summaries to a cheaper `ai.FallbackProvider` than the run's own.
`NativeRun.Compact` is `/compact`: it summarizes the history now, with its
`Instructions` as the focus, and fails when nothing could be compacted.
`NativeRun.Checkpoint` receives the resumable `NativeState` after every settled
turn; an error or a cancellation still returns the last resumable state in
`RunResult.NativeState`. The wrap-up turn after a budget stop keeps its tools
in the request and sends `tool_choice` none, so the cached prefix survives.
The summary is asked for as one more turn of the live conversation, so the
call reads the run's prompt cache; it falls back to the standalone call when
the reply is not a summary, and a run with a forced tool choice or an output
schema always uses the standalone call. A compaction model serves the
standalone call only.
`CompactionSettings.StandaloneSummary` turns the shared call off.
`Hooks.BeforeCompact` can defer a summary with `Skip`. After three consecutive
failed summaries the run stops asking until a provider overflow forces one.
`RunResult.Compactions` reports each compaction's trigger, mode, token counts
and usage.

Native context summary progress reports each chunk's settlement, including a
failed chunk. It does not claim that the entire compaction succeeded or that the
next model request is ready. Chunk and model-request spans have individual
timings in `core/telemetry/export.Batch.SpanTimings`. Async subagent display progress
uses the run-owned observer in `background.go`, fenced on native run teardown.

The existing kernel is one flat package. The native Go replacement lives in
[`engine/`](engine/); the other subdirectories are ejectable
[`feature/plugins/`](../../feature/plugins/) and black-box [`test/integration/`](../../test/integration/) tests.
The existing root package has a hard dependency rule in both directions:

> **Composition names no plugin and imports only shared runtime modules.**
> Provider contracts live in `core/ai/protocol`, below the agent facade; the native
> loop lives in `engine`, and reusable host policy lives in `host`. Delete every package under `feature/plugins/` and this package still
> compiles, still runs, and still passes its tests — it just does less.

These boundaries are tested: [`boundary_test.go`](boundary_test.go) reads
the package's own imports and fails on a plugin or application import. That is what makes the kernel publishable on its own and
what makes [`feature/plugins/README.md`](../../feature/plugins/README.md)'s ejectability claim true.

Everything structural on this page is enforced the same way, because a rule that
only this file knows is a rule that drifts:

| test | holds |
|---|---|
| `TestKernelNamesNoPlugin` | no `feature/plugins/` import from the root package |
| `TestKernelRuntimeDependencies` | only AI, engine, host, telemetry and shared JSON dependencies |
| `TestKernelTreeHoldsOnlyDeclaredBoundaries` | only the declared `engine/` and `host/` boundaries sit below the root |
| `TestNativeEngineNamesNoHost` | the native engine directly imports only AI/telemetry modules, the shared JSON value codec, and libraries; it cannot launch a subprocess or import host policy |
| `TestEveryKernelFileJustifiesItself` | every root `.go` file has a row below |
| `TestPluginsDoNotNameEachOther` | no plugin imports a sibling |
| `TestEveryPluginDocumentsItself` | every plugin folder has a `README.md` |

The API-side version of this page — the boundary rules, the three kinds of
contribution, and the layer map — is [`doc.go`](doc.go), so a reader who arrives
through `go doc` gets it too.

## Why the root is flat

The obvious tidy-up — `core/agentcore/session/`, `core/agentcore/context/`,
`core/agentcore/tools/` — is the wrong move here, because these files are not
independent concerns that happen to sit together. They are one machine:
the loop reads the limits, dispatches the extensions, brackets the compaction
and gates every tool call, all through unexported fields
of one `Agent`. Splitting them into packages would either export that machinery
(making it everyone's to break) or produce packages that can only be imported in
one order — folders pretending to be boundaries.

Flat is not the same as unordered, though, and the distinction is where this
package earns the choice. The layering is real — composition sits above the
contracts, the contracts above the loop, the loop above the run state — it is just
carried by *file* rather than by folder, and by a rule about which direction
job: `tooldispatch.go` is the trust boundary, the engine runs one turn against the
model, `compose.go` is how an agent gets built. A file earns a split only when
it starts needing "and" to describe a *boundary*, not a subject — the loop's
own retry and schema validation live inside the files that
use them rather than beside them. [`doc.go`](doc.go) lists the layers in order.

The real boundary is `feature/plugins/`, and it is enforced above. So the organizing
question for the root is not "which folder?" but:

> **Why is this file in the kernel and not a plugin?**

There are exactly four answers, and every file below gives one. A file that
cannot give one belongs in a plugin, or belongs nowhere.

| answer | means |
|---|---|
| **loop** | the loop calls it directly on every run; there is no composition in which it is absent |
| **contract** | a type the loop dispatches over, so a plugin outside this repo can implement it |
| **state** | it reads or writes run state the checkpoint carries, and only the loop may |
| **seam default** | the built-in behind a replaceable seam, so an agent composed with nothing still works |

## The files

### Composition — how an agent gets built

| file | why core |
|---|---|
| [`doc.go`](doc.go) | **contract** — the package doc: the two boundary rules, the three kinds of plugin contribution, and the layer map below rendered where `go doc` can see it. No code. |
| [`provider.go`](provider.go) | **contract** — the message vocabulary (`Message`, `ToolCall`, `ToolSchema`, `Usage`, text/image `ContentPart`s), aliased from `core/ai/protocol` so tools, hooks and scripted tests name one set of types. Runs go through `Config.NativeProvider`; `LLMProvider` stays only as the shape `FauxProvider` scripts. |
| [`plugin.go`](plugin.go) | **loop** — `Plugin`, `Registry`, `Priority`. The composition surface itself: seam setters (one owner each) and additive contributions; a duplicate plugin name or a second claim on a seam is a composition error. |
| [`compose.go`](compose.go) | **loop** — `Build`, `ConfigPlugin`, `ApplyConfig`, and `Limits`/`DefaultLimits`: the run's bounds are chosen at composition, read every turn, and published to extensions through `RunInfo`. There is no composition in which a run is unbounded. |
| [`agent.go`](agent.go) | **loop** — the configured runtime instance (capability-bearing fields unexported on purpose, see `fork.go`), and `Fork` for a narrowed child. |
| [`definition.go`](definition.go) | **contract** — `AgentDefinition` (its `ResponseFormatting` chooses the prompt's formatting section), `Skill` with its preloaded body, and the always-loaded byte cap that keeps the system prompt bounded. |
| [`seams.go`](seams.go) | **seam default** — `ConfigPlugin`, `ModelPlugin`, `DefinitionPlugin`, `PolicyPlugin`, `ToolsPlugin`, `HooksPlugin`, `BudgetPlugin`, `CompactionPlugin`, `SteeringPlugin`. Core adapters that claim seams during `Build(...)` without needing fake wrapper packages under `plugins/`. |

### The loop and its extension points

| file | why core |
|---|---|
| `run_policy.go` | Shared native-run ceiling messages and bookkeeping classification. |
| [`tooldispatch.go`](tooldispatch.go) | **loop** — one tool call end to end: lookup → prepare → validate → gate → execute → bound → trace. The trust boundary, applied in exactly one place so it is unskippable rather than usually-called. Also stamps the provider-assigned tool-call id on the call's context. |
| [`result.go`](result.go) | **contract** — `RunResult`, `StreamEvent` and the event vocabulary. The loop's output side, which consumers render and plugins observe. (`ToolTrace` sits with the code that fills it, in `tooldispatch.go`.) |
| [`background.go`](background.go) | **contract** — run-owned background launcher and progress observer shared by independent plugins, plus the job handle a scheduler binds to a job's context (`PublishJobOutput` for live output, `HandleJobMessages` for the job tool's op `send`, `BackgroundValues` for wrappers); no scheduler or task policy in core. |
| [`extension.go`](extension.go) | **contract** — every extension point (`ToolInterceptor`, `StepInterceptor`, `StopInterceptor`, `RunObserver`, `ToolContributor`, …) and the `extensionSet` the loop dispatches through. The file that forbids naming a plugin. |
| [`run_lifecycle.go`](run_lifecycle.go) | **contract + dispatch** — optional settled-boundary controls, host command handlers and finalization before native checkpoints; no capability-specific state. |
| [`hooks.go`](hooks.go) | **contract** — the lifecycle hook types and their dispatch, including the `BeforeToolCall` shape the permission gate is built from. |
| [`tool.go`](tool.go) | **contract** — `Tool`, optional additive `RichTool`, `ToolSet`, `ArgPreparer`, and the loop's own byte bounding. Ordinary text stays compatible while image parts can cross the neutral provider seam. |
| [`toolbridge.go`](toolbridge.go) | **contract + loop** — the run-owned `ToolInvoker` capability for tools (a script runner) that need to call another registered tool. Nested calls re-enter the single dispatch trust boundary (schema, policy, credentials, hooks, bounds, tracing), share the run's atomic execution budget, reject recursion, and persist as audit metadata without inventing provider-authored tool messages. Directly constructing a tool never grants this capability. |
| [`tool_host.go`](tool_host.go) | **host adapter** — exposes a composed Agent's tools to the native Go engine through the existing dispatch boundary. Owns extension resources and the busy slot, supplies native tool definitions/results, and shares the execution budget with nested calls. |
| `native_run.go` | Composed plugins and consumer checkpoints over the native engine; AI-owned retry/fallback. |
| `native_compaction_policy.go` | **loop** — one run's compaction policy: budget and clearing rules, extension archive/reattach seams, the standalone and shared-request summarizers, and the `BeforeCompact` gate. |
| `native_request.go` | **loop** — what one native request carries: recalled memory, the system message, engine tools, the provider view and payload controls, and the read-only `BeforeProviderRequest` projection. |
| `native_events.go` | **loop** — engine events turned into the run's audit: tool traces in invocation order, a live viewer's tool notes, a turn's tool outcomes and bookkeeping test. |
| `native_checkpoint.go` | **run state** — the opaque checkpoint's shape and its byte-preserving read and write: stored messages keep their bytes, so a run's cost follows what it adds. |
| `turn_retry.go` | **loop** — requests a turn again when its stream broke after output was committed (past where AI retry stops), only while no tool ran and no answer text was shown, within the run's retry budget. A long reasoning turn would otherwise lose the whole run to one dropped connection. |
| `tool_defer.go` | Host half of `ToolDeferrer`: withheld tools stay registered and gated but undeclared; between turns the ones an extension activated are appended to the live engine tool list. Also holds the engine-tool builder shared by the first declaration and later ones. No capability-specific state. |
| `native_lifecycle.go` | Native-loop host boundary for composed prompt, step, batch, stop, and ceiling policies. Calls extension contracts while the engine owns scheduling and native history. |
| [`image.go`](image.go) | **loop** — the central rich-image trust boundary: decode validation, MIME correction, pixel/input limits, provider-portable resize/recompression, aggregate byte budgeting, and coordinate mapping. Keeping it beside tool dispatch gives every rich tool identical laptop/server behavior without trusting each implementation to normalize correctly. |
| [`permission.go`](permission.go) | **contract + seam default** — `Policy`, `Decision`, and `DenyAll`. Default-deny is the kernel's, so a composition that forgets governance is not ungoverned. |
| [`prompt.go`](prompt.go) | **loop** — system-prompt assembly and recall dedup (native runs carry recall as a transcript message so the system prompt stays a stable cache prefix). |
| [`skill_tool.go`](skill_tool.go) | **loop** — the `read_skill` built-in, registered by the loop whenever a definition carries skills. Progressive disclosure is part of the prompt, not an add-on. |
| [`schema.go`](schema.go) | **loop** — compiles `OutputSchema` at composition time and validates final text locally, so providers that ignore structured-output hints cannot silently violate the result contract. |

### Run state — carried by the checkpoint

| file | why core |
|---|---|
| [`goal_revision.go`](goal_revision.go) | **contract + state seam** — a consumer-authored completion-condition change and its context-scoped commit boundary. Native tools commit before the plugin publishes the condition; goal policy, validation, and the revision tool stay in `plugins/goal`. |
| [`compaction.go`](compaction.go) | **seam default** — `CompactionSettings` (kept tail, focus, shared prompt cache, tool-result clearing), the budget and the `CompactionReattacher` contract with its default skill reattachment. The budget is `min(model window − output headroom, configured ceiling)`, re-derived per request from the answering candidate: a fallback chain routinely mixes models whose windows differ by 30x. The kernel knows no model's window — the candidate carries it. The mechanics (clearing, summary, preview, persisted boundaries) live in [`host/`](host/). |
| [`fork.go`](fork.go) | **loop** — everything that crosses an agent boundary: building a child from a parent's *unexported* fields (a delegation plugin cannot do this from outside without those fields becoming exported, which is exactly how a child ends up out-scoping its parent) and delegation depth (a spawn plugin's recursion cap is only enforceable if the depth survives the hop). Depth rides ctx — the only thread that survives the hop. |

### Host capabilities — injected, never reached for

| file | why core |
|---|---|
| [`env.go`](env.go) | **execution contract** — host-owned tool infrastructure: `Env`, the `Sandbox`, optional `ProcessSandbox` (interactive processes such as LSP) and `HostPathSandbox` (a backend whose processes see mounts at their host path) capabilities, and `CredentialResolver`. These are not agent plugins. The host binds sandbox backends to tools; the executor resolves credentials after gating. `Env.Sandbox` is diagnostic metadata, not an isolation switch. |
| [`memory.go`](memory.go) | **contract** — `MemoryEntry`, `MemoryStore`, `Embedder`: cross-run recall as a seam the consumer backs. A nil store is valid; ranking degrades to keyword recall rather than failing. |
| [`faux.go`](faux.go) | **seam default** — `FauxProvider`, the scripted provider that makes the loop testable with no network and no key. |

## Tests in the root

Root tests exercise **loop-owned** behaviour, not plugin policy. Two that look
like plugin tests and are not, because the state is the kernel's:

- `budget_test.go` — the graceful-stop protocol (one wrap-up turn with `tool_choice` none,
  then `budget_exhausted`) is the loop's; `BudgetPlugin` in `seams.go`
  only supplies the ceiling.
- `compaction_test.go` — the goal's survival through compaction is the
  loop's;
  [`feature/plugins/goal`](../../feature/plugins/goal/) owns the completion protocol and is tested
  there.

Black-box tests that import plugins now live in [`test/integration/`](../../test/integration/).
They prove capabilities against the real public loop without mixing consumer
composition into the kernel's package-private test suite. A plugin-policy test
still belongs next to the plugin itself.

### Shared telemetry and native extensions

Supply `NativeRun.Telemetry` or carry an explicit parent with
`telemetry.WithContext`. `core/telemetry/export` delivers completed span batches;
the host turns their `agentray.ai.attempt` events into its own trace records. Model
pricing is in `ai`. The former `observe` plugin, `WrapProvider` and raw provider
response hook are removed. Native checkpoint validation replaces the old
typed-journal invariant observer.

Go plugins use `ExtensionFactory.BeginRun` around the engine's hooks.
Todo keeps its plan in its per-run tool and checkpoint; memory contributes
explicit `memory_recall`. Pi's TypeScript `ExtensionAPI`
loader belongs to its coding-agent application, not to the ported agent engine.
