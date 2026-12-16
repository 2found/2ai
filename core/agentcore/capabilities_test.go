package agentcore

import (
	"testing"
)

func TestToolChoiceValidation(t *testing.T) {
	cases := []struct {
		choice  ToolChoice
		wantErr bool
	}{
		{ToolChoice{}, false},
		{ToolChoice{Mode: ToolChoiceAuto}, false},
		{ToolChoice{Mode: ToolChoiceNone}, false},
		{ToolChoice{Mode: ToolChoiceRequired}, false},
		{ToolChoice{Mode: ToolChoiceNamed, Name: "query"}, false},
		{ToolChoice{Mode: ToolChoiceNamed}, true},
		{ToolChoice{Mode: ToolChoiceAuto, Name: "query"}, true},
		{ToolChoice{Mode: "sometimes"}, true},
	}
	for _, tc := range cases {
		if err := tc.choice.Validate(); (err != nil) != tc.wantErr {
			t.Fatalf("Validate(%+v) = %v, wantErr=%v", tc.choice, err, tc.wantErr)
		}
	}
}
