package candy

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCandyProbeResponsesUsage(t *testing.T) {
	const stream = `data: {"type":"response.completed","sequence_number":0,"response":{"id":"r","model":"m","service_tier":"default","status":"completed","output":[{"type":"message","role":"assistant","id":"i","status":"completed","content":[{"type":"output_text","text":"21"}]}],"usage":%s}}

`
	for _, tc := range []struct {
		name string
		raw  string
		want *ProbeUsage
	}{
		{"includes reasoning", `{"input_tokens":40,"output_tokens":9,"total_tokens":49,"input_tokens_details":{"cached_tokens":14,"cache_write_tokens":4},"output_tokens_details":{"reasoning_tokens":7}}`,
			&ProbeUsage{Model: "m", Tier: "default", Input: 22, Output: 9, CacheRead: 14, CacheWrite: 4, Reasoning: 7}},
		{"aliases agree", `{"input_tokens":40,"output_tokens":9,"cache_creation_input_tokens":4,"cache_read_input_tokens":14,"input_tokens_details":{"cached_tokens":14}}`,
			&ProbeUsage{Model: "m", Tier: "default", Input: 22, Output: 9, CacheRead: 14, CacheWrite: 4}},
		{"fully cached", `{"input_tokens":20,"output_tokens":1,"input_tokens_details":{"cached_tokens":20}}`,
			&ProbeUsage{Model: "m", Tier: "default", Output: 1, CacheRead: 20}},
		{"absent", "null", nil},
		{"partial", `{"total_tokens":3}`, nil},
		{"bad type", `"not an object"`, nil},
		{"invalid count", `{"input_tokens":"10","output_tokens":1}`, nil},
		{"negative count", `{"input_tokens":10,"output_tokens":-1}`, nil},
		{"overflow", `{"input_tokens":18446744073709551616,"output_tokens":1}`, nil},
		{"fractional", `{"input_tokens":1,"output_tokens":1.2}`, nil},
		{"zero output", `{"input_tokens":1,"output_tokens":0}`, nil},
		{"wrong total", `{"input_tokens":2,"output_tokens":3,"total_tokens":4}`, nil},
		{"duplicated key", `{"input_tokens":2,"output_tokens":3,"output_tokens":1}`, nil},
		{"alias mismatch", `{"prompt_tokens":200,"input_tokens":2,"output_tokens":3}`, nil},
		{"cache mismatch", `{"input_tokens":20,"output_tokens":3,"cached_tokens":3,"input_tokens_details":{"cached_tokens":5}}`, nil},
		{"cache overlap", `{"input_tokens":20,"output_tokens":3,"input_tokens_details":{"cached_tokens":18,"cache_creation_tokens":3}}`, nil},
		{"unknown media pricing", `{"input_tokens":20,"output_tokens":3,"output_tokens_details":{"audio_tokens":1}}`, nil},
		{"unpriced cache lifetime", `{"input_tokens":20,"output_tokens":3,"input_tokens_details":{"cache_write_tokens":3,"cache_write_tokens_details":{"ttl_12h_tokens":3}}}`, nil},
		{"invalid reasoning", `{"input_tokens":20,"output_tokens":3,"output_tokens_details":{"reasoning_tokens":4}}`, nil},
		{"malformed details", `{"input_tokens":20,"output_tokens":3,"output_tokens_details":"unknown"}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseProbeStream("responses", "m", "high", []byte(fmt.Sprintf(stream, tc.raw)))
			require.Equal(t, "correct", got.Verdict)
			require.Equal(t, tc.want, got.Usage)
		})
	}
}

func TestCandyProbeChatUsage(t *testing.T) {
	const stop = `data: {"id":"r","model":"m","service_tier":"default","choices":[{"index":0,"delta":{"content":"29"},"finish_reason":"stop"}],"usage":%s}

`
	const tail = `data: {"id":"r","model":"m","choices":[],"usage":%s}

`
	const usage = `{"prompt_tokens":36,"completion_tokens":8,"total_tokens":44,"prompt_tokens_details":{"cached_tokens":15,"cache_creation_tokens":5},"completion_tokens_details":{"reasoning_tokens":7}}`
	const done = "data: [DONE]\n\n"
	withUsage := fmt.Sprintf(stop, usage)
	noUsage := fmt.Sprintf(stop, "null")
	usageFrame := fmt.Sprintf(tail, usage)
	valid := &ProbeUsage{Model: "m", Tier: "default", Input: 16, Output: 8, CacheRead: 15, CacheWrite: 5, Reasoning: 7}
	for _, tc := range []struct {
		name, stream, verdict string
		want                  *ProbeUsage
	}{
		{"trailing frame", noUsage + usageFrame + done, "wrong", valid},
		{"terminal frame", withUsage + done, "wrong", valid},
		{"absent", noUsage + done, "wrong", nil},
		{"partial", noUsage + fmt.Sprintf(tail, `{"total_tokens":44}`) + done, "wrong", nil},
		{"interrupted", noUsage + usageFrame, "availability", nil},
		{"different request", noUsage + strings.Replace(usageFrame, `"r"`, `"another"`, 1) + done, "unknown", nil},
		{"different totals", withUsage + fmt.Sprintf(tail, `{"prompt_tokens":5,"completion_tokens":1}`) + done, "wrong", nil},
		{"conflicting tiers", noUsage + strings.Replace(usageFrame, `"choices"`, `"service_tier":"priority","choices"`, 1) + done, "wrong", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseProbeStream("chat", "m", "high", []byte(tc.stream))
			require.Equal(t, tc.verdict, got.Verdict)
			require.Equal(t, tc.want, got.Usage)
		})
	}
}
