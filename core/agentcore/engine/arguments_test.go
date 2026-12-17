package engine

import (
	"encoding/json"
	"testing"

	"github.com/2found/2ai/core/ai"
	"github.com/2found/2ai/core/jsonjs"
)

// A model often sends a number as a string or leaves an optional field null.
// Preparation repairs what the schema makes unambiguous and leaves the rest
// for the host's validation to report.
func TestPrepareArgumentsCoercesWhatTheSchemaNames(t *testing.T) {
	schema := `{"type":"object","properties":{
		"count":{"type":"integer"},
		"ratio":{"type":"number"},
		"force":{"type":"boolean"},
		"label":{"type":"string"},
		"note":{"type":"string"},
		"id":{"anyOf":[{"type":"integer"},{"type":"array","items":{"type":"integer"}}]},
		"tags":{"type":"array","items":{"type":"integer"}}
	},"required":["count"]}`
	cases := []struct {
		name, args, want string
	}{
		{"string to integer", `{"count":"5"}`, `{"count":5}`},
		{"string to number and boolean", `{"count":1,"ratio":" 0.5 ","force":"true"}`, `{"count":1,"ratio":0.5,"force":true}`},
		{"number to string", `{"count":1,"label":12}`, `{"count":1,"label":"12"}`},
		{"optional null dropped", `{"count":1,"note":null}`, `{"count":1}`},
		{"union keeps a matching branch", `{"count":1,"id":[1,2]}`, `{"count":1,"id":[1,2]}`},
		{"union coerces into a branch", `{"count":1,"id":"7"}`, `{"count":1,"id":7}`},
		{"array items", `{"count":1,"tags":["1","2"]}`, `{"count":1,"tags":[1,2]}`},
		{"property order kept", `{"label":"x","count":"2"}`, `{"label":"x","count":2}`},
		{"unconvertible left for validation", `{"count":"five"}`, `{"count":"five"}`},
	}
	tool := ai.Tool{Name: "t", Parameters: json.RawMessage(schema)}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := prepareArguments(tool, json.RawMessage(tc.args))
			if err != nil {
				t.Fatal(err)
			}
			raw, err := jsonjs.MarshalValue(got)
			if err != nil {
				t.Fatal(err)
			}
			if string(raw) != tc.want {
				t.Fatalf("prepareArguments(%s) = %s, want %s", tc.args, raw, tc.want)
			}
		})
	}
}

func TestPrepareArgumentsRejectsInvalidJSON(t *testing.T) {
	if _, err := prepareArguments(ai.Tool{Name: "t", Parameters: json.RawMessage(`{"type":"object"}`)}, json.RawMessage(`{"count":`)); err == nil {
		t.Fatal("malformed arguments must fail preparation")
	}
}
