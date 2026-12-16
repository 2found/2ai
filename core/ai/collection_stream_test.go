package ai

import (
	"testing"

	"github.com/2found/2ai/core/ai/protocol"
)

// Collection satisfies protocol.LLMProvider so it can be handed to the loop
// directly. Both identity methods are part of that contract: the loop uses
// SupportsTools to decide whether to advertise a toolset at all.
func TestCollection_SatisfiesTheProviderIdentityContract(t *testing.T) {
	var _ protocol.LLMProvider = NewCollection()
	col := NewCollection()
	if col.Name() != "collection" {
		t.Fatalf("Name() = %q, want collection", col.Name())
	}
	if !col.SupportsTools() {
		t.Fatal("SupportsTools() = false; the loop would drop the toolset")
	}
}

// A rotated BYO token must reach the Anthropic wire, same as the OpenAI one —
// this is the protocol.KeyUpdater contract the loop calls between turns.
func TestAnthropicProvider_UpdateAPIKey(t *testing.T) {
	p := NewAnthropicProvider("old", "")
	var _ protocol.KeyUpdater = p

	p.UpdateAPIKey("new")
	if p.APIKey != "new" {
		t.Fatalf("APIKey = %q, want new", p.APIKey)
	}
	// An empty key is a no-op; treating it as a set would leave the provider
	// unauthenticated after a failed refresh.
	p.UpdateAPIKey("")
	if p.APIKey != "new" {
		t.Fatalf("empty update erased the key: %q", p.APIKey)
	}
}
