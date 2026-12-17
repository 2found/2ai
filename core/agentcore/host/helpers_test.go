package host

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// testTransform is the request view under the compactor's own policy.
func (c *Compactor) testTransform(ctx context.Context, raw json.RawMessage) json.RawMessage {
	return c.testTransformWith(ctx, raw, c.config)
}

func (c *Compactor) testTransformWith(ctx context.Context, raw json.RawMessage, policy CompactionPolicy) json.RawMessage {
	_, out, _ := c.transform(ctx, &transcriptInput{raw: raw}, policy, false)
	return out
}

// PrefixDigest is the oracle for transcriptMemo.digest: it hashes
// semantic JSON identity in one pass; the memo computes it incrementally.
func PrefixDigest(messages []json.RawMessage) string {
	raw, _ := json.Marshal(messages)
	canonical, err := CanonicalJSON(raw)
	if err != nil {
		return ""
	}
	digest := sha256.Sum256(canonical)
	return hex.EncodeToString(digest[:])
}

// ValidateMessages checks a whole raw transcript's completed tool batches;
// production reads messages already split, through ValidateMessageList.
func ValidateMessages(raw json.RawMessage) error {
	if string(bytes.Trim(raw, " \t\r\n")) == "null" {
		return nil // json.Unmarshal reads null as no messages
	}
	messages, err := SplitMessages(raw)
	if err != nil {
		return err
	}
	return validateMessages(messages)
}
