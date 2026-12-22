package ai

import (
	"encoding/json"
	"math"
	"testing"
)

// A native candidate on a first-party API carries its list price, so a run's
// usage is priced (PricingSource "model") instead of reported as an unknown $0.
// A gateway serving the same model id stays unpriced.
func TestNativeCandidateCarriesTheListPrice(t *testing.T) {
	cost := func(t *testing.T, spec ClientSpec, model string) completionsCost {
		t.Helper()
		client, err := NewNativeClient(spec)
		if err != nil {
			t.Fatal(err)
		}
		candidate, err := client.Candidate(model, 128000)
		if err != nil {
			t.Fatal(err)
		}
		var metadata struct{ Cost completionsCost }
		if err := json.Unmarshal(candidate.Model, &metadata); err != nil {
			t.Fatal(err)
		}
		return metadata.Cost
	}
	deepseek := cost(t, ClientSpec{Name: "deepseek", APIKey: "k"}, "deepseek-flash")
	if !deepseek.observed || deepseek.Input != 0.30 || deepseek.Output != 1.20 || deepseek.CacheRead != 0.006 || deepseek.CacheWrite != 0.30 {
		t.Fatalf("deepseek-flash cost metadata = %+v, want observed list rates", deepseek)
	}
	usage := &Usage{Input: 1_000_000, CacheRead: 1_000_000, Output: 1_000_000}
	calculateNativeUsageCost(deepseek, usage)
	if want := 0.30 + 0.006 + 1.20; math.Abs(usage.Cost.Total-want) > 1e-9 || !usage.Observation.PricingObserved || usage.Observation.PricingSource != "model" {
		t.Fatalf("deepseek-flash usage cost = %v (%+v), want %v priced by model", usage.Cost.Total, usage.Observation, want)
	}
	if c := cost(t, ClientSpec{Name: "anthropic", APIKey: "k"}, "claude-sonnet-4-5"); !c.observed || c.Input != 3 || c.Output != 15 {
		t.Fatalf("claude-sonnet-4-5 cost metadata = %+v, want observed list rates", c)
	}
	if c := cost(t, ClientSpec{Name: "deepseek", APIKey: "k"}, "mystery-model"); c.observed {
		t.Fatalf("a model with no list price must stay unpriced: %+v", c)
	}
	if c := cost(t, ClientSpec{Name: "opencode-go", APIKey: "k"}, "deepseek-flash"); c.observed {
		t.Fatalf("a gateway serving a priced model id must stay unpriced: %+v", c)
	}
}

// A host prices the models its gateway or subscription serves under its own
// names: ClientSpec.Prices names a model's rates exactly (no prefix match),
// beats the list price, and a zero price is an explicit free model.
func TestNativeCandidateHostPrices(t *testing.T) {
	cost := func(t *testing.T, spec ClientSpec, model string) completionsCost {
		t.Helper()
		client, err := NewNativeClient(spec)
		if err != nil {
			t.Fatal(err)
		}
		candidate, err := client.Candidate(model, 128000)
		if err != nil {
			t.Fatal(err)
		}
		var metadata struct{ Cost completionsCost }
		if err := json.Unmarshal(candidate.Model, &metadata); err != nil {
			t.Fatal(err)
		}
		return metadata.Cost
	}
	prices := Pricing{
		"pro":             {InputPerM: 3, OutputPerM: 15},
		"deepseek-flash":  {InputPerM: 0.5, OutputPerM: 2, CacheReadPerM: 0.05, CacheWritePerM: 0.5},
		"local":           {},
		"deepseek-flash2": {InputPerM: 9, OutputPerM: 9},
	}
	gateway := ClientSpec{Name: "openai", BaseURL: "https://gw.example/v1", APIKey: "k", Prices: prices}
	pro := cost(t, gateway, "pro")
	if !pro.observed || pro.Input != 3 || pro.Output != 15 || math.Abs(pro.CacheRead-0.3) > 1e-9 || pro.CacheWrite != 3.75 {
		t.Fatalf("alias price = %+v, want 3/15 with derived cache rates", pro)
	}
	if c := cost(t, gateway, "pro-max"); c.observed {
		t.Fatalf("a price names one model exactly, not a prefix: %+v", c)
	}
	if c := cost(t, ClientSpec{Name: "opencode-go", APIKey: "k", Prices: prices}, "deepseek-flash"); !c.observed || c.Input != 0.5 || c.CacheRead != 0.05 {
		t.Fatalf("a subscription gateway model with a host price = %+v", c)
	}
	if c := cost(t, ClientSpec{Name: "deepseek", APIKey: "k", Prices: prices}, "deepseek-flash"); c.Input != 0.5 {
		t.Fatalf("a host price must beat the list price: %+v", c)
	}
	if c := cost(t, gateway, "local"); !c.observed || c.Input != 0 || c.Output != 0 {
		t.Fatalf("an explicit zero price is a priced free model: %+v", c)
	}
	if c := cost(t, ClientSpec{Name: "opencode-go", APIKey: "k", Prices: prices}, "mystery"); c.observed {
		t.Fatalf("a model with no price stays unpriced: %+v", c)
	}
}

// Gemini's OpenAI-compatible endpoint rejects "store" with HTTP 400 before it
// checks the key, so a request to it must not carry the field.
func TestGeminiRequestCarriesNoStore(t *testing.T) {
	client, err := NewNativeClient(ClientSpec{Name: "google", APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	candidate, err := client.Candidate("gemini-2.5-flash", 128000)
	if err != nil {
		t.Fatal(err)
	}
	transcript := NormalizeContext(Context{Messages: []Message{{Role: "user", Content: TextContent("hi")}}})
	body, err := BuildOpenAICompletionsParams(candidate.Model, transcript, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var params map[string]json.RawMessage
	if err := json.Unmarshal(body, &params); err != nil {
		t.Fatal(err)
	}
	if _, ok := params["store"]; ok {
		t.Fatalf("a Gemini request must not carry store: %s", body)
	}
}

// A request whose whole input, cache included, passes the model's threshold is
// priced at the long-context rates; one at the threshold is not.
func TestNativeCandidateCarriesTheLongContextPrice(t *testing.T) {
	client, err := NewNativeClient(ClientSpec{Name: "anthropic", APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	candidate, err := client.Candidate("claude-haiku-5-5", 128000)
	if err != nil {
		t.Fatal(err)
	}
	var metadata struct{ Cost completionsCost }
	if err := json.Unmarshal(candidate.Model, &metadata); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ input, read, want float64 }{
		{10_000, 90_000, 10_000*0.10/1e6 + 90_000*0.01/1e6 + 1_000*0.50/1e6},
		{10_001, 90_000, 10_001*0.50/1e6 + 90_000*0.05/1e6 + 1_000*2.50/1e6},
	} {
		usage := &Usage{Input: c.input, CacheRead: c.read, Output: 1_000}
		calculateNativeUsageCost(metadata.Cost, usage)
		if math.Abs(usage.Cost.Total-c.want) > 1e-12 || !usage.Observation.PricingObserved {
			t.Errorf("input %v + cache %v: cost %v (%+v), want %v", c.input, c.read, usage.Cost.Total, usage.Observation, c.want)
		}
	}
}
