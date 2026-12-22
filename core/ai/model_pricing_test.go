package ai

import (
	"math"
	"testing"

	"github.com/2found/2ai/core/ai/protocol"
)

// TestPricingChargesCacheTokensSeparately verifies cache reads bill at the
// discounted rate and cache writes at the premium, instead of the full input
// rate — the whole point of the long-session caching steal.
func TestPricingChargesCacheTokensSeparately(t *testing.T) {
	p := Pricing{"m": {InputPerM: 10, OutputPerM: 30}}

	full, priced := p.Cost("m", protocol.Usage{InputTokens: 1_000_000})
	if full != 10 || !priced {
		t.Fatalf("full input cost = %v priced=%v, want 10 true", full, priced)
	}
	// A million cache-read tokens must cost a fraction of a million fresh ones.
	read, _ := p.Cost("m", protocol.Usage{CacheReadTokens: 1_000_000})
	if read != 10*defaultCacheReadMultiplier {
		t.Fatalf("cache-read cost = %v, want %v", read, 10*defaultCacheReadMultiplier)
	}
	// Cache writes carry a small premium over fresh input.
	write, _ := p.Cost("m", protocol.Usage{CacheWriteTokens: 1_000_000})
	if write != 10*defaultCacheWriteMultiplier {
		t.Fatalf("cache-write cost = %v, want %v", write, 10*defaultCacheWriteMultiplier)
	}
	// Explicit cache rates override the derived defaults.
	pe := Pricing{"m": {InputPerM: 10, OutputPerM: 30, CacheReadPerM: 0.5}}
	if got, _ := pe.Cost("m", protocol.Usage{CacheReadTokens: 1_000_000}); got != 0.5 {
		t.Fatalf("explicit cache-read cost = %v, want 0.5", got)
	}
}

func TestPricingCost(t *testing.T) {
	p := Pricing{"gpt-4o": {InputPerM: 2.50, OutputPerM: 10.00}}

	// 1M input + 1M output at the listed price.
	got, priced := p.Cost("gpt-4o", protocol.Usage{InputTokens: 1_000_000, OutputTokens: 1_000_000})
	if want := 12.50; got != want || !priced {
		t.Fatalf("exact: got %v priced=%v want %v true", got, priced, want)
	}
	// Prefix match: a dated variant resolves to the family price.
	if got, priced := p.Cost("gpt-4o-2024-08-06", protocol.Usage{InputTokens: 1_000_000}); got != 2.50 || !priced {
		t.Fatalf("prefix: got %v priced=%v want 2.50 true", got, priced)
	}
	// Unknown model prices at zero AND reports itself unpriced — a caller must
	// not mistake this for a genuinely free call.
	if got, priced := p.Cost("mystery-model", protocol.Usage{InputTokens: 1_000_000}); got != 0 || priced {
		t.Fatalf("unknown: got %v priced=%v want 0 false", got, priced)
	}
}

// DeepSeek's flash alias and its legacy names are priced, so a DeepSeek run's
// ledger reports what it spent instead of an unpriced $0.
func TestDefaultPricingCoversDeepSeek(t *testing.T) {
	p := DefaultPricing()
	usage := protocol.Usage{InputTokens: 1_000_000, CacheReadTokens: 1_000_000, OutputTokens: 1_000_000}
	for _, model := range []string{"deepseek-flash", "deepseek-v4-flash", "deepseek-v4-flash-vision-exp", "deepseek-v4.1-flash"} {
		got, priced := p.Cost(model, usage)
		if want := 0.30 + 0.006 + 1.20; !priced || got < want-1e-9 || got > want+1e-9 {
			t.Fatalf("%s: cost %v priced=%v, want %v true", model, got, priced, want)
		}
	}
	if got, priced := p.Cost("deepseek-v4-pro", protocol.Usage{OutputTokens: 1_000_000}); !priced || got != 3.96 {
		t.Fatalf("deepseek-v4-pro: cost %v priced=%v, want 3.96 true", got, priced)
	}
	// No cache-write premium: DeepSeek bills a miss as plain input.
	if got, _ := p.Cost("deepseek-flash", protocol.Usage{CacheWriteTokens: 1_000_000}); got != 0.30 {
		t.Fatalf("deepseek-flash cache write = %v, want 0.30", got)
	}
}

