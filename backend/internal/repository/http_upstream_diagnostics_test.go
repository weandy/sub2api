package repository

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/requestdiag"
	"github.com/stretchr/testify/require"
)

func TestRequestDiagUpstreamHeaders(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		time.Sleep(30 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		_, _ = io.WriteString(w, "ok")
	}))
	defer mock.Close()
	ctx, trace := requestdiag.Begin(context.Background(), "identity", false, 0)
	for range 2 {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, mock.URL, strings.NewReader("fixture"))
		require.NoError(t, err)
		resp, err := doUpstreamRequest(mock.Client(), requestdiag.Upstream(req))
		require.NoError(t, err)
		content, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.Equal(t, "ok", string(content))
		require.NoError(t, resp.Body.Close())
	}
	report, keep := trace.Finish(200, false)
	require.True(t, keep)
	require.Len(t, report.Attempts, 2)
	for _, a := range report.Attempts {
		require.NotNil(t, a.ConnectMS)
		require.NotNil(t, a.WriteMS)
		require.NotNil(t, a.WaitHeaderMS)
		require.GreaterOrEqual(t, *a.WaitHeaderMS, int64(20))
		require.NotNil(t, a.FirstByteMS)
	}
	require.True(t, report.Attempts[1].Reused)
}
