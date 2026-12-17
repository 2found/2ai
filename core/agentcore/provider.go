// Provider contracts are owned by core/ai/protocol. These aliases keep existing
// plugin and SDK implementations source-compatible during the engine migration.
package agentcore

import (
	"github.com/2found/2ai/core/ai/protocol"
)

type Role = protocol.Role
type Message = protocol.Message
type ReasoningBlock = protocol.ReasoningBlock
type ContentPart = protocol.ContentPart
type ToolCall = protocol.ToolCall
type ToolSchema = protocol.ToolSchema
type ToolChoice = protocol.ToolChoice
type Usage = protocol.Usage
type ChatRequest = protocol.ChatRequest
type OutputSchema = protocol.OutputSchema
type ChatResponse = protocol.ChatResponse
type ChatDelta = protocol.ChatDelta
type LLMProvider = protocol.LLMProvider
type ProviderError = protocol.ProviderError
type RetryPolicy = protocol.RetryPolicy

const (
	RoleSystem         = protocol.RoleSystem
	RoleUser           = protocol.RoleUser
	RoleAssistant      = protocol.RoleAssistant
	RoleTool           = protocol.RoleTool
	ContentPartText    = protocol.ContentPartText
	ContentPartImage   = protocol.ContentPartImage
	ToolStrictEnabled  = protocol.ToolStrictEnabled
	ToolChoiceDefault  = protocol.ToolChoiceDefault
	ToolChoiceAuto     = protocol.ToolChoiceAuto
	ToolChoiceNone     = protocol.ToolChoiceNone
	ToolChoiceRequired = protocol.ToolChoiceRequired
	ToolChoiceNamed    = protocol.ToolChoiceNamed
)

func DefaultRetryPolicy() RetryPolicy { return protocol.DefaultRetryPolicy() }

func cloneBool(value *bool) *bool {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}
