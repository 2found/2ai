# Changelog

## 0.5.7 — 2026-12-22

Baseline: v0.5.6. Additive API (`ModelPrice.LongContext`, `LongContextPrice`); two behavior changes: a later model version is never priced by its family's entry, and an OpenAI Completions response whose tool-call arguments never closed ends as `length`.

- **List prices are current, and a new version is never priced as an old one.** `DefaultPricing` had no GPT-5 or GPT-6 and nothing past Gemini 2.5, so those runs were unpriced. Claude 5.5 and 5.6 matched the `claude-opus-5` and `claude-sonnet-5` prefixes and were billed at the older, higher rates: a cached token of Opus 5.6 counted 2.5 times its price, one of Sonnet 5.6 three times. The table now follows the price pages of OpenAI, Anthropic, Google and DeepSeek as of 2026-12-22, cache-read rates included (GPT-4o and GPT-4.1 cached input was under-counted). A family key still prices dated and suffixed variants, but an unlisted later version (`claude-opus-5-7`) is unpriced rather than wrong.
- **A request past a model's long-context threshold is priced at the rate it bills.** `ModelPrice.LongContext` holds that rate and the native client applies it per request: GPT-5.4 and later above 272k input, Gemini 3 and 3.1 Pro above 200k, Claude Haiku 5.5 above 100k (five times its price). `Pricing.Cost` takes a usage that may sum many requests, so it stays at the base rates.
- **Model tables follow the 2026-12-22 catalog.** GLM-5.4 and MiniMax M4 have their 1M windows and effort levels, a Codex login serves GPT-6.2 Sol with 500k instead of 272k, Nemotron 3.5 Super VL is summarized before 262k, and Gemini Neon and Helium take `xhigh`. `go run ./test/modelcatalog` now compares list prices too.

- **A tool call whose arguments were cut is never run with repaired arguments.** At the end of a Completions stream, `jscompat.ParseStreamingJSON` repairs arguments that never closed by keeping only the keys written before the cut. When the provider or a gateway in front of it still reported `tool_calls` or `stop`, the loop ran that call. Models write required keys first, so the call arrived with only those keys and failed on the rest. Live on 2026-12-20, a Soot librarian on a deepseek fallback had `data-pool_write` answer "pool is required" nine times (only `action` and `request_id` arrived), and `task update` answered "not found" for a task that exists. Such a response now ends as `length`, with `rawStopReason` kept. The loop runs none of its calls and tells the model to send them again with complete arguments (`executeBatch`, as for a real `length`). The repaired arguments and every stream event are unchanged. Pi runs the repaired call; the `incomplete repaired tool json` oracle case now records this one divergence. The Anthropic and Responses streams still use Pi's behavior.

## 0.5.6 — 2026-12-20

Baseline: v0.5.5. Additive API (`FallbackLadder.Skip`); one behavior change: a turn retried after its provider stopped answering starts on the next fallback rung.

- **A turn whose provider stopped answering is asked again on the next rung.** v0.5.4 cuts a stalled stream and the turn retry asks again, but a stream cut after its reasoning had begun is committed, so the fallback ladder could not move past it, and the retried turn started on the same rung. Live on 2026-12-19 a gateway over upstream accounts out of quota streamed a little reasoning then stalled: 59 of 106 turns on that model failed, and each failed support chat spent three idle deadlines (about 7 minutes) on the one rung while three fallbacks stood ready. The turn retry now calls `FallbackLadder.Skip` for a `provider_no_response` failure, so the retried turn, and later requests on a shared ladder, start on the next rung; the ladder's recovery probe returns to the primary after `RecoverAfter` or `RecoverAfterSuccesses` as before. A severed connection (`provider_transport`) keeps its rung, and the last rung has nowhere to go.

## 0.5.5 — 2026-12-19

Baseline: v0.5.4. Additive API (`osbox.Options.Cache`, `sandbox.WithReadLineCap`); one behavior change: a workspace with a separate home keeps its toolchain lookup caches (`xcrun_db`) in `<home>/.tmp` between calls; `TMPDIR` stays private to each call.

- **A sandboxed build no longer starts its toolchain cold on every call.** osbox gave each call a fresh private `TMPDIR`, and toolchains keep lookup caches there: on macOS every `cc`, `clang` or `make` went through a cold `xcrun` lookup (its `xcrun_db` lives in `TMPDIR`), so `make -B` of a two-file C project took 3.8 to 5.7 s per call in the sandbox (5 to 12 s under load) against 0.14 s on the host. A workspace with a separate home (`Options.Home`) now carries those lookup caches (files named `xcrun_db*`, regular, at most 1 MiB each) from one call to the next in `<home>/.tmp`: the same build takes one cold call, then 0.17 s. `TMPDIR` itself stays private to each call and is removed after it, so a build a timeout killed leaves no work folders behind and nothing counts toward a workspace quota. Both folders were already the call's to write, so no path is added to the sandbox; both are opened through an `os.Root`, so a link a command left in either is never followed on the host.
- **Workspaces can share a build cache.** `osbox.Options.Cache` names a cache folder per workspace, which a host may give several workspaces (the worktrees of one repository), so a build in one conversation starts warm in the next instead of compiling the standard library and every dependency again (`go test` of a small module: 6.7 s cold against 0.2 s cached). The folder is created, writable and bound at its own path, and is refused when it is `/` or holds the user's home; `GOCACHE`, `GOMODCACHE`, `npm_config_cache`, `npm_config_store_dir` (pnpm), `BUN_INSTALL_CACHE_DIR` and `PIP_CACHE_DIR` point into it unless the caller set them. Only caches built for concurrent users are named; a cargo target, a virtualenv, `node_modules` and `CARGO_HOME` (whose `bin/` would run everywhere) stay per workspace. Nil keeps every cache in the workspace's home, as before.
- **A read can stop at a line cap and outline the rest.** `sandbox.NewReadFileTool(sb, ws, sandbox.WithReadLineCap(n))` bounds a read that names no `limit` to `n` lines from its offset, as Claude Code's Read stops at 2000. Past the cap the result is marked `truncated: true`, says where to continue, and ends with an outline of the lines it did not show (each unindented line that starts a declaration, heading or key, by number, at most 60), so the next read can go straight to the right block. A coding run that read whole 12-41 KB source files pulled 1.3-1.8x the tool-result bytes of Claude Code on the same model. A read with `limit` is never capped; without the option nothing changes.

## 0.5.4 — 2026-12-19

Baseline: v0.5.3. Additive API; one behavior change for SSE keep-alives.

