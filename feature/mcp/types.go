package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/2found/2ai/feature/mcp/oauth"
)

// ProtocolVersion is the revision this client asks for. The client also
// accepts a server that answers with an earlier streamable-HTTP revision.
const ProtocolVersion = "2025-06-18"

var supportedVersions = []string{"2025-06-18", "2025-03-26"}

// ServerInfo is what initialize reported.
type ServerInfo struct {
	ProtocolVersion string
	Name            string
	Version         string
	Instructions    string
	// ListChanged is true when the server announced notifications/tools/list_changed.
	ListChanged bool
}

// ToolAnnotations are the server's hints about a tool. They are hints from an
// untrusted server: show them, never enforce policy from them.
type ToolAnnotations struct {
	Title           string `json:"title,omitempty"`
	ReadOnlyHint    *bool  `json:"readOnlyHint,omitempty"`
	DestructiveHint *bool  `json:"destructiveHint,omitempty"`
	IdempotentHint  *bool  `json:"idempotentHint,omitempty"`
	OpenWorldHint   *bool  `json:"openWorldHint,omitempty"`
}

// Tool is one entry of tools/list.
type Tool struct {
	Name         string           `json:"name"`
	Title        string           `json:"title,omitempty"`
	Description  string           `json:"description,omitempty"`
	InputSchema  map[string]any   `json:"inputSchema"`
	OutputSchema map[string]any   `json:"outputSchema,omitempty"`
	Annotations  *ToolAnnotations `json:"annotations,omitempty"`
}

// Content is one block of a tool result, reduced to text. Binary data (images,
// audio, blobs) is never carried: Text holds a one-line marker with its type
// and size instead.
type Content struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// CallResult is a tools/call result after the size cap.
type CallResult struct {
	Content           []Content
	StructuredContent json.RawMessage
	// IsError is the server's tool-level failure flag; the content explains it.
	IsError bool
	// Truncated reports that text was cut at the client's cap; OmittedBytes
	// counts what was dropped. The text itself ends with a marker line.
	Truncated    bool
	OmittedBytes int
}

// Text joins the content blocks. When the server sent only structured content
// it is the compact JSON of that content.
func (r *CallResult) Text() string {
	var parts []string
	for _, c := range r.Content {
		if c.Text != "" {
			parts = append(parts, c.Text)
		}
	}
	if len(parts) == 0 && len(r.StructuredContent) > 0 {
		return string(r.StructuredContent)
	}
	return strings.Join(parts, "\n")
}

// wire result shape, decoded then reduced.
type wireResult struct {
	Content []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		MIMEType string `json:"mimeType"`
		Data     string `json:"data"`
		URI      string `json:"uri"`
		Name     string `json:"name"`
		Resource *struct {
			URI      string `json:"uri"`
			MIMEType string `json:"mimeType"`
			Text     string `json:"text"`
			Blob     string `json:"blob"`
		} `json:"resource"`
	} `json:"content"`
	StructuredContent json.RawMessage `json:"structuredContent"`
	IsError           bool            `json:"isError"`
}

// reduce converts a wire result to a CallResult holding at most max bytes of
// text; the marker for a cut is not counted against max.
func (w wireResult) reduce(max int) *CallResult {
	out := &CallResult{StructuredContent: w.StructuredContent, IsError: w.IsError}
	budget := max
	add := func(kind, text string) {
		if text == "" {
			return
		}
		if len(text) > budget {
			cut := truncateUTF8(text, budget)
			out.OmittedBytes += len(text) - len(cut)
			out.Truncated = true
			text, budget = cut, 0
		} else {
			budget -= len(text)
		}
		out.Content = append(out.Content, Content{Type: kind, Text: text})
	}
	for _, c := range w.Content {
		switch c.Type {
		case "text":
			add("text", c.Text)
		case "image", "audio":
			add("text", fmt.Sprintf("[%s %s: %d bytes of data not included]", c.Type, c.MIMEType, base64Len(c.Data)))
		case "resource_link":
			add("text", fmt.Sprintf("[resource link: %s %s]", c.Name, c.URI))
		case "resource":
			switch {
			case c.Resource == nil:
			case c.Resource.Text != "":
				add("text", c.Resource.Text)
			case c.Resource.Blob != "":
				add("text", fmt.Sprintf("[resource %s %s: %d bytes of data not included]", c.Resource.URI, c.Resource.MIMEType, base64Len(c.Resource.Blob)))
			}
		default:
			add("text", fmt.Sprintf("[unsupported content type %q]", c.Type))
		}
	}
	if len(out.StructuredContent) > budget && budget >= 0 && len(out.Content) == 0 {
		// Structured-only result: bound the JSON text the same way.
		cut := truncateUTF8(string(out.StructuredContent), budget)
		if len(cut) < len(out.StructuredContent) {
			out.OmittedBytes += len(out.StructuredContent) - len(cut)
			out.Truncated = true
			out.Content = append(out.Content, Content{Type: "text", Text: cut})
			out.StructuredContent = nil
		}
	}
	if out.Truncated {
		out.Content = append(out.Content, Content{Type: "text", Text: fmt.Sprintf("[truncated: %d more bytes omitted by the MCP client]", out.OmittedBytes)})
	}
	return out
}

func base64Len(s string) int { return len(s) * 3 / 4 }

func truncateUTF8(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// --- errors ----------------------------------------------------------------

// ErrUnauthorized matches every *AuthError with errors.Is.
var ErrUnauthorized = errors.New("mcp: unauthorized")

// ErrResponseTooLarge reports a response body past Config.MaxResponseBytes.
var ErrResponseTooLarge = errors.New("mcp: response too large")

// ErrListenUnsupported reports that the server offers no server-to-client stream.
var ErrListenUnsupported = errors.New("mcp: server has no listen stream")

// AuthError is a 401 (or 403) from the server. The host acts on it: refresh or
// re-run the OAuth flow using Challenge.ResourceMetadata, then retry. Inside a
// run it reaches the model as an ordinary tool error.
type AuthError struct {
	Status          int
	WWWAuthenticate string
	Challenge       oauth.BearerChallenge
}

func (e *AuthError) Error() string {
	msg := fmt.Sprintf("mcp: server requires authorization (HTTP %d)", e.Status)
	if e.Challenge.Error != "" {
		msg += ": " + e.Challenge.Error
	}
	return msg
}

// Is makes errors.Is(err, ErrUnauthorized) true.
func (e *AuthError) Is(target error) bool { return target == ErrUnauthorized }

// RPCError is a JSON-RPC error object from the server.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string { return fmt.Sprintf("mcp: server error %d: %s", e.Code, e.Message) }

// HTTPError is an unexpected HTTP status; Body is a short excerpt.
type HTTPError struct {
	Status int
	Body   string
}

func (e *HTTPError) Error() string {
	if e.Body == "" {
		return fmt.Sprintf("mcp: HTTP %d", e.Status)
	}
	return fmt.Sprintf("mcp: HTTP %d: %s", e.Status, e.Body)
}
