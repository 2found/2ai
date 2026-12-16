# mcp

A client for MCP servers over streamable HTTP (revision 2025-06-18; servers that
answer 2025-03-26 are accepted), plus the pure OAuth 2.1 helpers a host drives to
connect a user to a protected server (`feature/mcp/oauth`). stdio servers are not
supported.

The host owns the URL, the HTTP client (use one that refuses private addresses),
credentials, redirect handling and token storage. This package stores nothing and
serves no route.

## Client

```go
c, _ := mcp.New(mcp.Config{URL: url, HTTPClient: guarded, Token: source})
tools, _ := c.ListTools(ctx)               // follows pagination, clears Stale
res, _ := c.CallTool(ctx, "search", args)  // IsError is the server's tool failure
```

- `initialize` negotiates the version, keeps `Mcp-Session-Id` and sends
  `MCP-Protocol-Version` afterwards; every method initializes on first use. A 404
  on a live session initializes again and retries once.
- Responses may be JSON or an SSE stream; notifications inside a stream are
  handled, and the response is matched by id.
- `notifications/tools/list_changed` marks `Stale()`; `Listen(ctx)` opens the
  server stream for hosts that want it live (`ErrListenUnsupported` on 405).
- A tool result's text is capped at `MaxResultBytes` (default 256 KiB), cut on a
  character boundary and ended with `[truncated: N more bytes omitted by the MCP
  client]`. Images and blobs are replaced by a one-line marker. A response body
  past `MaxResponseBytes` (default 8 MiB) fails with `ErrResponseTooLarge`.
- `RequestTimeout` (default 60 s) bounds each request including its stream; the
  caller's context cancels it.
- The client declares no capabilities. A server `ping` is answered; any other
  server request gets "method not found".

### Authorization

`TokenSource.Token(ctx)` supplies the bearer for each request. A 401 or 403
becomes `*AuthError` (`errors.Is(err, mcp.ErrUnauthorized)`), carrying the parsed
`WWW-Authenticate` challenge (`Challenge.ResourceMetadata`, `Scope`, `Error`). If
the source also implements `Refresher`, the client refreshes once and retries a
401 before reporting it. Static headers (`Config.Headers`) are for host-injected
keys; they never come from model input.

## Server and agent tools

`mcp.Server` keeps a tool snapshot (`Refresh`, `Tools`, `Stale`, `Loaded`) and
`AgentTools(name mcp.NameFunc)` adapts it to `agentcore.Tool` values. The host's
`NameFunc` fixes each op id (the name the model calls and the policy grants).
Failures are tool errors: an authorization failure keeps the `*AuthError`
(`errors.Is` holds) and says to reconnect, a server that is down says so, and a
server-side failure returns the server's text. Results are marked
`ExternalContentTool`; a tool with `readOnlyHint` may run in parallel. Annotations
are the server's hints and are never policy.

To defer the tools behind `tool_search` use
[`compose/mcptools`](../../compose/mcptools/README.md).

## `oauth`

Pure functions over the host's HTTP client:

| Step | API |
| --- | --- |
| Read a challenge | `ParseChallenge(header)` |
| Resource metadata (RFC 9728) | `Client.DiscoverProtectedResource(ctx, resourceURL, metadataURL)` |
| Authorization server metadata (RFC 8414, OIDC fallback) | `Client.DiscoverAuthorizationServer(ctx, issuer)`, `SupportsS256()` |
| PKCE S256 (RFC 7636) | `NewVerifier()`, `Challenge(verifier)`, `NewState()` |
| Dynamic client registration (RFC 7591) | `Client.Register(ctx, endpoint, RegistrationRequest)` |
| Authorize URL | `BuildAuthorizeURL(AuthorizeParams)` (always `S256`, optional `resource`) |
| Code and refresh exchange | `Client.ExchangeCode`, `Client.Refresh`, `Token.Expired`, `IsInvalidGrant` |

Metadata whose `resource` or `issuer` differs from the one asked for is refused;
every response is capped at 1 MiB. The host keeps the verifier and state until
its redirect arrives, stores tokens, and calls `Refresh` from its `TokenSource`.

## What it cannot do

- Run stdio servers, or serve a redirect, store a token or a client registration.
- Resume an interrupted SSE stream (`Last-Event-ID`); the request fails and the
  caller retries.
- Make the server trustworthy: results and annotations are untrusted data.
