//go:build unit

package service

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRelayWaiverShadowWindow(t *testing.T) {
	var tracker relayWaiverShadow
	key := relayShadowKey{apiKeyID: 1, accountID: 41, session: "session-a", model: "model-a"}
	start := time.Unix(1000, 0)
	waive := func(k relayShadowKey, id string, at time.Time) string {
		sample := tracker.start(k, at)
		sample.waived = true
		event, _ := tracker.finish(sample, id, false, at)
		return event
	}
	missing := key
	missing.session = ""
	require.Equal(t, "missing_identity", waive(missing, "0", start))
	require.Empty(t, tracker.entries)
	require.Equal(t, "first", waive(key, "1", start))
	require.Equal(t, "ignored", waive(key, "1", start))
	require.Equal(t, "first", waive(key, "2", start.Add(time.Minute)))
	inFlight := tracker.start(key, start.Add(61*time.Second))
	trigger := start.Add(65 * time.Second)
	require.Equal(t, "trigger", waive(key, "3", trigger))
	inFlight.waived = true
	event, _ := tracker.finish(inFlight, "4", false, trigger.Add(time.Second))
	require.Equal(t, "ignored", event)
	for _, other := range []relayShadowKey{
		{2, 41, key.session, key.model}, {1, 42, key.session, key.model},
		{1, 41, "session-b", key.model}, {1, 41, key.session, "model-b"},
	} {
		require.False(t, tracker.start(other, trigger).hit.cooling)
	}
	require.Equal(t, "would_block", waive(key, "5", trigger.Add(time.Minute)))
	long := tracker.start(key, trigger.Add(119*time.Second))
	require.False(t, tracker.start(key, trigger.Add(120*time.Second)).hit.cooling)
	event, related := tracker.finish(long, "6", true, trigger.Add(140*time.Second))
	require.Equal(t, "would_block", event)
	require.Equal(t, "3", related)
}

func TestRelayWaiverShadowDoesNotChangeForward(t *testing.T) {
	upstream := &openAIResetRetryUpstream{}
	for i := 0; i < 3; i++ {
		stream := "data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n" +
			"data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":\"smart_route_stream_commit_failure\",\"message\":\"interrupted\"}}}\n\n"
		if i == 2 {
			stream = "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":7,\"output_tokens\":2}}}\n\n"
		}
		upstream.responses = append(upstream.responses, openAIResetRetryStreamResponse(fmt.Sprint(i+1), io.NopCloser(strings.NewReader(stream))))
	}
	account := newOpenAIResetRetryAccount()
	account.Type = AccountTypeAPIKey
	account.Credentials = map[string]any{"api_key": "test", "base_url": "https://relay.example.com"}
	_, _, _, svc := newOpenAIResetRetryForward(t, upstream, nil)
	key := relayShadowKey{1, account.ID, "session-a", "gpt-5.5"}
	for i := 0; i < 3; i++ {
		c, rec, body, _ := newOpenAIResetRetryForward(t, upstream, nil)
		c.Set("api_key", &APIKey{ID: 1})
		c.Request.Header.Set("session-id", key.session)
		result, err := svc.Forward(c.Request.Context(), c, account, body)
		require.Len(t, upstream.requests, i+1)
		require.Equal(t, http.StatusOK, rec.Code)
		if i < 2 {
			require.Error(t, err)
			require.False(t, result.HasBillableUsage())
			require.Contains(t, rec.Body.String(), "response.failed")
			require.Contains(t, svc.waiverShadow.entries, key)
			require.Equal(t, i == 1, svc.waiverShadow.entries[key].cooling)
		} else {
			require.NoError(t, err)
			require.Equal(t, 7, result.Usage.InputTokens)
			require.Empty(t, svc.waiverShadow.entries)
		}
	}
}
