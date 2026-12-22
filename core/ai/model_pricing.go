package ai

import (
	"regexp"
	"strings"

	"github.com/2found/2ai/core/ai/protocol"
)

// ModelPrice is the per-million-token price of a model, in USD. Providers quote
// input and output tokens separately, so we keep them separate and let the
// caller weigh them by the run's actual usage. Cache-read/write rates are
// optional: when left zero they derive from InputPerM by the standard provider
// multipliers (a cache hit is far cheaper than fresh input; an Anthropic cache
// write carries a small premium), so the default table stays terse while cache
// cost is still priced honestly.
type ModelPrice struct {
	InputPerM  float64 `json:"input_per_m"`  // USD per 1M input tokens
	OutputPerM float64 `json:"output_per_m"` // USD per 1M output tokens
	// CacheReadPerM / CacheWritePerM are optional explicit cache rates; zero means
	// "derive from InputPerM" (see Cost).
	CacheReadPerM  float64 `json:"cache_read_per_m,omitempty"`
	CacheWritePerM float64 `json:"cache_write_per_m,omitempty"`
	// CacheWrite1hPerM prices Anthropic's 1-hour cache writes; zero derives it
	// from InputPerM. CacheWritePerM then prices only the 5-minute remainder.
	CacheWrite1hPerM float64 `json:"cache_write_1h_per_m,omitempty"`
	// LongContext prices a request whose whole input (cache reads and writes
	// included) is larger than its threshold; nil is a flat price.
	LongContext *LongContextPrice `json:"long_context,omitempty"`
}

// LongContextPrice is the rate every token of a request bills at once its
// input passes AboveTokens. Zero cache rates derive from InputPerM.
type LongContextPrice struct {
	AboveTokens    int     `json:"above_tokens"`
	InputPerM      float64 `json:"input_per_m"`
	OutputPerM     float64 `json:"output_per_m"`
	CacheReadPerM  float64 `json:"cache_read_per_m,omitempty"`
	CacheWritePerM float64 `json:"cache_write_per_m,omitempty"`
}

// above adds the long-context price vendors quote as a multiple of the list
// price: input times the input, cache read and cache write rates, output times
// the output rate.
func (mp ModelPrice) above(tokens int, input, output float64) ModelPrice {
	read, write := mp.cacheRates()
	mp.LongContext = &LongContextPrice{AboveTokens: tokens, InputPerM: mp.InputPerM * input, OutputPerM: mp.OutputPerM * output, CacheReadPerM: read * input, CacheWritePerM: write * input}
	return mp
}

// Default cache multipliers applied to InputPerM when a model has no explicit
// cache rate. A cache hit bills at a fraction of fresh input; an Anthropic cache
// write bills at a small premium over it (5-minute TTL) or double it (1-hour
// TTL). List prices drift, so these are honest defaults, not guarantees —
// override per model via CacheReadPerM/CacheWritePerM/CacheWrite1hPerM.
const (
	defaultCacheReadMultiplier    = 0.10
	defaultCacheWriteMultiplier   = 1.25
	defaultCacheWrite1hMultiplier = 2.0
)

// Pricing maps a model name to its price. Lookup is exact first, then by longest
// matching prefix, so a table keyed on a family ("gpt-4o", "claude-3-5-sonnet")
// still prices a dated or suffixed variant ("gpt-4o-2024-08-06"). A later
// version ("claude-opus-5-7" against "claude-opus-5") is another model with its
// own price, never a variant: it stays unpriced until it has an entry. A model with
// no entry prices at zero — the cost field stays an honest 0 rather than a guess.
type Pricing map[string]ModelPrice

