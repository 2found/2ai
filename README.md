# 2ai

**AI foundation for systems that need models, tools and agents.**

> **This repository is frozen.** Development here has ended and v0.5.7 is the
> last release. Published tags stay available to `go get`; issues and pull
> requests are closed.

[English](README.md) · [Tiếng Việt](README.vi.md) · [2found](https://2found.dev)

2ai is a Go library for building AI applications with shared provider contracts,
a native agent loop and telemetry. It supplies the foundation used by
[2agent / Soot](https://github.com/2found/2agent) and AgentRay. Your application
owns configuration, credentials, permissions and durable state.

## Start in a minute

Requires **Go 1.25 or later**. For private repository access, authenticate GitHub
and set `GOPRIVATE=github.com/2found/*` before downloading modules.

```sh
git clone https://github.com/2found/2ai.git
cd 2ai
go mod download
go run ./examples/scripted
```

Expected output: `Hello from 2ai.` The example runs the native agent with a
scripted provider; it needs no API key, external service or JavaScript runtime.
Read [the complete example](examples/scripted/main.go), then explore the public API:

```sh
go doc ./core/agentcore.Config
go doc ./core/ai.FallbackProvider
go doc ./core/telemetry.NewInMemory
```

To use 2ai in your own Go module:

```sh
go get github.com/2found/2ai@main
```

Go records a commit-derived version in `go.mod`. Commit `go.mod` and `go.sum`;
keep deployments pinned to that version. Import packages such as
`github.com/2found/2ai/core/ai` and `github.com/2found/2ai/core/agentcore`.

## Choose the layer you need

| Package | Use it for | Reference |
| --- | --- | --- |
| `core/ai`, `core/ai/protocol`, `core/ai/jscompat` | Transcripts, provider streaming, OAuth, retry/fallback and the JS-semantics leaf | [AI](core/ai/README.md) |
| `core/agentcore` | Compose agents, limits, policies and tool grants | [AgentCore](core/agentcore/README.md) |
| `core/agentcore/engine` | Low-level native loop and event streams | [Engine](core/agentcore/engine/README.md) |
| `core/agentcore/host` | Checkpoints and reusable host utilities | `go doc ./core/agentcore/host` |
| `feature/plugins` | Goals, memory, todo, jobs, subagents, tool search and guards | [Plugins](feature/plugins/README.md) |
| `core/telemetry`, `core/telemetry/export` | Span recording and settled span export | [Telemetry](core/telemetry/README.md) |
| `feature/mcp`, `feature/mcp/oauth` | MCP client over streamable HTTP (JSON/SSE, session, size cap, typed 401) and pure OAuth 2.1 helpers (discovery, PKCE, dynamic registration, token exchange) | [MCP](feature/mcp/README.md) |
| `compose/mcptools` | MCP servers as deferred tool groups behind `tool_search` | [MCP tools](compose/mcptools/README.md) |
| `feature/credential` | In-memory host vault and secret references | `go doc ./feature/credential` |
| `feature/sandbox` | Host-bound file, shell, HTTP and execution tools | `go doc ./feature/sandbox` |
| `feature/sandbox/osbox` | OS sandbox backend: Seatbelt on macOS, bubblewrap on Linux, egress allowlist | `go doc ./feature/sandbox/osbox` |
| `core/jsonjs` | Lossless JSON and shared value identity | `go doc ./core/jsonjs` |
| `compose/preset` | The default plugin set in one call | [Preset](compose/preset/README.md) |

The first path element is the layer: `core` imports only `core`, a `feature`
imports `core` and never another feature, `compose` assembles features, and
`test` is never imported by production code. `test/layering` enforces this.

The foundation has no application server, product database or CLI. Use
[2agent](https://github.com/2found/2agent) for Soot's workspace, conversations,
schedules, packs and app.

## Contracts that matter

- Providers preserve ordered content, thinking signatures, tool IDs and usage.
- AI owns bounded retry/fallback. Visible output, cancellation and host failures
  stop fallback; the host binds selection and accounting callbacks.
- AgentCore owns one model loop. The engine stays below application policy;
  plugins extend composition without creating another runtime.
- The native subagent plugin owns delegation guidance alongside its tool schema;
  hosts supply authorized destinations and callbacks, and skills supply domain
  knowledge. No separate orchestrator agent or model loop is required.
- Hosts resolve credentials and grant tools. Installing a capability does not
  grant permission. A workspace directory does not provide OS isolation;
  `feature/sandbox/osbox` does, and the host binary must call
  `osbox.MaybeRunHelper()` first thing in `main`.
- Native checkpoints and live value identity have ownership rules. Read package
  documentation before copying state or handling events concurrently.

Configured native transports cover Codex, Claude Code, Antigravity, Devin and
OpenAI-compatible endpoints, including Gemini. Support varies by provider;
[AI documentation](core/ai/README.md) is the contract, not a promise of support for
every model in a provider catalog.

## Versioned releases

A new `VERSION` pushed to `main` releases only after CI passes. Each tag publishes
Go-module source, matching documentation and a checksummed download index.
[Release policy](docs/release.md) · [Releases and downloads](https://github.com/2found/2ai/releases).
Pin a published `v<version>` in consumers; `@main` above remains a development path.

## Develop and verify

```sh
go test -race ./...
go vet ./...
go run ./examples/scripted
```

Ordinary checks use recorded fixtures, scripted providers and local HTTP
servers. Install Node.js 22.15+ and Python 3 to exercise the optional sandbox
eval tests; the Go library itself has no JavaScript runtime dependency.
Live provider and Docker tests skip unless their prerequisites are
explicitly supplied. The OS sandbox suite runs on macOS as is; on Linux it
needs bubblewrap, and `scripts/sandboxtest/run.sh` runs it in a container. The suite covers failure, cancellation, permissions,
retry accounting and concurrency. No sibling checkout or local `replace` is
required. For coordinated development, use an uncommitted Go workspace.

## For coding agents

Read [AGENTS.md](AGENTS.md) first. It gives ownership boundaries, verification
commands and credential rules. Read the nearest package README and its boundary
tests next; use `go doc` to inspect exported types. Keep runtime behavior in its
owning layer and workload knowledge in the consuming application's config,
skills or tools. Keep this README and [the Vietnamese version](README.vi.md)
in sync when changing setup or supported behavior.

## Origin and license

Extracted from AgentRay's shared AI packages. [SOURCE.json](SOURCE.json) records
the source commit, original file hashes and path mapping. `credential`,
`sandbox`, JSON primitives and test helpers accompany the three main packages
so consumers build independently. AgentRay application and analytics code remain
in their own repository.

[MIT](LICENSE), with original notices preserved. Derived Pi, TypeBox,
partial-json and Unicode components retain their own notices beside the code
(`LICENSE.pi` in `core/ai`, `core/agentcore/engine` and `core/telemetry`). The
Pi port derives from
[earendil-works/pi](https://github.com/earendil-works/pi/tree/eeac84ca92498ac18b6832754d01aef1d3c5f654)
at commit `eeac84ca`.

A [2found](https://2found.dev) project. **From idea to company.**
