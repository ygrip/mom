package journal

import (
	"strings"
	"testing"

	"mom/internal/events"
)

func TestTruncatePayload_KeepsStartAndEndOfOversizedText(t *testing.T) {
	prompt := "must not deploy on Friday " + strings.Repeat("é", maxPayloadStringBytes) + " final words"

	_, payload, err := prepareEventRow(events.Event{
		Type:    events.EventPrompt,
		Payload: map[string]interface{}{"prompt": prompt},
	})
	if err != nil {
		t.Fatalf("prepareEventRow: %v", err)
	}

	if len(payload) > maxPayloadStringBytes+200 ||
		!strings.Contains(payload, "must not deploy") || !strings.Contains(payload, "final words") {
		t.Errorf("payload length %d, want start and end kept within the limit", len(payload))
	}
}
