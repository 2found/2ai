package ai

import (
	"bytes"
	"encoding/json"
	"strings"
)

// toolArgumentsCut reports whether a tool call's streamed arguments text ends
// before its first JSON value is complete: an object still open, a string
// with no closing quote, a key with no value. While a call streams, Pi's
// parseStreamingJson repairs that text into the keys seen so far so a viewer
// can show progress; once the response has ended, the same repair would hand
// the tool a call the model never finished writing. Blank text is no
// arguments ({}), and anything after one complete value is ignored, as the
// repair parser ignores it.
func toolArgumentsCut(text string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	var value json.RawMessage
	return json.NewDecoder(bytes.NewReader([]byte(text))).Decode(&value) != nil
}
