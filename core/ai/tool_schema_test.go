package ai

import (
	"reflect"
	"testing"
)

func TestToolParametersNormalizesEmptyRootWithoutMutatingCanonical(t *testing.T) {
	for _, input := range []map[string]any{nil, {}} {
		got := cloudCodeToolParameters(input)
		if got["type"] != "object" || !reflect.DeepEqual(got["properties"], map[string]any{}) {
			t.Fatalf("normalized empty schema = %#v", got)
		}
	}

	original := map[string]any{"type": "object"}
	got := cloudCodeToolParameters(original)
	if _, changed := original["properties"]; changed {
		t.Fatalf("canonical schema mutated: %#v", original)
	}
	if _, ok := got["properties"].(map[string]any); !ok {
		t.Fatalf("wire schema lacks object properties: %#v", got)
	}
}

func TestCloudCodeToolSchemaNormalizesSupportedSubset(t *testing.T) {
	original := map[string]any{
		"$schema":               "https://json-schema.org/draft/2020-12/schema",
		"type":                  "object",
		"additional_properties": false,
		"required":              []string{"maybe", "mode"},
		"properties": map[string]any{
			"maybe": map[string]any{
				"any_of": []any{map[string]any{"type": "string", "pattern": "^[a-z]+$"}, map[string]any{"type": "null"}},
			},
			"mode": map[string]any{"const": "safe"},
		},
	}
	got := cloudCodeToolParameters(original)
	if _, exists := got["$schema"]; exists {
		t.Fatalf("$schema leaked onto CCA wire: %#v", got)
	}
	if _, exists := got["additionalProperties"]; exists {
		t.Fatalf("additionalProperties leaked onto CCA wire: %#v", got)
	}
	props := got["properties"].(map[string]any)
	maybe := props["maybe"].(map[string]any)
	if maybe["type"] != "string" {
		t.Fatalf("nullable union = %#v", maybe)
	}
	if required := got["required"]; !reflect.DeepEqual(required, []any{"mode"}) {
		t.Fatalf("nullable property remains required: %#v", required)
	}
	if _, exists := maybe["pattern"]; exists || maybe["description"] == "" {
		t.Fatalf("stripped constraint was not lifted: %#v", maybe)
	}
	mode := props["mode"].(map[string]any)
	if !reflect.DeepEqual(mode["enum"], []any{"safe"}) {
		t.Fatalf("const was not converted to enum: %#v", mode)
	}
	if _, stillCanonical := original["$schema"]; !stillCanonical {
		t.Fatalf("canonical schema was mutated: %#v", original)
	}
}

func TestCloudCodeToolSchemaFallsBackForResidualCombinerOrReference(t *testing.T) {
	for _, input := range []map[string]any{
		{"type": "object", "properties": map[string]any{"x": map[string]any{"anyOf": []any{
			map[string]any{"type": "string"}, map[string]any{"type": "number"},
		}}}},
		{"type": "object", "$ref": "#/$defs/input", "$defs": map[string]any{}},
	} {
		got := cloudCodeToolParameters(input)
		if !reflect.DeepEqual(got, emptyObjectToolSchema()) {
			t.Fatalf("fallback = %#v, want open object", got)
		}
	}
}

func TestAntigravityMapsReasoningEffortToThinkingConfig(t *testing.T) {
	if config, budget := antigravityThinking("gemini-2.5-pro", "low"); config == nil || !config.IncludeThoughts || config.ThinkingBudget != 4096 || budget != 4096 {
		t.Fatalf("low budget config = %+v, budget %d", config, budget)
	}
	if config, budget := antigravityThinking("gemini-2.5-pro", "high"); config.ThinkingBudget != 16384 || budget != 16384 {
		t.Fatalf("high budget config = %+v, budget %d", config, budget)
	}
	// Gemini 3 takes a level, which adds nothing to the output ceiling.
	if config, budget := antigravityThinking("gemini-3-pro", "xhigh"); config.ThinkingLevel != "HIGH" || config.ThinkingBudget != 0 || budget != 0 {
		t.Fatalf("Gemini 3 level config = %+v, budget %d", config, budget)
	}
	for _, effort := range []string{"", "off", "none"} {
		if config, budget := antigravityThinking("gemini-3-pro", effort); config != nil || budget != 0 {
			t.Fatalf("effort %q emitted thinking config %+v", effort, config)
		}
	}
}