// A family key prices its dated and suffixed variants, never a later version:
// Opus 5.5 was billed at Opus 5's rates until it had its own entry, and nothing
// said so. An unlisted version is unpriced instead.
func TestPricingNeverPricesALaterVersionByItsFamily(t *testing.T) {
	p := Pricing{"claude-opus-5": {InputPerM: 5, OutputPerM: 25}, "gpt-5": {InputPerM: 1.25, OutputPerM: 10}, "gemini-2.0-flash": {InputPerM: 0.1, OutputPerM: 0.4}}
	usage := protocol.Usage{InputTokens: 1_000_000}
	for _, model := range []string{"claude-opus-5-20260801", "Claude-Opus-5", "gpt-5-2025-08-07", "gpt-5-codex", "gemini-2.0-flash-001"} {
		if _, priced := p.Cost(model, usage); !priced {
			t.Errorf("%s: unpriced, want its family's price", model)
		}
	}
	for _, model := range []string{"claude-opus-5-7", "claude-opus-5-10", "claude-opus-5-7-20270101", "gpt-5.7", "gpt-5.7-sol"} {
		if got, priced := p.Cost(model, usage); priced {
			t.Errorf("%s: priced %v by an earlier version", model, got)
		}
	}
}

// One model per price shape of the current vendor pages (2026-12-22): input,
// output and cache read.
func TestDefaultPricingCurrentModels(t *testing.T) {
	p := DefaultPricing()
	for model, want := range map[string][3]float64{
		"claude-opus-5-6": {4, 20, 0.20}, "claude-opus-5": {5, 25, 0.50}, "claude-sonnet-5-6": {2, 10, 0.10},
		"claude-sonnet-5": {2, 10, 0.20}, "claude-haiku-5-5": {0.10, 0.50, 0.01}, "claude-fable-5-2": {8, 40, 0.20},
		"claude-fable-5-1": {10, 50, 0.25}, "claude-opus-4-20250514": {15, 75, 1.50},
		"gpt-6.3-astra": {8, 40, 0.40}, "gpt-6.2-sol": {2, 10, 0.10}, "gpt-6-sol": {2, 10, 0.20}, "gpt-6-luna": {0.10, 0.50, 0.01},
		"gpt-5.6-sol": {5, 30, 0.50}, "gpt-5.5-pro": {30, 180, 3}, "gpt-5.3-codex": {1.75, 14, 0.175}, "gpt-4o-2024-08-06": {2.50, 10, 1.25},
		"gemini-4-carbon": {4, 20, 0.20}, "gemini-helium": {1.50, 7.50, 0.075}, "gemini-3.8-flash": {1.50, 7.50, 0.15}, "gemini-3.1-pro-preview": {2, 12, 0.20},
	} {
		for i, usage := range []protocol.Usage{{InputTokens: 1_000_000}, {OutputTokens: 1_000_000}, {CacheReadTokens: 1_000_000}} {
			if got, priced := p.Cost(model, usage); !priced || math.Abs(got-want[i]) > 1e-9 {
				t.Errorf("%s: rate %d = %v priced=%v, want %v", model, i, got, priced, want[i])
			}
		}
	}
}

// A price with a long-context step must sit at the size the host summarizes
// before, or the two tables disagree on where a model gets dearer.
func TestLongContextPriceMatchesTheThreshold(t *testing.T) {
	for model, mp := range DefaultPricing() {
		if mp.LongContext != nil && mp.LongContext.AboveTokens != LongContextThresholdFor("", model) {
			t.Errorf("%s: price step at %d, threshold %d", model, mp.LongContext.AboveTokens, LongContextThresholdFor("", model))
		}
	}
}
