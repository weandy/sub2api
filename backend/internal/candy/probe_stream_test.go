package candy

import (
	"github.com/stretchr/testify/require"
	"strings"
	"testing"
)

func TestCandyProbeConflictingText(t *testing.T) {
	stream := `data: {"type":"response.output_text.delta","sequence_number":0,"response_id":"r","item_id":"i","output_index":0,"content_index":0,"delta":"2"}

data: {"type":"response.output_text.done","sequence_number":1,"response_id":"r","item_id":"i","output_index":0,"content_index":0,"text":"2"}

data: {"type":"response.output_text.delta","sequence_number":2,"response_id":"r","item_id":"i","output_index":0,"content_index":0,"delta":"9"}

data: {"type":"response.completed","sequence_number":3,"response":{"id":"r","model":"m","status":"completed","output":[{"type":"message","role":"assistant","id":"i","status":"completed","content":[{"type":"output_text","text":"29"}]}]}}

`
	for _, s := range []string{stream, strings.ReplaceAll(stream, "9", "1")} {
		result := ParseProbeStream("responses", "m", "high", []byte(s))
		require.Equal(t, "unknown", result.Verdict)
		require.Equal(t, "conflict", result.Reason)
	}
}