- **A streamed request whose provider does not answer is cut, retried once, then falls back.** Live on 2026-12-18 every failed support chat was the same shape on an OpenAI-compatible gateway (CLIProxyAPI, `streaming.keepalive-seconds: 15`): the first tokens arrived in 4 to 21 s, the upstream stalled, and the gateway kept the stream open with an SSE comment every 15 s, so the v0.5.2 idle watch, which counted any byte as life, never fired and each reader waited for the run's 10-minute cap. The same gateway holds its response headers until the upstream's first chunk, and the OpenAI, Anthropic, Codex and Pi transports bounded that header wait only by their 600 s request timeout. Every streamed request (OpenAI Completions and Responses, Azure, Anthropic, Codex SSE and WebSocket, Antigravity, Devin, Pi messages) now has one watch with two deadlines:
  - **first token**, `DefaultFirstTokenTimeout` (120 s): from sending the request to its first stream event, response headers included. A host overrides it per client with `ClientSpec.FirstTokenTimeout` or per call with `ai.WithFirstTokenTimeout(ctx, d)` (the context wins; a negative value turns it off).
  - **idle**, `DefaultStreamIdleTimeout` (120 s, unchanged): time without an event once the headers are in. An SSE comment (`: keepalive`) is no longer an event: it says the gateway is alive, not the provider. Data, `event:` lines and Anthropic `ping` events still reset the clock; a body that is not SSE (Devin) counts any byte.
  - A cut is classified `ai.FailureKindNoResponse` (`"provider_no_response"`, in `ai.failure_kind` / `error.type` and `FallbackAttempt.FailureKind`), so a host can tell "the provider did not answer" from a severed connection (`provider_transport`). The frozen safe-c4-v1 record reports it as `provider_transport`. It is transient: retried once on its rung (not the rung's whole budget, since each attempt costs a full deadline), then the next fallback rung. A turn cut after only reasoning is requested again by the turn retry, as before; text already shown is never replayed.
  - The Codex WebSocket transport bounds its connect and first event with the same deadline, and without an explicit `timeoutMs` its idle wait is `DefaultStreamIdleTimeout` instead of unbounded.
  - A buffered (non-streamed) completion is not watched: its headers arrive only once the model has finished.

## 0.5.3 — 2026-12-19

Baseline: v0.5.2. No breaking change.

- **Spend with no price is unknown, never free.** A native usage always carries a cost object, so a model with no known price (a gateway alias, a subscription vendor, an unlisted id) projected as a `$0` total and `CostUnpriced` stayed false: a host ledger counted millions of tokens as free (a week of live runs showed `cost_usd` 0 and no unpriced flag). `ai.ProjectMessageUsage(*Message)` is the accounting view of a message the host holds: tokens spent with no price observed and no cost reported are marked `CostUnpriced`. A producer that reports a cost keeps it, and a price observed at zero (a free model) stays priced. A native run's usage, compaction, memory consolidation and advisor calls account through it.
- **A Gemini key can connect.** A request to Gemini's OpenAI-compatible endpoint (`generativelanguage.googleapis.com`) carried `"store": false`, which Gemini rejects with HTTP 400 before it checks the key, so no Gemini key could ever authenticate. That host (and the `google` provider) is now a non-standard compat target: `store` is not sent, and the developer role is not either.
- **A host names the price of the models it serves.** `ClientSpec.Prices` (`Pricing`, model name to `ModelPrice`) prices a gateway's alias or a subscription's model exactly by the name the host asks for (no prefix match); it beats the vendor's list price, derives unset cache rates from the input rate, and a zero entry is a free model. A model with no entry keeps its list price when its vendor has one, else stays unpriced. The price is part of the candidate's model metadata, so a conversation checkpointed on a fallback candidate resumes once on the primary after a price changes, as after any model change.

## 0.5.2 — 2026-12-19

Baseline: v0.5.1. No API change.

- **A streamed response that goes silent is cut, so retry and fallback run.** A gateway that sent its `200` and then no bytes (every upstream account in cooldown behind an OpenAI-compatible proxy) held the request until the run's own 10-minute cap aborted it: `ResponseHeaderTimeout` ends when the headers arrive and the absolute client timeout equals a run, so the retry ladder and the fallbacks were never tried, and 8 of 20 support chats ended `run_timeout` with no answer. Every streamed provider body (OpenAI Completions and Responses, Azure, Anthropic, Codex SSE, Antigravity, Devin, Pi messages) is now read through one idle watch: a single read that waits `DefaultStreamIdleTimeout` (120 s) without a byte cancels the request with a transport timeout, the same class as a header timeout, so it is retried on its rung and then falls to the next rung. Any byte resets the clock (SSE comments, Anthropic `ping`, reasoning deltas), time spent in the consumer is not counted, and a buffered (non-streamed) completion is not watched. The existing replay rule is unchanged: a stream that already showed answer text is never requested again, and a turn cut after only reasoning or a half-written tool call goes through the turn retry (at most `MaxAttempts-1` a run).

## 0.5.1 — 2026-12-18

Baseline: v0.5.0. No API change.

- **A file tool never blocks on a named pipe or a device.** A model with a shell could `mkfifo x` in its workspace and then `read`, `edit` or `write` it; opening a FIFO for reading waits inside `openat` until something opens the other end, past any context or tool deadline, and that hung the host process. `hostFS` now opens every workspace file it reads through one helper (`O_NONBLOCK`, then `fstat` on the open handle, never on the path) and refuses any kind that is not a regular file or a directory with "`<path>` is not a regular file"; `ReadFile`, `ReadRange` and `ReadEach` use it. The sandbox substrate's read and write scripts test `[ -f ]` first, so a pipe there fails at once rather than at the exec timeout (a swap between test and open still waits only until that timeout). osbox reads the workspace's `.git` pointers the same non-blocking way, and a `.gitignore` that is a pipe counts as no rules, so grep and glob keep working.

## 0.5.0 — 2026-12-17

- **The last rung retries longer.** `RetryPolicy.LastRungAttempts` is the attempt budget of the last fallback candidate, where a failure ends the run; `DefaultRetryPolicy()` sets it to 8 (about half a minute of backoff) while other rungs keep 3 and escalate quickly. A host with one provider gets the longer budget, which previously gave up within about 2 s of a provider outage. A policy a host builds keeps its count unless it sets the field; `Normalized()` does not fill it.
- **A turn whose stream breaks after it started is requested again.** AI retry and fallback stop once an attempt's first output is committed, so a stream that broke later (a long reasoning turn losing its connection) ended the whole run. `agentcore` now requests such a turn again when the failure is curable (transport, protocol, decoding, a provider outage or throttle, or unclassified), the partial message holds no answer text, and the run's budget of `Retry.MaxAttempts-1` such retries is not spent; a progress note says so. No tool of that turn has run, so the retry has no side effect. The errored message stays in the transcript and provider conversion skips it, as before. The engine gains a `TurnRetry` decision for `FinishTurn`; a host that never returns it sees Pi's behavior unchanged.
- **MCP client and deferred tools.** `feature/mcp` is a streamable-HTTP MCP client (initialize with version negotiation and `Mcp-Session-Id`, paginated `tools/list`, `tools/call`, JSON or SSE responses, `notifications/tools/list_changed` marks the snapshot stale, a text cap with a visible marker, typed `*AuthError` for a 401/403, a host `TokenSource`); `feature/mcp/oauth` holds the pure OAuth 2.1 steps a host drives (RFC 9728 and 8414 discovery, PKCE S256, RFC 7591 registration, authorize URL, code and refresh exchange) and stores nothing. `feature/plugins/toolsearch` gives a group of tools one prompt line and a `tool_search` tool that loads matching schemas; `compose/mcptools` builds the groups from MCP servers.
- **New core extension point: `agentcore.ToolDeferrer`.** An extension may withhold contributed tools from the declared tool list (they stay registered and gated); the native run appends each tool the extension activates to the engine's tool list between turns, so the transcript only grows. `core/agentcore/tool_defer.go` is the host half. No change for a host that installs no deferrer.
- **Removed code nothing used.** The `ai.Models` registry, publisher and store, `ProviderModelCatalog`, `NewModelProvider`, `ResolveProviderAuth` and the credential store, the lazy stream wrappers, the ChatGPT, Copilot, Kimi, Meta, OpenRouter and Radius OAuth flows with the Radius provider and gateway config, the native API factories, the legacy capability shaping in `agentcore`, and their tests and fixtures. No consumer (2agent, AgentRay) referenced them. Documented public API and thin exported entry points that tests exercise are kept.
- **Breaking: 2ai keeps only what 2agent runs: native runs over a host-owned checkpoint.** Soot never used the durable session log, so it is gone with everything built on it: `SessionStore`, `NewMemorySessionStore`, the session tree, `Lab`, resume, idempotency keys, parked child questions and `ResumeDelegation`, `RunInfo.SessionID`/`Durable`/`Session`, `RunResult.UnpersistedEntries` and `StreamSavePoint`. `Config` loses `Session`, `SessionID`, `ResumeSession`, `PrepareNextTurn`, `GetFollowUpMessages`, `StepGate`, `SeedDisabledTools`, `ProviderSession`, `Escalation`, `ModelCapabilities` and `RefreshKey`; `Agent` loses `Steer`, `FollowUp`, `Describe`, `PromptStream`, `Continue` and `ContinueStream` (`RunNative` and `Prompt` stay), and `Fork` takes only the narrowing policies. A policy decision is allow or refuse: `Decision.Ask`/`Arguments`, `AllowedWith` and `AskApproval` are gone, as are `RetrySafeTool`, `ToolTrace.IdempotencyKey`, `SessionSandbox`, `Cosine` and `ReplayProvider`. The registry keeps one way to compose: `Build` (`BuildRegistry`, `Registry.Unload`/`Plugins`/`Provider`/`Describe` and the `PolicyAllowList`/`PolicyDenyAll`/`ToolsOf`/`HooksOf`/`SessionPlugin` shorthands are removed; `ConfigPlugin(cfg)` is a function and `preset.Plugins` reuses it, so `preset.New` is gone). Plugins: `sessionquery.Plugin{Native: true}` searches the run's own transcript (`SessionQuery`, `OwnSession`, `Via` removed); subagent children are native forks only (`ForkRequest.SessionID`, `SelfOnly`, `To` removed); the one-line constructors `goal.Until`/`UntilRevisable`, `advisor.Of`/`Native` and `repeatguard.At` give way to struct literals; todo no longer reads a session log and spill no longer fences by session. `core/ai` drops `protocol.ProviderSession` with the cross-call memory it held (OpenAI Responses `previous_response_id` chaining, remembered strict-tool and max-token fallbacks, OAuth account binding); each call still retries without the rejected field once. The engine drops the proxy, event-stream and continue paths and their fixtures; `feature/sandbox` drops eval, browser, `edit_lines`, computer use and Docker sessions. `third_party/` (the Pi MIT license now sits in each ported package's `LICENSE.pi`), `test/agentcore`, `test/telemetry` and `feature/telemetry/llm` are removed.
- **Breaking: the legacy provider seam leaves `agentcore`.** Runs have gone through `Config.NativeProvider` only; `Config.Provider`, `ModelPlugin.Provider` and the agent's stored `LLMProvider` were kept, forked and checked for presence but never called. `Registry.SetModel` now takes just the model name, and a composition without a native provider fails with "native provider is required". `FauxProvider` and the `LLMProvider` alias stay as test scripting vocabulary. Also removed, each with no implementer or caller: `NativeContextContributor` (use `Hooks.Context`), `AgentDefinition.SkillLoader` and `SkillLoader` (preload `Skill.Body`; a skill without one answers `read_skill` with "has no body"), and `ResultCard`, `CardStat`, `CardPoint`, `StreamCard` and `StreamEvent.Card`. `native_run.go` is split under the 800-line budget into `native_compaction_policy.go`, `native_request.go`, `native_events.go` and `native_checkpoint.go`, with no behavior change.
- **Tool arguments are validated once.** The engine carried a port of Pi's AJV validation (about 8,700 lines: an ECMAScript regexp engine, Unicode property tables, punycode and hostname formats) and validated every call before `agentcore` validated it again against the same schema. The engine now only prepares arguments (drops optional nulls, coerces primitives such as `"5"` to `5`), and `agentcore`'s dispatch is the single validation. What changes for a model: an invalid call's error reads `invalid arguments: …` from `agentcore` instead of Pi's `Validation failed for tool "…"` text. Schema patterns were already compiled by Go's RE2 in that dispatch, so no schema that worked stops working. A call refused for its arguments now reaches the host's tool boundary, so it gets an `agentray.tool.execute` span marked failed with `tool_denied`, as a policy refusal does; it used to leave no span.
- **Breaking: `core/ai` keeps only the native transports.** The Chat/Stream providers that nothing ran since runs went native are gone: the OpenAI Responses and Chat Completions providers, the pooled and hinted wrappers, strict-tool and tool-choice shaping, and the content converters. `ai.New(spec)` now returns a `ModelLister` (a provider row's live model list, which is all a host asked of it); `ai.NewClient` and `ai.OpenAIWire` are removed, and `ai.NewNativeClient(ai.ClientSpec{...}).Candidate(model, rung)` is the one way to reach a model. `protocol.CapabilitiesOf`, `ModelCapabilityProvider` and `KeyUpdater` are removed with their last caller.
- **Removed residue of the JavaScript tool worker.** `agentcore.ArgumentPreparer` (and `ask.Tool.ArgumentPreparation`) named a bundled synchronous hook for a worker that no longer exists; tool definitions no longer carry `agentrayPrepareArguments`. `ArgPreparer` still normalizes a call's arguments before dispatch. The generic `telemetry.StartSpanFrom[T]` had no caller; `Context.StartSpanFrom` and `Span.StartSpanFrom` stay.

## 0.4.7 — 2026-12-14

Baseline: v0.4.6. No breaking API change; `feature/sandbox/osbox` is new.

- **The OS sandbox backend moves into 2ai: `feature/sandbox/osbox`.** Soot's "os" execution sandbox (Seatbelt through `sandbox-exec` on macOS, bubblewrap on Linux) implements `agentcore.ProcessSandbox` and `agentcore.HostPathSandbox`, so the `feature/sandbox` tools run in it unchanged. A command reads system and toolchain trees, its workspace and a private tmp; writes the workspace (minus the host's runtime dir and `.git/hooks`, `.git/config`, a `.git` file) and any `WriteAllow` folder; gets no host environment; reaches the network only through a per-call egress proxy that admits the call's allowlist (`Allowlist`, suffix match, loopback and private addresses only by an exact entry); and runs under CPU, file-size, process and memory limits with a deadline that kills the whole process tree, on macOS also what left the group (`ReapOrphans`). Local servers get reserved loopback ports (a network namespace of their own on Linux). When the backend cannot run, the call fails with what to fix; nothing falls back to the host. The host binary calls `osbox.MaybeRunHelper()` first thing in `main` (it is re-executed as the helper that applies the limits). Product names are `Options`, with neutral defaults: `RuntimeDir` (none), `PortsEnv` (`SANDBOX_PORTS`), `GitName`/`GitEmail` (`Sandbox <sandbox@localhost>`), `AllowHint` (appended to every egress refusal). The package keeps no durable record: `OnDenied` tells the host which hosts were refused. `scripts/sandboxtest/run.sh` runs the suite on Linux in a container, as an ordinary user and as root.
- **The default response formatting names no host's domain.** `DefaultResponseFormatting` gave "novels" as an example of rows to tabulate; it now says "products" and "items".

