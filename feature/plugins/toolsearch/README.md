# toolsearch

**Extension.** Ejectable — the loop never names it. Without it, every tool a
host contributes is declared in every request; with it, groups of tools (one per
connected MCP server) cost one prompt line each until the model asks for them.

The plugin knows nothing about MCP. A host hands it `toolsearch.Group` values
(`ID`, `Summary`, `Tools []agentcore.Tool`) directly or through `Resolve`, which
runs at each run start. [`compose/mcptools`](../../../compose/mcptools/README.md)
builds the groups from MCP servers.

## Model Experience

### The standing prompt

One line per group, fixed for the run:

```
Deferred tools: these tool groups are not loaded. Call tool_search with keywords (or select:name,name) ...
- gmail-founder: 18 tools - read, search, draft, send mail
- stripe: unavailable (sign-in needed; ask the user to reconnect it)
```

A group that cannot be reached shows as unavailable and contributes no tools.
Summaries and ids are collapsed to one line and bounded, so a server-supplied
label cannot add structure to the prompt.

### `tool_search`

`{"query": "send draft"}` matches tool names, descriptions and group ids (every
term must match; a name hit outranks a description hit). `select:a,b` loads
exact names. At most `MaxResults` (default 8) tools load per call. The result
lists each loaded tool with its description and JSON schema, and the tools are
declared before the model's next turn. A search that finds nothing activates
nothing and names any unavailable groups.

The call is bookkeeping: a turn spent only searching is refunded against
`MaxTurns` (`MaxToolCalls` still bounds a search loop).

#### Token effect

Standing: one line per group plus the `tool_search` schema, however many tools a
server has. Per search: the schemas of the tools loaded, once in the result and
once as a declaration. A 40-tool server nobody searched for costs one line.

#### KV cache effect

**Append-only.** The system prompt never changes. An activated tool is appended
to the transcript's tool state (`toolsAdded`) at the next turn boundary; nothing
sent earlier is rewritten.

## Resume

The activated names are checkpointed (`NativeStateContributor`), so a resumed
run declares the tools its transcript already used and does not remove them.
Names the new run no longer offers are dropped.

## What it cannot do

- **Grant anything.** A loaded tool is still gated by the permission policy; the
  host must permit `tool_search` and each tool name. A tool the policy denies is
  never declared, even after it is "loaded".
- **Discover tools at run time.** Groups are fixed when the run starts. A
  server's list change takes effect on the next run (the host refreshes).
- **Unload.** Within a run a loaded tool stays loaded.
- **Reach outside the run.** It holds no credentials and makes no call; the
  tools it carries do.
