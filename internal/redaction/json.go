package redaction

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// RedactJSON masks secrets inside every string value of a JSON document.
// Running the patterns over the serialized text instead would let them
// consume quotes and braces (losing the whole record) and would miss secrets
// whose quotes are escaped.
func RedactJSON(raw []byte) ([]byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()

	var document any
	if err := decoder.Decode(&document); err != nil {
		return nil, fmt.Errorf("redaction: decode payload: %w", err)
	}

	redacted, err := json.Marshal(redactValue(document))
	if err != nil {
		return nil, fmt.Errorf("redaction: encode payload: %w", err)
	}
	return redacted, nil
}

// redactValue returns value with every string inside it redacted.
func redactValue(value any) any {
	switch typed := value.(type) {
	case string:
		return Redact(typed)
	case map[string]any:
		for key, child := range typed {
			typed[key] = redactValue(child)
		}
	case []any:
		for i, child := range typed {
			typed[i] = redactValue(child)
		}
	}
	return value
}
