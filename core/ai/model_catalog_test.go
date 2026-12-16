package ai

import (
	"testing"

	"github.com/2found/2ai/core/jsonjs"
)

func catalogDecode(t *testing.T, raw []byte) any {
	t.Helper()
	value, err := jsonjs.DecodeValue(raw)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func catalogStringify(t *testing.T, value any) string {
	t.Helper()
	raw, err := jsonjs.StringifyValue(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
