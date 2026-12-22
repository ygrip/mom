package journal

import (
	"encoding/json"
	"fmt"
	"strings"
)

// maxPayloadStringBytes bounds one payload field. A pasted log or spec can run
// to hundreds of kilobytes, while candidate extraction only needs the text a
// person wrote around it, which sits at the start or the end.
const maxPayloadStringBytes = 8 << 10

const truncationMark = "\n…[truncated]…\n"

// truncatePayload shortens oversized top-level strings of a JSON object,
// keeping their start and end. Payloads within the limit are returned as is.
func truncatePayload(raw []byte) ([]byte, error) {
	if len(raw) <= maxPayloadStringBytes {
		return raw, nil
	}

	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, fmt.Errorf("journal: decode oversized payload: %w", err)
	}
	for name, value := range fields {
		text, isText := value.(string)
		if !isText || len(text) <= maxPayloadStringBytes {
			continue
		}
		half := maxPayloadStringBytes / 2
		head := strings.ToValidUTF8(text[:half], "")
		tail := strings.ToValidUTF8(text[len(text)-half:], "")
		fields[name] = head + truncationMark + tail
	}
	return json.Marshal(fields)
}