// Cost weighs a usage record against the model's price, and reports whether the
// model was actually found in the table. The second return is load-bearing: an
// unknown model must never be mistaken for a genuinely free one. A caller that
// discards it and treats the float as gospel reproduces the bug this type
// exists to prevent — a model with no entry silently billing as "$0.00 spent"
// instead of "we don't know what this cost." Cache-read and cache-write tokens
// are priced as their own categories (so a long run whose stable prefix is
// served from cache is billed at the discounted rate, not the full input rate);
// absent explicit cache rates they derive from InputPerM by the standard
// multipliers. Reasoning tokens are part of OutputTokens and bill with them;
// 1-hour cache writes are the CacheWrite1hTokens subset of CacheWriteTokens.
// A usage record may sum many requests, so it cannot say which of them passed a
// long-context threshold: Cost prices at the base rates. The native client
// prices each request, LongContext included.
func (p Pricing) Cost(model string, u protocol.Usage) (float64, bool) {
	mp, ok := p.lookup(model)
	if !ok {
		return 0, false
	}
	readPerM, writePerM := mp.cacheRates()
	longPerM := mp.CacheWrite1hPerM
	if longPerM == 0 {
		longPerM = mp.InputPerM * defaultCacheWrite1hMultiplier
	}
	long := min(max(u.CacheWrite1hTokens, 0), u.CacheWriteTokens)
	return float64(u.InputTokens)/1e6*mp.InputPerM +
		float64(u.OutputTokens)/1e6*mp.OutputPerM +
		float64(u.CacheReadTokens)/1e6*readPerM +
		float64(u.CacheWriteTokens-long)/1e6*writePerM +
		float64(long)/1e6*longPerM, true
}

// cacheRates resolves the cache-read and 5-minute cache-write rates, deriving
// an unset one from InputPerM by the default multipliers.
func (mp ModelPrice) cacheRates() (read, write float64) {
	read, write = mp.CacheReadPerM, mp.CacheWritePerM
	if read == 0 {
		read = mp.InputPerM * defaultCacheReadMultiplier
	}
	if write == 0 {
		write = mp.InputPerM * defaultCacheWriteMultiplier
	}
	return read, write
}

// listPricedVendors are the first-party APIs that bill the DefaultPricing list
// rates. A gateway, router or subscription account serving the same model id
// bills on its own terms, so its models stay unpriced rather than guessed.
var listPricedVendors = map[string]bool{"openai": true, VendorOpenAIResponses: true, "anthropic": true, "google": true, "deepseek": true}

// listCost is the native model "cost" metadata for a model a first-party API
// serves: its DefaultPricing rates, or empty (unpriced) when the vendor or the
// model has no list price.
func listCost(vendor, model string) map[string]any {
	if !listPricedVendors[vendor] {
		return map[string]any{}
	}
	mp, ok := DefaultPricing().lookup(model)
	if !ok {
		return map[string]any{}
	}
	return hostCost(mp)
}

// hostCost is the native model "cost" metadata for a price a host named: its
// rates, with the cache rates derived from the input rate when left zero, and
// its long-context price as the tier the native client picks per request.
func hostCost(mp ModelPrice) map[string]any {
	cost := nativeRates(mp)
	if long := mp.LongContext; long != nil {
		tier := nativeRates(ModelPrice{InputPerM: long.InputPerM, OutputPerM: long.OutputPerM, CacheReadPerM: long.CacheReadPerM, CacheWritePerM: long.CacheWritePerM})
		tier["inputTokensAbove"] = long.AboveTokens
		cost["tiers"] = []any{tier}
	}
	return cost
}

func nativeRates(mp ModelPrice) map[string]any {
	read, write := mp.cacheRates()
	return map[string]any{"input": mp.InputPerM, "output": mp.OutputPerM, "cacheRead": read, "cacheWrite": write}
}

// laterVersion is what follows a family key in the id of another version of
// it: ".1" or "-6", but not a date ("-20250514", "-2024-08-06") or a revision
// ("-001").
var laterVersion = regexp.MustCompile(`^[.-]\d{1,2}(\D|$)`)

// lookup resolves a model to a price: exact match, else the longest key that is
// a prefix of the model name (case-insensitive) and not an earlier version of it.
func (p Pricing) lookup(model string) (ModelPrice, bool) {
	if mp, ok := p[model]; ok {
		return mp, true
	}
	name := strings.ToLower(strings.TrimSpace(model))
	var best string
	for key := range p {
		k := strings.ToLower(key)
		if strings.HasPrefix(name, k) && len(k) > len(best) && !laterVersion.MatchString(name[len(k):]) {
			best = key
		}
	}
	if best == "" {
		return ModelPrice{}, false
	}
	return p[best], true
}

