package ai

import (
	"encoding/json"
	"reflect"
	"testing"
)

func catalogCompare(t *testing.T, value any, want json.RawMessage) {
	t.Helper()
	actual := diagnosticValue(t, []byte(catalogStringify(t, value)))
	expected := diagnosticValue(t, want)
	if !reflect.DeepEqual(actual, expected) {
		t.Fatalf("Go %s\nPi %s", catalogStringify(t, value), want)
	}
}