## 0.4.6 — 2026-12-09

Baseline: v0.4.5. No breaking API change.

- **DeepSeek behind an OpenCode gateway stops reasoning when told "off".** The OpenAI format sends nothing for "off", and DeepSeek reasons unless told otherwise, so a bounded auxiliary call (memory consolidation, 2048 tokens) spent its whole budget thinking and returned no answer: on Soot's hub every flash-tier memory pass failed. A native candidate for a `deepseek*` model on `opencode*` (or an `opencode.ai` endpoint) maps "off" to `reasoning_effort: "none"`, which the gateway honors; levels are sent as before, and other models are unchanged.

## 0.4.5 — 2026-11-21

Baseline: v0.4.4. Breaking: the `job_*` tools are one `job` tool (migration below).

- **Breaking: the six `job_*` tools are one `job` tool.** `job_list`, `job_status`, `job_wait`, `job_cancel`, `job_send` and `job_keep` were six declarations on every request for a capability most runs never touch (0 calls in the Soot bench runs). The board now gives the model one tool, `jobs.ToolName` (`job`), whose `op` is `list`, `status`, `wait` or `cancel`, plus `send` with `Plugin.AllowSend` and `keep` with `Plugin.Survive`; the `op` enum lists only the ops enabled, and the other arguments (`id`, `output_bytes`, `timeout_seconds`, `message`) are the old tools'. Results, refusals and the board's behavior are unchanged; the texts that named a tool (a completion notice, the pending-work nudge, `spawn_subagent`'s async guidance, `wait`'s still-running reply, `keep`'s refusals) now name the op. Migration: a host whose policy, prompt or script names a `job_*` tool names `job` (and the op) instead.

## 0.4.4 — 2026-11-21

Baseline: v0.4.3. No breaking API change. `Definition.Host` is new; a host that does not set it behaves as before.

- **A request's pictures fit the provider's payload limit, not only its count.** With no per-result count bound, a script that took fifty screenshots could carry about 34 MB of images in one request: Anthropic refuses a body over 32 MB with `request_too_large`, which is not a context overflow, so the turn failed instead of dropping pictures. `ModelCapabilities.MaxInputImageBytes` (JSON `max_input_image_bytes`) is the request-wide budget for image data as sent (Anthropic and Claude Code 24 MiB, OpenAI 40 MiB, any other 16 MiB), and `clampImageContent` drops the oldest pictures until both the count and the bytes fit, saying which limit it met.
- **A tool called from code gets its data whole and unframed.** A nested call (`ToolInvokerFrom(ctx)`, the bridge `eval` and a host's script tools use) answered as the model is answered: cut at `MaxToolResultLen`, spilled past the spill plugin's inline bound to a preview and a `read_spill` locator, and wrapped in an `<external_content>` frame for an `ExternalContentTool`, so code that parsed the result got text. A nested call now returns the result whole (up to 64 MiB; the calling script bounds what it holds) and unframed, with the new `ToolOutput.External` set when it carries outside data; a tool that shows a model such data sets `External` on its own output, and the loop frames that output. `agentcore.NestedToolCall(ctx)` tells an interceptor a call is nested; the spill plugin declines those.
- **`eval` fixes from a review.** A cell that timed out while its kernel was not reading stdin hung the whole call and left the kernel spinning; closing a kernel now kills it without waiting on a pending write. A Python final expression or `display()` over the frame bound no longer kills the kernel (it is cut with a note, as JavaScript's is), and an oversize protocol line is dropped without being read whole into memory (an oversize tool call is answered with an error). A timed-out or crashed cell keeps its output and pictures so far. A kernel that died while idle, or lost its stdin, is replaced and the cell runs once on the fresh kernel instead of failing with a misleading "not replayed". Python keeps `print` and `display` in order, both runners keep UTF-8 whole across chunk boundaries, tracebacks omit the runner's own frames, a result with one section drops its header, and the truncation note says how to get the rest. The `[new ... session]` notice no longer appears on the first cell of a session.
- **`eval` cells can call host tools concurrently and handle their errors.** Python `tool()` is thread-safe and `atool()` / `tool_all()` run calls together; JavaScript `Promise.all` calls overlap, and a tool that may run beside itself (a ParallelTool) really does. `tool()` always returns a string, and a refused or failed call raises `ToolError` (a `RuntimeError` in Python, an `Error` in JavaScript) with `.kind` of blocked, failed, budget, approval, limit, invalid, unavailable or aborted. A nested result reaches the cell whole up to 1.5 MB and a larger one is refused with a message to ask for less, and a result of untrusted content (`ToolOutput.External`) marks the cell's own output as untrusted. JavaScript `const`, `let`, `class` and `import` can be declared again in a later cell. The per-cell call limit (default 200) is stated in the tool description, and `timeout_seconds` may go up to `MaxEvalCellTimeoutSeconds` (300).

- **`Definition.Host` carries host instructions outside the mission's budget.** `Agents` (the mission) is clamped at 8 KiB, so a host that appended its own guide there lost it whenever the mission was long. `Host` is always-loaded text that follows the mission under the same heading and is not clamped; the host bounds it. `IsZero` counts it.
- **`http_request` says which hosts it reaches.** Its description ends with the allowed host names, or says no host is allowed yet and every request is refused, so the model does not try a host it cannot reach.
- **`web_search` names a throttled provider.** DuckDuckGo's challenge page (202, or 200 with the anomaly modal) was reported as "provider returned 202 Accepted" or as "No results"; it is now an error saying the provider is refusing automated searches for now, to search again later or use `web_fetch` on a known page.
- **`job_status` no longer states a bound of 9223372036854775807.** A host that lifts the result ceiling (it spills instead) is described without "at most".

## 0.4.3 — 2026-11-19

Baseline: v0.4.2. No breaking change.

- **A tool result carries every picture it has; the provider decides how many it reads.** `boundToolContentParts` kept at most 8 images (and 768 KiB) of a rich tool result and dropped the rest, so a browser call or script that took ten screenshots showed the model eight. There is no count bound now: each image is still normalized and checked, the images of one result together are bounded at 64 MiB, and the provider request's own image limit (which drops the oldest first) decides what is read.
- **`eval` cells see the pictures their tools take.** A cell that calls a host tool through `tool()` receives its text and, when the tool showed pictures, `{"text", "images"}` with a note; the pictures themselves come to the model with the cell's result (bounded at 64 MiB per cell, no count). A cell's `display()` images have no count bound either. The JavaScript runner's frame bound rose to 16 MiB to carry them.
- **An `eval` cell run in a fresh kernel says so.** Its output opens with `[new <language> session: nothing earlier cells defined exists]` when an earlier kernel was lost (idle reap, timeout, restart) and the call did not ask for `reset`, and the tool description tells the model to set up again. The description also says a cell can loop over many tool calls.

## 0.4.2 — 2026-11-19

Baseline: v0.4.1. No breaking change. `AgentDefinition` gains `ResponseFormatting`; `ConsolidationWorker` gains `Active()`.

- **A host chooses the system prompt's formatting section.** `AgentDefinition.ResponseFormatting` replaces the `# Response formatting` section: empty keeps `DefaultResponseFormatting` (byte-identical to before, ```chart fences included), `MarkdownResponseFormatting` is the same without the chart fence for a host whose surfaces draw no charts (an agent told about a fence nothing draws answers with raw JSON where a table would have read), `NoResponseFormatting` leaves the section out, and any other text replaces it.
- **A model call no longer encodes and decodes the whole transcript first.** Every native provider (Anthropic, OpenAI Completions and Responses, Azure, Codex and the OAuth pools) froze the caller's transcript by a JSON round trip before streaming, and then encoded it again for the request, so each turn of a long run re-serialized every earlier turn. It now copies the typed records, as stream snapshots already did. The wire output is unchanged: a test holds the copy byte-identical to the round trip, resolved or not, and detached from later caller edits. On a 100-turn transcript with 4 KB tool results the freeze takes 0.14 ms and 0.29 MB instead of 37 ms and 27 MB. The freeze itself no longer refuses a transcript JSON cannot encode (a nonfinite usage number, a cyclic `Details`); the request encoding still does wherever such a field is sent.
- **`ConsolidationWorker.Active()` counts the memory passes calling a model now.** Shutdown cancels them, and the next pass pays for the same model call again; a host about to restart or reload can wait while it is non-zero. Queued scopes are not counted, so a backlog never holds a restart longer than one pass (60 s at most).

## 0.4.1 — 2026-11-18

Baseline: v0.4.0. No breaking change. `Model` gains two fields.

- **DeepSeek, Grok OAuth and OpenCode keep an agent's earlier pictures.** They stated no image count, so the unknown-provider floor kept only the 5 newest images in each request, and an agent checking its work lost every earlier screenshot. DeepSeek and xAI now allow 100 (DeepSeek took 150 in one request; xAI documents no count limit) and the OpenCode gateways 90, like OpenRouter. Whether a model sees images at all stays unknown. A test holds every chat vendor in the settings catalog above the floor.
- **A tool-result clearing `Trigger` above the context budget now means the budget.** It used to fall back to half the budget, so a host could not ask for clearing to wait until just before a summary. Zero still selects half.
- **`ContextWindowFor` knows the current model families, and a vendor's own window.** Anthropic and OpenAI report no window, so the table decides where a run is summarized, and it was out of date: Claude 4.6 and later (1M) were treated as 200k and summarized at 168k, `grok-build` fell to the 131k `grok-` default, and GLM, Kimi, MiniMax and Qwen were unknown. The table now carries the window each model's maker serves, from oh-my-pi's catalog: Claude 4.6+ and 5.x 1M; GPT-5.4 1M, 5.5 to 6 1.05M, the chat and Codex Spark models 128k; Grok 4.20 and 4.3 1M, 4.5 to 4.7 500k, build and code 256k; DeepSeek V4 1M; Kimi K2 262k and K3 1M; GLM 5 205k, 5.1 200k, 5.2+ 1M; MiniMax M2 205k, M3 512k; Qwen 3.6+ about 1M and Qwen 3.5 Plus 262k, as both OpenCode gateways serve it. A vendor that serves a model with another window has its own entry, matched first: a Claude Code login keeps Claude 4.x at 200k (it never sends the 1M beta) and 5.x at 1M, Antigravity serves Claude 4.6 at 250k, and Codex serves GPT-6 at 272k and GPT-6.1 at 500k. A model in neither table still answers 0.
- **A native candidate sends xhigh and max as asked.** The option builders ported from pi lower a level above high to high unless the model declares it, and a `NativeClient` candidate never did, so a host asking GPT-6 or DeepSeek for `max` got `high`. A candidate now declares both: the host that names the model also chooses its level, and should send only levels the model serves (a refused effort is still dropped by the provider session, as before).

- **The tables now say which effort levels a model serves and where its price rises.** `ReasoningEffortsFor(vendor, model)` lists the levels a family serves, weakest first (`ReasoningEffortLevels`), from oh-my-pi's catalog as the model's maker serves them; an empty list is a model that reasons without a level, and an unknown model answers false. `ClampReasoningEffort` turns a requested level into one the model serves: the strongest at or below it, else the weakest; `none`, `off` and unknown models pass unchanged. Send its result: OpenAI refuses `max` for GPT-5.5, and a refused level loses the effort altogether. `LongContextThresholdFor` is the input size past which a model bills every token at a higher rate (GPT-5 and 6 272k, Claude Haiku 5 100k, Gemini Pro 200k, Grok 4.20+ 200k, MiniMax M3 512k, Qwen 3.7 Plus 256k), so a host can summarize before it.
- **`ListModels` carries them.** `Model.ReasoningEfforts` (null when unknown) and `Model.LongContextThreshold` come from the tables unless the vendor's own list said, as `ContextWindow` already did.
- **More windows, none larger than a vendor serves.** GPT-5, 5.1 and 5.2 Codex are 272k (were 400k, so a run failed between 272k and its summary); Gemini 1.5 Pro 1M; the Gemini Live, Computer Use and Robotics models 128k–131k; Gemma 3 and 4, Codex Mini, GPT-OSS, Daybreak; GLM 5 202,752 as OpenCode serves it; and the OpenCode families that serve less than 300k (MiMo, Ling, Ring, Nemotron, Hy3 and others). OpenCode Zen has its own entries for Qwen 3.6 Plus and 3.8 Max (262k) and its smaller free variants. Kimi K2 itself is listed as not reasoning, so it is sent no effort; its thinking members and K2.5 onward are.
- **`go run ./test/modelcatalog` compares the tables with oh-my-pi's catalog** and prints what to fix, most urgent first: a window larger than the vendor serves, families 2ai does not know, effort levels unlike the maker's, price steps. It changes nothing. The `model-catalog` skill (`.claude/skills/model-catalog`) says how to act on it.

## 0.4.0 — 2026-11-17

Baseline: v0.3.2. **Breaking:** four workspace tools take Claude Code's names.

- **`read_file`, `write_file`, `edit_file` and `run_shell` are now `read`, `write`, `edit` and `bash`.** These are Claude Code's Read, Write, Edit and Bash, so a model trained on that harness calls them without being told. The constants (`ToolReadFile`, `ToolWriteFile`, `ToolEditFile`, `ToolRunShell`) keep their Go names with the new values. Tool descriptions, error prefixes ("read: …") and notices name the new tools. A host that lists tools by name, in policy, grants, prompts or skills, renames them too. A stored transcript with calls to the old names still loads; a new call to an old name is refused as an unknown tool. `edit_lines`, `grep`, `glob`, `web_fetch` and `web_search` keep their names.
- **`bash` shows up to 30,000 bytes of output, as Claude Code does.** Each stream keeps its first 10,000 and last 20,000 bytes. A result shows at most 30,000 bytes of both together: one noisy stream may use all of it, and two share it. Before, each stream kept 4 KB + 8 KB. The full output is still saved under `.shell_logs/` when anything is cut.
- **agentcore's default per-result cap is 32 KiB** (was 24 KiB), so a `bash` result is never cut a second time.
- **`grep` has `multiline` and `type`.** `multiline` lets a pattern span lines, with `.` matching a newline, as rg `-U --multiline-dotall`, and lists every line a match covers. `type` (go, js, ts, py, rust, md, json, yaml, …) narrows the search to a file type. Both engines, ripgrep and Go, return the same rows for both.
- **`glob` lists the most recently modified file first**, as Claude Code's Glob does. When more than 500 files match, it keeps the 500 newest and says how many it left out. Both substrates compare times in whole seconds, and ties stay in path order.

- **`jobs.Plugin.Disposable` lets a run's scaffolding end with its answer.** It names the tools whose background jobs are the run's own scaffolding (a dev server or file watcher started from a shell). One still running at the final answer is cancelled then, without re-opening the run, and its end is not announced, as Claude Code leaves a background shell to the session. Without it a server the model kept for screenshots re-opened the run ("Background work is still pending"), the model listed, cancelled and inspected it, gave its whole answer again, and was re-opened once more to be told the job it had just cancelled was cancelled.
- **A job the model saw end is not announced again.** `job_status` and `job_wait` that return a finished job, and `job_cancel`, mark it announced. `job_cancel` waits up to 2 s for the job to stop and says so ("Cancelled job_1; it has stopped."); a job that does not stop in time still answers "Cancellation requested".

## 0.3.2 — 2026-11-17

Baseline: v0.3.1. No breaking change; a backend that does not implement the new interface behaves as before.

- **`lsp` works in a sandbox that cannot move paths.** A backend whose commands see every mount at its host path, not at its target (macOS Seatbelt, which confines paths but cannot move them), implements the new optional `agentcore.HostPathSandbox` (`HostPaths() bool`). `lsp` then tells the language server the workspace's real path as its root and in every file URI. It used to send `/workspace`, which does not exist there: gopls found no module, `diagnostics` reported nothing and `definition` failed with "no views". Docker and bubblewrap, which bind the workspace at `/workspace`, are unchanged.

## 0.3.1 — 2026-11-17

Baseline: v0.3.0. No breaking change; checkpoints written before read as before.

- **`save_as` keeps downloads up to 25 MiB.** `http_request` and `web_fetch` read a body saved into the workspace up to `sandbox.DefaultSaveMaxBytes` (25 MiB) instead of their inline bound (256 KiB / 512 KiB); a body shown inline keeps the inline bound. `WithHTTPSaveMaxBytes` and `WithWebFetchSaveMaxBytes` change it. Both tools now read one byte past the bound, so a body of exactly the bound is no longer reported truncated.
- **`grep` uses ripgrep when it can.** A host-substrate `grep` runs `rg` (found on `PATH`, or `WithGrepRipgrep(path)`; `WithGrepRipgrep("")` turns it off) and returns the same rows, pages and notices as the Go engine, which still serves the sandbox substrate and every case rg cannot (no binary, a pattern only RE2 accepts, a scope through a symlink or under a nested `.gitignore`, any rg failure). rg streams large files, so it also finds matches past the Go engine's 2 MB per-file bound.
- **`grep` has `output_mode`**: `content` (default), `files_with_matches` or `count`; `offset` and `limit` count files in the last two. A file's final newline no longer opens an empty last line that `^$` or a context window could show.
- **A resumed native run no longer re-reads the whole transcript.** `RunNative` validates the stored transcript in one pass and carries every stored message into the next `NativeState` as its exact stored bytes; only the messages the run settles are encoded. A run that appends one turn to a long compacted thread costs about the same at 4,367 messages as at 50. Checkpoints written before read as before.
- **`RunResult.Messages` holds only the messages the run added** (a fresh run's system prompt included), and the new `RunResult.Restored` counts the stored messages before them. Memory consolidation already staged only the run's own messages; a resumed run's rollout ID now also covers `Restored`, and a fresh run's is unchanged.
- **A summary records `prefix_raw_digest`**, the SHA-256 of its prefix's stored bytes, beside `prefix_digest`. A summary without it is matched by the semantic digest and gains it.
- A stored message that 2ai did not write in its own encoding (other key order, whitespace, unescaped `<`) is now written back verbatim instead of re-encoded. `NativeRun.State` is read in place: do not modify it before `RunNative` returns.
- `core/agentcore/host` adds `SplitMessages`, `LocateMember`, `ReadMessages`/`Transcript`, `ValidateMessageList`, `Compactor.Learn`, `Compactor.PrepareMessages` and `Compactor.Accepted`; `ai.EstimateTextTokensBytes` estimates tokens of UTF-8 bytes without a string copy.

## 0.3.0 — 2026-11-13

Baseline: v0.2.5. **Breaking: every import path changes.** No behavior change, no option, tool, schema or checkpoint change; a host only rewrites its imports.

- **Packages sit in four layer directories.** `core/` imports only `core/`; a unit under `feature/` imports `core/` and never another feature unit; `compose/` imports both and is where features are wired together; `test/` holds test support. `test/layering` enforces the rules, and the kernel boundary test of `core/agentcore` now allows only the `engine` and `host` subpackages.

  | Before (`github.com/2found/2ai/…`) | Now |
  |---|---|
  | `jsonjs` | `core/jsonjs` |
  | `telemetry`, `telemetry/export` | `core/telemetry`, `core/telemetry/export` |
  | `ai`, `ai/protocol` | `core/ai`, `core/ai/protocol` |
  | `agentcore`, `agentcore/engine`, `agentcore/host` | `core/agentcore`, `core/agentcore/engine`, `core/agentcore/host` |
  | `agentcore/plugins/<name>` (advisor, ask, finishguard, goal, jobs, memory, repeatguard, sessionquery, spill, subagent, todo) | `feature/plugins/<name>` |
  | `agentcore/plugins/preset` | `compose/preset` |
  | `sandbox`, `credential` | `feature/sandbox`, `feature/credential` |
  | `telemetry/llm` | `feature/telemetry/llm` |
  | `telemetry/testing` | `test/telemetry` |
  | `testing/agentcore` | `test/agentcore` |
  | `agentcore/integration` | `test/integration` |

  Package names are unchanged, so code that qualifies symbols as `agentcore.X`, `ai.X` or `memory.X` compiles after the import lines are rewritten. Apply the longer paths first.
- **JS-compatibility helpers leave `ai` for `core/ai/jscompat`.** `ParseJSNumber`, `RepairJSON`, `ParseJSONWithRepair`, `ParseStreamingJSON`, `StringifyJSON` and `SanitizeSurrogates` are now `jscompat.X`. The package is a leaf: it imports only `core/jsonjs`. It also exports the helpers `core/ai` calls across the boundary (`Values`, `CodeUnit`, `ReadProperty`, `ToPropertyKey`, `Truthy`, `StrictEqual`, `SameValueZero`, `ToNumber`, `Spread`, `SpreadInto`, `Invoke`, `LowerHeaderName`, `ReadModelProperty`, `IsWhitespace`, `ParseJSFloat`, `QueryComponent`, `QueryValues`).
- **Migration.** Rewrite imports by the table, then `go build ./...`. Nothing stored changes: checkpoints, memory files, credentials and telemetry written by 0.2.5 read as before.

## 0.2.5 — 2026-11-12

Baseline: v0.2.4. Bug fixes in `agentcore/host` and `ai`; no API change and no migration.

- **Compaction no longer rewrites the cached system prompt.** A system message from later in the transcript, such as the goal plugin's `[run goal]` statement, was moved ahead of the summary when compaction folded its position. A provider without mid-conversation system messages then merged it into the leading system prompt, so the system+tools head that every request caches changed once per compaction. Only the leading system messages (the system prompt) now stay ahead of the summary; every later one follows the summary, in order, and still reaches such a provider as a reminder at its position. The goal stays in force after compaction as before.
- **A native candidate on a first-party API is priced.** `NativeClient.Candidate` always sent empty cost metadata, so every run was reported unpriced and a host ledger showed $0. A model served by the OpenAI, Anthropic, Google or DeepSeek API now carries its `DefaultPricing` list rates, and usage is priced with `PricingSource` `model`. A gateway, router or OAuth subscription account serving the same model id stays unpriced. `DefaultPricing` adds DeepSeek: `deepseek-flash` (with its legacy `deepseek-v4-flash` names and `deepseek-v4.1-flash`) and `deepseek-v4-pro`, at the peak rates (off-peak bills at half), with no cache-write premium. The candidate metadata is part of a native checkpoint, so a conversation checkpointed by 0.2.4 on a priced fallback candidate resumes once on the primary, as after any model change.

## 0.2.4 — 2026-11-12

Baseline: v0.2.3. Bug fixes in `sandbox`; no API change and no migration.

- **`run_shell` and `computer_use` on the host see the server's `PATH` and locale.** With no sandbox injected the command ran with an empty environment, so `/bin/sh` searched only its built-in path: a tool the operator installed (a Homebrew `ffmpeg`, a pyenv `python3`) was not found by name and a model went on to `pip install` its own copies into another interpreter. The host substrate now passes `PATH`, `LANG` and `LC_ALL`, as the `eval` and LSP tools already did on the host; every other variable (credentials, database URLs) stays hidden. A command inside a sandbox is unchanged: its image brings its own environment. The host description says so.
- **A shell's full-output log is capped at 64 MiB.** The `.shell_logs` file of one command kept every byte, so a chatty command left running in the background (a kept job may live an hour) could fill the disk. Past the cap the log notes the cut once and stops growing; the result says how much was saved and how much was not, and the bounded head and tail the model sees are unchanged.

## 0.2.3 — 2026-11-12

Baseline: v0.2.2. Bug fix; no API change and no migration.

- **The Hold no longer keeps finished kept jobs forever.** A kept job that had ended and been announced went back into the `Hold` when the run carrying its notice closed, and stayed there with its result, output buffer and context until a later run of the same conversation began after `MaxAge`. A conversation nobody returned to kept its entry until the process exited, so memory grew with every conversation that ever kept a job (200 such conversations held 200 records and 4 MB of results). Now a finished, announced job leaves the Hold when its run closes (the run's checkpoint carries the record, so later runs still read it), and a job announced through the callback that no run comes back for leaves `MaxAge` after it ended. Running kept jobs, the callback and its exactly-once delivery are unchanged.

## 0.2.2 — 2026-11-12

Baseline: v0.2.1. Every change below is additive; a host that sets none of the new options sees no change in behavior, tool list or tool-result text, except that the `job_list` description and the `job_status` schema (a new optional `output_bytes`) changed, and a running job that publishes output now shows it.

- **A running job shows its output.** `agentcore.PublishJobOutput(ctx, text)` lets a job's work publish output as it goes; the board keeps the first 2 KiB and last 8 KiB per job and counts the rest. `job_status` on a running job returns its state and the newest 2 KiB (`output_bytes` asks for more, bounded by `Limits.MaxToolResultLen`); `job_list` adds the newest output line under each running job; a timed-out `job_wait` carries the newest 1 KiB; a failed or cancelled job keeps up to 4 KiB of last output beside its error (also in the checkpoint). `run_in_background` on `run_shell` / `computer_use` streams the command's output into its job, and an async `spawn_subagent` publishes a start line and its current tool or progress note.
- **A background sub-agent can be steered.** `jobs.Plugin{AllowSend: true}` adds `job_send {id, message}`. The message reaches the running self-fork at its next step as a user message persisted in the child's transcript (a message that arrives while the child composes its final answer holds the finish for one more step; one that arrives after its last step is reported in the job result). It is refused when the job is unknown, finished or not a sub-agent. Depth, policy intersection and budgets are unchanged. Work registers a handler with `agentcore.HandleJobMessages(ctx, fn)`.
- **Work can outlive the run that started it (opt-in).** `jobs.Plugin{Survive: &jobs.Survival{Hold, MaxAge, MaxJobs, Exclude}}` adds `job_keep {id}`. Only a kept job survives; it runs under the starting run's policy, is listed, readable and cancellable from the next run of the same conversation (never another), is announced exactly once (the next run's first step, or `Hold`'s callback when no run is attached), and is bounded by `MaxAge` (default 1 h) and `MaxJobs` (default 4 running per conversation). A kept job that died with the process is reported as interrupted by the restored checkpoint. Model-backed work cannot be kept: `job_keep` refuses `spawn_subagent` jobs, whose usage is folded into the spawning Agent, and any tool in `Exclude`. Plan: `plugins/todo` needed no change; it and the job board do not contradict each other (a kept job never blocks the final answer, and a plan step waiting on one is `blocked`, which the stop check accepts).
- **New identifiers.** `agentcore`: `BackgroundJob`, `WithBackgroundJob`, `PublishJobOutput`, `InBackgroundJob`, `HandleJobMessages`, `BackgroundValues`. `jobs`: `Plugin.AllowSend`, `Plugin.Survive`, `Survival`, `Hold`, `NewHold`, `(*Hold).CancelAll`, `Ended`, `WithConversation`; tools `job_send`, `job_keep`.

### For hosts (Soot)

- **Live output.** Nothing to configure for `run_shell` / `computer_use` background mode or async `spawn_subagent`. A host tool that goes asynchronous publishes with `agentcore.PublishJobOutput(jobCtx, text)`. If it runs its work under the values of the launching call, replace a wrapper such as `jobContext{jobCtx, values}` (`internal/toolrun/tool.go`) by `agentcore.BackgroundValues(jobCtx, values)`, or the wrapper hides the job's handle.
- **Steering.** Set `jobs.Plugin{MaxConcurrent: n, AllowSend: true}` where `preset.Replace(ps, jobs.Plugin{...})` is built (`internal/agents/compose.go`). The model then sees `job_send {id, message}` and the `spawn_subagent` plugin needs no change.
- **Surviving work.** Create one `jobs.NewHold(onEnd)` for the process and set `jobs.Plugin{Survive: &jobs.Survival{Hold: hold, MaxAge: ..., MaxJobs: ...}}`. On every `RunNative`, pass a context from `jobs.WithConversation(ctx, conversationID)` (a durable session id is used when absent). `onEnd(jobs.Ended)` runs on the job's goroutine when a kept job ends with no run attached: start a new run of `Ended.Conversation` with `Ended.Notice` as a user message, off that goroutine. Keep persisting the native checkpoint; `Hold.CancelAll()` belongs in process shutdown. Two runs of one conversation must not overlap (`BeginRun` refuses a second).

## 0.2.1 — 2026-11-12

Baseline: v0.2.0. No migration is required; a host that never set `SharePromptCache` changes behavior as described below.

- **The summary call shares the run's prompt cache by default.** A compaction first asks for the handoff as one more turn of the live conversation and falls back to the standalone call when the reply is not a summary block. `CompactionSettings.StandaloneSummary` turns this off; a run with a forced tool choice or an output schema keeps the standalone call, and a compaction model (`Registry.SetCompactionModel`) serves only the standalone call, so set `StandaloneSummary` to have it write every summary. `CompactionSettings.SharePromptCache` is deprecated and ignored. A scripted provider that recognizes only the standalone request (by `SummarySystemPrompt`) now sees one extra conversation request per compaction: set `StandaloneSummary` in such a test, or answer the request that ends with the compaction instruction.

## 0.2.0 — 2026-11-11

Baseline: v0.1.9. This release hardens the harness across security, long runs, prompt caching, telemetry and built-in tools, and removes everything the native run path never reached. It is a breaking release for hosts: see **Migration**.

### Migration

- **Credentials are deny-by-default.** A `{{cred:NAME}}` placeholder resolves only under an `Env.CredentialGrants` entry naming the tool (and, with `Hosts`, only for a tool that declares the hosts it contacts). `CredentialResolver.Resolve` receives one placeholder at a time.
- **Docker network needs an allowlist.** `Network: true` with an empty `NetworkAllow` is refused; pass `sandbox.AnyHost` for open egress. An allowlist is enforced by an internal Docker network and needs a native Linux engine (it fails on Docker Desktop). `ComputerUseLimits` / `BrowserUseLimits` take the allowlist; empty is offline.
- **Tool schemas changed.** `browser_use` takes `args` (an argv array), not `command`. `write_file` overwrites an existing file only with a matching `expected_hash`. `run_shell` / `computer_use` gain `timeout_seconds` and `run_in_background`.
- **`llm.trace` payloads are opt-in.** Pass `telemetry.Limits{Payloads: N}` to `export.New` or `export.Options.Limits` to keep full request and response traces.
- **`Pi*` identifiers are renamed.** `Hooks.PiContext`/`PiContextHook` → `Hooks.Context`/`ContextHook`; `PiToolHost`/`OpenPiTools`/`PiToolOutcome` → `ToolHost`/`OpenTools`/`ToolOutcome`; `PiTurnPreparation`/`PiCompletedTurn`/`PiTurnDecision` → `TurnPreparation`/`CompletedTurn`/`TurnDecision`; `PiArgumentPreparer` → `ArgumentPreparer`; `PiQuestionFromEntry`/`PiChildQuestionFromEntry` → `QuestionFromEntry`/`ChildQuestionFromEntry`; `ToolHost` methods drop `Pi` (`StartPiRun` → `StartRun`, …); `EntryPi*` → `EntryNative*`. Persisted entry values are unchanged, so existing checkpoints load.
- **Removed (never reached by `RunNative`):** `Compactor`, `DefaultCompactor`, `CompactionRequest`, `CompactionResult`, `Registry.SetCompactor`, `CompactionUsing`, `Config.CompactionModel`, `Config.Compactor`, `CompactionSettings.MaxSummaryTokens` and `Prune*`, `ContextPruner`, `PiCompactionPolicy`, `TurnPreparation.DisableTools`, host `Transform` / `TransformWithPolicy` / `SummaryView` / `FoldSummary`, the old `ContextHook` trailer seam, `StreamInterceptor`, `StreamDecision`, `Registry.UsePolicy`, `host.ProjectMessage` / `ProjectContent` (use `ai.ProjectMessage` / `ProjectContent`), `protocol.Message.CacheAnchor` and `ContextTokenAdjustment`, `ai.EstimateTextAndImageContentTokens`, `ai.ClampThinkingLevel`, `todo.PiContextHook`, `ask.Plugin.SelfGated`, `preset.Options.Jobs` / `SessionQuery`, repeatguard `Include` / `Exclude` / `ArgumentsPreviewChars` / `DefaultExclude`, and the jobs store, launcher and option API (only `jobs.Plugin{MaxConcurrent}` remains).
- **Changed signatures.** `Registry.AddTools` returns `error` (a duplicate tool name is an error). `Config.CompactionProvider` / `CompactionPlugin.Provider` / `Registry.SetCompactionModel` take `*ai.FallbackProvider`. The third argument of `host.CompactionPolicy.Summarize` is the summary's instructions, not the revision. `SetPolicy(nil)` installs `DenyAll`.

### Security

- **A broken gate refuses the call.** A panicking before-hook or policy blocks the tool call under every `HookErrorPolicy` and is reported through `OnError`. The policy is enforced inside the executor on every call, even without a `PolicyPlugin`.
- **Credentials are scoped and redacted.** Resolved values are JSON-escaped into arguments and redacted from tool output, partial updates and errors before a hook, trace or the model sees them.
- **Permissions can ask and rewrite.** `Decision.Ask` parks the run on an `ApprovalRequest`; `Decision.Arguments` (`AllowedWith`) rewrites arguments, which are re-validated and re-checked. `Fork(id, narrow...)` narrows a child's policy, and a run started inside a tool call never exceeds its caller's policy or any ancestor's delegation depth.
- **External content is framed as data.** Results of network sandbox tools reach the model inside an `<external_content>` block. `web_fetch` refuses redirects to another host.
- **Docker egress allowlists are enforced.** The container's only route out is the filtering proxy, which binds the gateway only, allows ports 80/443 unless an entry names one, and checks CONNECT targets and absolute URLs.
- **The SSRF block list is complete.** It covers CGNAT, 198.18/15, 0/8, multicast, reserved ranges, NAT64, 6to4, Teredo and IPv4-mapped addresses.
- **Workspace file access goes through `os.Root`,** closing a symlink-swap race on writes.
- **Anthropic OAuth uses an independent random `state`** and rejects a mismatch.

### Compaction and long runs

- **A compaction summary is a structured handoff.** Nine sections after a discarded `<analysis>` scratchpad, up to 8,192 tokens, clamped on line boundaries. The summarizer reads bounded role-labelled text without thinking signatures, usage records or image bytes; a later summary extends the earlier one and keeps user corrections word for word.
- **Old tool results are cleared before a summary is paid for.** `ToolResultClearing` (on by default) replaces old results with stable placeholders; the boundary persists in `NativeState`, so the prompt cache survives.
- **Context is reattached after a summary.** `CompactionReattacher` lets extensions restore bounded context; skills read earlier and the todo plan are reattached by default, capped at `min(8192, budget/8)` tokens.
- **A host can compact on demand.** `NativeRun.Compact` takes a focus; `CompactionSettings.Instructions` sets a standing one. `CompactionSettings.SharePromptCache` (off by default, scripted-provider coverage only) asks for the summary as one more turn of the live conversation.
- **A failing summarizer stops after three consecutive failures;** a provider overflow still forces one. `Hooks.BeforeCompact` can defer a summary with `Skip`. `RunResult.Compactions` reports each compaction.
- **Mid-run checkpoints.** `NativeRun.Checkpoint` receives a resumable state after every settled turn, and a failed or cancelled run returns its last resumable `NativeState`.
- **Per-request compaction cost no longer grows with the transcript** (incremental prefix digest; `BenchmarkPrepareLongTranscript`). Oversized-result previews repeat byte for byte.
- **Inline images are charged a flat estimate** (about 1,372 tokens), not a quarter of their base64 length.
- **Job state survives a resume** through the native checkpoint; a job interrupted by the end of a run comes back as cancelled.

### Tokens and prompt cache

- **Plugins no longer rewrite the cached prefix.** The todo plan and the goal condition are persisted, append-only messages; a resume or goal revision appends a system message only when the text changed. Late system text on providers without mid-conversation system messages becomes an in-place reminder.
- **Anthropic requests place up to four rolling cache breakpoints** (tools, system, previous request end, newest stable message).
- **The wrap-up turn keeps its tools** and sends `tool_choice` none. Antigravity honors `toolChoice`.
- **Side calls do not write cache.** Compaction, advisor and memory calls send `cacheRetention: "none"`.
- **Usage carries reasoning tokens and 1-hour cache writes** (`protocol.Usage.ReasoningTokens`, `CacheWrite1hTokens`, `Usage.Add`); pricing bills 1-hour writes at their premium.
- **A run returns to its primary model.** `ai.FallbackLadder` (`NativeRun.Fallback`) probes the primary after time or successes on a fallback rung.
- **One token estimator** (`ai`, 3.5 characters per token) serves transports and compaction.

### Telemetry

- **Recorders are bounded** (`telemetry.Limits`) and count drops; payloads are opt-in, lazy and bounded.
- **Spans are queryable.** Attempt events and request spans carry OpenTelemetry `gen_ai.*` attributes, cost, context window, time to first token and fallback rung. Without payload capture a plain admission failure is `provider_admission`, not `unknown`.
- **`export.NewExporter` streams settled spans in batches without blocking,** with head sampling, heartbeats, flush on close and a standard-library OTLP/HTTP JSON sink (`export.OTLP`).
- **`llm.FileSink` writes mode 0600** and reports write failures.

### Tools and plugins

- **Shell calls are bounded.** A per-call timeout (default 120 s, maximum 600 s), head-and-tail output with the full log in `.shell_logs/`, live streaming, a background mode, and a process-tree kill on timeout or cancel.
- **`write_file` is hash-guarded and atomic,** preserving the file's mode.
- **`browser_use` execs an argv** with an allowlisted command set instead of a shell string.
- **Extension failures are always reported.** A panic at any dispatch point reaches `OnError` as `extension:<name>.<point>`; a failing `BeginRun` fails the run. `Registry.Unload` is order-independent.

Upgrade consuming Go modules with `go get github.com/2found/2ai@v0.2.0`, apply the **Migration** notes, then run their compatibility checks.

## 0.1.9 — 2026-11-09

Baseline: v0.1.8. Public API gains `Registry.SetSchemaTransform`; no configuration migration and no change for hosts that do not call it.

- **A host can declare tools to the model as stubs.** `Registry.SetSchemaTransform(fn)` installs a rewrite applied to each permitted tool schema just before it is declared to the model. Execution, validation and permission keep using the tool's own schema; only the declaration changes. A host uses it to declare a tool as a stub and deliver the full definition on demand, which keeps the declared tool array stable for prompt caching. `Agent.Describe` reports `schema_transform` when set.

Upgrade consuming Go modules with `go get github.com/2found/2ai@v0.1.9`, then run their compatibility checks.

## 0.1.8 — 2026-10-28

Baseline: v0.1.7. No public contract changes and no configuration migration.

- **Antigravity keeps a conversation on one session, so its prompt cache can hit.** The native payload drew a fresh `trajectory_id` for every request and ignored the `sessionId` option, so each turn looked like a new trajectory to the backend. A `sessionId` (unless `cacheRetention` is `none`) now sends `request.sessionId` and a trajectory UUID derived from it; `requestId` stays unique per request. Without a session the payload is unchanged.

Upgrade consuming Go modules with `go get github.com/2found/2ai@v0.1.8`, then run their compatibility checks.

## 0.1.7 — 2026-10-28

Baseline: v0.1.6. Public contracts only gain `telemetry.WithRecordingParent`; no configuration migration is required.

- An async sub-agent (`spawn_subagent` with `async: true`) records its spans under the parent's `agentray.agent.run` span, which joins the job, instead of under the spawn call's `agentray.tool.execute` span, which ends when the call returns its receipt. A child that opened its run after that span ended was a late no-op, so its whole run (spans, attempts, advisor reviews) sometimes vanished from the run's telemetry. The safe-telemetry lineage (origin execution, parent span) is unchanged.
- `telemetry.WithRecordingParent(ctx, parent)` rebinds only the private recording parent and keeps the context's safe scope.

Upgrade consuming Go modules with `go get github.com/2found/2ai@v0.1.7`, then run their compatibility checks.

## 0.1.6 — 2026-10-28

Baseline: v0.1.5. Public contracts are unchanged and no configuration migration is required.

- Native runs call the `BeforeAgentStart` and `BeforeProviderRequest` hooks, which were declared but never invoked. `BeforeAgentStart` sees the assembled system prompt, the seed messages and the task once per run and may reshape the prompt and seeds (and the prompt again after a goal revision). `BeforeProviderRequest` sees every provider attempt as a read-only projection — model, visible messages with the system prompt first, tool schemas and cache key — so a host can measure exactly what each request carries; a hook that returns a changed request is reported through `OnError` and not applied.

Upgrade consuming Go modules with `go get github.com/2found/2ai@v0.1.6`, then run their compatibility checks.

## 0.1.5 — 2026-10-25

Baseline: v0.1.4. Public contracts only gain the optional `PromptCacheKey` run field; no configuration migration is required.

- Native runs put recalled memory in a user-role transcript message after the system prompt, holding only facts the visible transcript lacks. The system prompt stays byte-identical across runs, so a resumed conversation reuses the provider's prompt cache. `StartPiRunWithLifecycle` keeps memory inline.
- An explicit `PromptCacheKey` gives OpenCode Go one stable `x-opencode-session` per conversation. Before, the session was derived from the first message, so it changed whenever the system prompt changed, and a run without history got a new one every time.
- Memory consolidation stages only the finished run's own messages, not the restored transcript or the recall block.
- After compaction, the request pins `[Current request — verbatim]` only while the summary has absorbed the request. A request still verbatim in the retained tail is no longer copied between the summary and the tail, where a new task each run made the provider's cache miss the whole tail on every run.
- A saved summary that covers a whole earlier run (the next message is the new run's system message) is reapplied instead of being dropped for the full history.
- Devin: a caller session now names the prompt-cache scope, and each agent thread in it gets its own Cascade thread (the session plus its first message). Parallel subagents no longer share message IDs, and a conversation keeps one thread across runs instead of a random thread per request.
- Devin: send only the latest system prompt. Each native run appends its own system message, and Cascade joined them all, so every resumed run resent each earlier run's prompt (about 4k tokens per run) and pushed the cacheable prefix further from the cache.
- Devin: read the compressed end-of-stream trailer. Its errors (rate limit, quota) were dropped, so a refused request came back as an empty answer with no error and the fallback chain never moved on.
- Claude Sonnet 5.5 turns thinking off with `between_tools`; Claude Opus 5.5 and the Fable/Mythos models omit the field. These models answer `thinking: disabled` with a 400, which made every reasoning-off request fail.
- Fix a panic ("slice bounds out of range") when parallel subagents deduplicate recalled memory: the accent folder was a shared, stateful transformer.

Upgrade consuming Go modules with `go get github.com/2found/2ai@v0.1.5`, then run their compatibility checks.

## 0.1.4 — 2026-10-17

Baseline: v0.1.3. Public contracts are unchanged and no configuration migration is required.

- Send the `system` role to OpenAI-compatible gateways; `developer` stays for api.openai.com only. Some gateways silently dropped `developer`, so the model ran without its instructions.
- Send portable tool names on Chat Completions (both the provider and the native transport) and map the model's calls back, so a gateway that rewrites a name starting with a digit no longer breaks tool calls.
- OpenCode Go requests carry `x-opencode-session` (the caller's session, or one derived from the transcript), which that endpoint requires.
- A conversation resumes on the configured primary when the model it last ran on was replaced, instead of failing before its first turn.
- Telemetry keeps the approved provider/model labels when a gateway answers a routed alias with the upstream model name.
- The first read of each enabled skill in a run costs no tool call; tool results say when two calls or fewer remain before `MaxToolCalls`.
- The goal gate hides a closing status line that carries a reason or ends a line of prose.
- A stop-guard nudge asks the model to give the complete answer again, so a closing status note no longer replaces the result.
- Memory consolidation no longer retains environment failures (unavailable tools, services, credentials) and retracts such entries it finds.
- Add a how-agents-work explainer page to the docs.

Upgrade consuming Go modules with `go get github.com/2found/2ai@v0.1.4`, then run their compatibility checks.

## 0.1.3 — 2026-10-10

Baseline: v0.1.2. Existing single-scope `MemoryStore` implementations remain compatible; the new host interfaces are optional.

- Add typed memory retention with host-authorized targets, fact keys, expiry, confirmation and source provenance. Scoped hosts can support explicit replacement, full reads and erasure of retained memory revisions.
- Redact common credential-shaped strings before memory retention and consolidation model input. This does not replace the host's authorization or general personal-data policy.
- Recover queued consolidation evidence without replaying primary runs, use host-selected consolidation memories when available, and expose an error callback through the full preset.
- Add regression coverage for credential redaction and capacity-bounded recovery that drains queued evidence without polling an idle store.

Upgrade consuming Go modules with `go get github.com/2found/2ai@v0.1.3`, then run their compatibility checks. Hosts opt into the new retention interfaces and remain responsible for scope, lifetime, provenance and erasure policy.

## 0.1.2 — 2026-10-10

Baseline: v0.1.1. This release preserves the existing public contracts and requires no configuration migration.

- Reduce allocations in lossless JSON parsing, transcript serialization and event-stream draining while preserving Unicode, raw numeric values and property ordering.
- Bound memory consolidation staging and model input, drain queued evidence fairly across scopes, and retry a timed-out deferred pass once while preserving durable evidence on failure.
- Add coalesced telemetry change notifications so hosts can collect records without idle polling.
- Clarify delegated-task context and host authority in subagent tool guidance.

Upgrade consuming Go modules with `go get github.com/2found/2ai@v0.1.2`, then run their compatibility checks.