// DefaultPricing is the built-in price table (USD per 1M tokens), keyed by model
// family so dated variants resolve by prefix. These are standard-tier list
// prices and drift; they are a code-defined default. A native candidate on a
// first-party API carries them as its model cost (see listCost); a host that
// bills differently supplies its own model metadata.
//
// Each vendor's own price page was read on 2026-12-22. An entry marked
// "catalog" is no longer on that page and comes from oh-my-pi's model catalog
// of the same day. The model-catalog skill keeps the table current.
func DefaultPricing() Pricing {
	return Pricing{
		// OpenAI — developers.openai.com/api/docs/pricing. From GPT-5.4 on, a
		// request above 272k input bills input and cache at twice the rate and
		// output at 1.5 times. Cached input is 5% of input from GPT-6.1 on, 10%
		// for GPT-5 and 6.0; GPT-4.x and the o-series have their own.
		"gpt-4o-mini":        {InputPerM: 0.15, OutputPerM: 0.60, CacheReadPerM: 0.075},
		"gpt-4o":             {InputPerM: 2.50, OutputPerM: 10.00, CacheReadPerM: 1.25},
		"gpt-4.1-mini":       {InputPerM: 0.40, OutputPerM: 1.60, CacheReadPerM: 0.10},
		"gpt-4.1-nano":       {InputPerM: 0.10, OutputPerM: 0.40, CacheReadPerM: 0.025}, // catalog
		"gpt-4.1":            {InputPerM: 2.00, OutputPerM: 8.00, CacheReadPerM: 0.50},
		"o4-mini":            {InputPerM: 1.10, OutputPerM: 4.40, CacheReadPerM: 0.275}, // catalog
		"o3-mini":            {InputPerM: 1.10, OutputPerM: 4.40, CacheReadPerM: 0.55},  // catalog
		"gpt-5":              {InputPerM: 1.25, OutputPerM: 10.00},                      // catalog
		"gpt-5-mini":         {InputPerM: 0.25, OutputPerM: 2.00},                       // catalog
		"gpt-5-nano":         {InputPerM: 0.05, OutputPerM: 0.40},                       // catalog
		"gpt-5-pro":          {InputPerM: 15.00, OutputPerM: 120.00},                    // catalog
		"gpt-5.1":            {InputPerM: 1.25, OutputPerM: 10.00},
		"gpt-5.1-codex-mini": {InputPerM: 0.25, OutputPerM: 2.00}, // catalog
		"gpt-5.2":            {InputPerM: 1.75, OutputPerM: 14.00},
		"gpt-5.2-pro":        {InputPerM: 21.00, OutputPerM: 168.00},
		"gpt-5.3":            {InputPerM: 1.75, OutputPerM: 14.00},
		"gpt-5.4":            ModelPrice{InputPerM: 2.50, OutputPerM: 15.00}.above(272_000, 2, 1.5),
		"gpt-5.4-mini":       {InputPerM: 0.75, OutputPerM: 4.50},
		"gpt-5.4-nano":       {InputPerM: 0.20, OutputPerM: 1.25},
		"gpt-5.4-pro":        ModelPrice{InputPerM: 30.00, OutputPerM: 180.00}.above(272_000, 2, 1.5),
		"gpt-5.5":            ModelPrice{InputPerM: 5.00, OutputPerM: 30.00}.above(272_000, 2, 1.5),
		"gpt-5.5-pro":        ModelPrice{InputPerM: 30.00, OutputPerM: 180.00}.above(272_000, 2, 1.5),
		"gpt-5.5-cyber":      {InputPerM: 12.50, OutputPerM: 75.00},
		"gpt-5.6":            ModelPrice{InputPerM: 5.00, OutputPerM: 30.00}.above(272_000, 2, 1.5), // the bare id is Sol
		"gpt-5.6-terra":      ModelPrice{InputPerM: 2.00, OutputPerM: 12.00}.above(272_000, 2, 1.5),
		"gpt-5.6-luna":       ModelPrice{InputPerM: 0.20, OutputPerM: 1.20}.above(272_000, 2, 1.5),
		"gpt-5.6-cyber":      {InputPerM: 12.50, OutputPerM: 75.00},
		"gpt-6-astra":        ModelPrice{InputPerM: 10.00, OutputPerM: 50.00}.above(272_000, 2, 1.5),
		"gpt-6-sol":          ModelPrice{InputPerM: 2.00, OutputPerM: 10.00}.above(272_000, 2, 1.5),
		"gpt-6-luna":         ModelPrice{InputPerM: 0.10, OutputPerM: 0.50}.above(272_000, 2, 1.5),
		"gpt-6-cyber":        ModelPrice{InputPerM: 20.00, OutputPerM: 100.00}.above(272_000, 2, 1.5),
		"gpt-6.1-sol":        ModelPrice{InputPerM: 2.00, OutputPerM: 10.00, CacheReadPerM: 0.10}.above(272_000, 2, 1.5),
		"gpt-6.1-terra":      ModelPrice{InputPerM: 1.00, OutputPerM: 5.00, CacheReadPerM: 0.05}.above(272_000, 2, 1.5),
		"gpt-6.2-sol":        ModelPrice{InputPerM: 2.00, OutputPerM: 10.00, CacheReadPerM: 0.10}.above(272_000, 2, 1.5),
		"gpt-6.2-astra":      ModelPrice{InputPerM: 8.00, OutputPerM: 40.00, CacheReadPerM: 0.40}.above(272_000, 2, 1.5),
		"gpt-6.2-cyber":      ModelPrice{InputPerM: 40.00, OutputPerM: 200.00, CacheReadPerM: 2.00}.above(272_000, 2, 1.5),
		"gpt-6.3-astra":      ModelPrice{InputPerM: 8.00, OutputPerM: 40.00, CacheReadPerM: 0.40}.above(272_000, 2, 1.5),

		// Anthropic — platform.claude.com/docs/en/about-claude/pricing. A cache
		// read is 10% of input, 5% on Opus and Sonnet 5.5 and later, 2.5% on
		// Fable and Mythos 5.1 and later. Only Haiku 5.5 has a long-context price.
		// Retired models stay for the traces that name them.
		"claude-3-haiku":    {InputPerM: 0.25, OutputPerM: 1.25},
		"claude-3-5-haiku":  {InputPerM: 0.80, OutputPerM: 4.00},
		"claude-3-5-sonnet": {InputPerM: 3.00, OutputPerM: 15.00},
		"claude-3-7-sonnet": {InputPerM: 3.00, OutputPerM: 15.00},
		"claude-haiku-4-5":  {InputPerM: 1.00, OutputPerM: 5.00},
		"claude-haiku-5-5":  ModelPrice{InputPerM: 0.10, OutputPerM: 0.50}.above(100_000, 5, 5),
		"claude-sonnet-4":   {InputPerM: 3.00, OutputPerM: 15.00},
		"claude-sonnet-4-5": {InputPerM: 3.00, OutputPerM: 15.00},
		"claude-sonnet-4-6": {InputPerM: 3.00, OutputPerM: 15.00},
		"claude-sonnet-5":   {InputPerM: 2.00, OutputPerM: 10.00}, // the launch price became the list price
		"claude-sonnet-5-5": {InputPerM: 2.00, OutputPerM: 10.00, CacheReadPerM: 0.10},
		"claude-sonnet-5-6": {InputPerM: 2.00, OutputPerM: 10.00, CacheReadPerM: 0.10},
		"claude-opus-4":     {InputPerM: 15.00, OutputPerM: 75.00},
		"claude-opus-4-1":   {InputPerM: 15.00, OutputPerM: 75.00},
		"claude-opus-4-5":   {InputPerM: 5.00, OutputPerM: 25.00},
		"claude-opus-4-6":   {InputPerM: 5.00, OutputPerM: 25.00},
		"claude-opus-4-7":   {InputPerM: 5.00, OutputPerM: 25.00},
		"claude-opus-4-8":   {InputPerM: 5.00, OutputPerM: 25.00},
		"claude-opus-5":     {InputPerM: 5.00, OutputPerM: 25.00},
		"claude-opus-5-5":   {InputPerM: 4.00, OutputPerM: 20.00, CacheReadPerM: 0.20},
		"claude-opus-5-6":   {InputPerM: 4.00, OutputPerM: 20.00, CacheReadPerM: 0.20},
		"claude-fable-5":    {InputPerM: 10.00, OutputPerM: 50.00},
		"claude-fable-5-1":  {InputPerM: 10.00, OutputPerM: 50.00, CacheReadPerM: 0.25},
		"claude-fable-5-2":  {InputPerM: 8.00, OutputPerM: 40.00, CacheReadPerM: 0.20},
		"claude-mythos-5":   {InputPerM: 10.00, OutputPerM: 50.00},
		"claude-mythos-5-1": {InputPerM: 10.00, OutputPerM: 50.00, CacheReadPerM: 0.25},
		"claude-mythos-5-2": {InputPerM: 8.00, OutputPerM: 40.00, CacheReadPerM: 0.20},

		// DeepSeek — api-docs.deepseek.com/quick_start/pricing. These are the
		// PEAK rates (01:00-04:00 and 06:00-10:00 UTC on weekdays); every other
		// hour bills at half, so a table that cannot see the clock prices at the
		// ceiling rather than under-reporting spend. DeepSeek bills a cache miss as
		// plain input and has no cache-write premium. "deepseek-flash" is the
		// current alias; the legacy "deepseek-v4-flash" names, vision-exp included,
		// are served by the same model at the same price.
		"deepseek-flash":      {InputPerM: 0.30, OutputPerM: 1.20, CacheReadPerM: 0.006, CacheWritePerM: 0.30},
		"deepseek-v4-flash":   {InputPerM: 0.30, OutputPerM: 1.20, CacheReadPerM: 0.006, CacheWritePerM: 0.30},
		"deepseek-v4.1-flash": {InputPerM: 0.30, OutputPerM: 1.20, CacheReadPerM: 0.006, CacheWritePerM: 0.30},
		"deepseek-v4-pro":     {InputPerM: 1.32, OutputPerM: 3.96, CacheReadPerM: 0.044, CacheWritePerM: 1.32},

		// Google — ai.google.dev/gemini-api/docs/pricing. Gemini 3.6 and 3.8
		// Flash bill at half these rates through 2026-12-31; the table holds the
		// price from 2027-01-01, not a promotion that ends. Gemini 4 starts to
		// charge cache writes (1.25 times input, the derived rate) on 2027-01-12.
		"gemini-2.0-flash":      {InputPerM: 0.10, OutputPerM: 0.40, CacheReadPerM: 0.025}, // catalog
		"gemini-2.5-flash":      {InputPerM: 0.30, OutputPerM: 2.50},                       // served by 3.5 Flash-Lite
		"gemini-2.5-flash-lite": {InputPerM: 0.10, OutputPerM: 0.40},
		"gemini-2.5-pro":        {InputPerM: 1.50, OutputPerM: 7.50}, // served by 3.8 Flash
		"gemini-3-flash":        {InputPerM: 0.50, OutputPerM: 3.00},
		"gemini-3-pro":          ModelPrice{InputPerM: 2.00, OutputPerM: 12.00}.above(200_000, 2, 1.5), // catalog
		"gemini-3.1-flash-lite": {InputPerM: 0.25, OutputPerM: 1.50},
		"gemini-3.1-pro":        ModelPrice{InputPerM: 2.00, OutputPerM: 12.00}.above(200_000, 2, 1.5),
		"gemini-3.5-flash":      {InputPerM: 1.50, OutputPerM: 9.00}, // catalog
		"gemini-3.5-flash-lite": {InputPerM: 0.30, OutputPerM: 2.50},
		"gemini-3.6-flash":      {InputPerM: 1.50, OutputPerM: 7.50},
		"gemini-3.7-flash":      {InputPerM: 1.50, OutputPerM: 7.50}, // catalog
		"gemini-3.8-flash":      {InputPerM: 1.50, OutputPerM: 7.50},
		"gemini-4-argon":        {InputPerM: 4.00, OutputPerM: 20.00, CacheReadPerM: 0.20}, // served by Carbon at its price
		"gemini-4-carbon":       {InputPerM: 4.00, OutputPerM: 20.00, CacheReadPerM: 0.20},
		"gemini-4-neon":         {InputPerM: 3.00, OutputPerM: 15.00, CacheReadPerM: 0.15},
		"gemini-4-hydrogen":     {InputPerM: 1.50, OutputPerM: 7.50, CacheReadPerM: 0.075},
		"gemini-helium":         {InputPerM: 1.50, OutputPerM: 7.50, CacheReadPerM: 0.075},
	}
}
