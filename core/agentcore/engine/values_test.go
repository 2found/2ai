package engine_test

import (
	"testing"

	"github.com/2found/2ai/core/jsonjs"
)

// argumentRef decodes a JSON literal into the engine's value representation.
func argumentRef(raw string) any {
	value, err := jsonjs.DecodeValue([]byte(raw))
	if err != nil {
		panic(err)
	}
	return value
}

// argumentJSON is JSON.stringify of an engine value.
func argumentJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := jsonjs.MarshalValue(value)
	if err != nil {
		t.Fatal(err)
	}
	raw, err = jsonjs.StringifyJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
