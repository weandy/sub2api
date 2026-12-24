//go:build unit

package handler

import (
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/requestdiag"
	"github.com/stretchr/testify/require"
)

// Exercise the same HTTP handoff as the repository, with fixture responses
// instead of a network transport.
type diagnosticUpstream struct {
	*astraProCapturedUpstream
}

func (u diagnosticUpstream) Do(req *http.Request, proxy string, accountID int64, concurrency int) (*http.Response, error) {
	req, finish := requestdiag.TraceHTTP(req)
	resp, err := u.astraProCapturedUpstream.Do(req, proxy, accountID, concurrency)
	if finish != nil {
		finish(resp)
	}
	return resp, err
}

func TestRequestDiagResponsesFailover(t *testing.T) {
	upstream := diagnosticUpstream{newAstraProCapturedUpstream(astra403(), astra200())}
	handler := newOpenAIResponsesFailoverTestHandler(t, upstream)
	c, rec := newAstraProFailoverContext(t, astraProRequestBody)
	ctx, trace := requestdiag.Begin(c.Request.Context(), "identity", false, 0)
	c.Request = c.Request.WithContext(ctx)
	handler.Responses(c)

	require.Equal(t, http.StatusOK, rec.Code)
	report, keep := trace.Finish(rec.Code, false)
	require.True(t, keep)
	require.Equal(t, 2, report.Sends)
	require.Len(t, report.Attempts, 2)
	require.Equal(t, 403, report.Attempts[0].Status)
	require.Equal(t, 200, report.Attempts[1].Status)
	require.NotNil(t, report.Stream)
	require.False(t, *report.Stream)
	for _, stage := range []string{"body_read", "body_parse", "body_rewrite", "security_audit", "user_slot", "billing", "balance_reserve", "scheduler", "account_slot"} {
		require.Contains(t, report.Durations, stage)
	}
	for _, stage := range []string{"handler", "audit_begin", "forward"} {
		require.Contains(t, report.Offsets, stage)
	}
	require.NotContains(t, report.Durations, "user_wait")
	require.NotContains(t, report.Durations, "account_wait")
}
