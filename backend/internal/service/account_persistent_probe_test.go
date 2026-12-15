//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

type persistentProbeRepoStub struct {
	AccountRepository
	account *Account
	err     error
}

func (r persistentProbeRepoStub) GetByID(_ context.Context, id int64) (*Account, error) {
	if r.err != nil {
		return nil, r.err
	}
	copied := *r.account
	copied.ID = id
	return &copied, nil
}

type persistentProbeUpstreamStub struct {
	HTTPUpstream
	do func(*http.Request, string, int64, int) (*http.Response, error)
}

func (s persistentProbeUpstreamStub) Do(req *http.Request, proxy string, id int64, concurrency int) (*http.Response, error) {
	return s.do(req, proxy, id, concurrency)
}

type persistentProbeBodyStub struct {
	io.Reader
	closed bool
}

func (b *persistentProbeBodyStub) Close() error {
	b.closed = true
	return nil
}

func TestPersistentProbeRequestAndNoAccountWrites(t *testing.T) {
	proxyID := int64(3)
	account := &Account{
		Platform: PlatformOpenAI, Type: AccountTypeOAuth, Concurrency: 4, ProxyID: &proxyID,
		Proxy:       &Proxy{ID: proxyID, Host: "proxy.example", Protocol: "https", Port: 1234, Status: StatusActive},
		Credentials: map[string]any{"access_token": "stub-bearer", "model_mapping": map[string]any{"Team/*": "gpt-5.6"}},
	}
	body := &persistentProbeBodyStub{Reader: strings.NewReader(`{"error":{"message":"Unsupported value: 'disabled' is not supported with the 'gpt-5.6-sol' model."}}`)}
	calls := 0
	svc := &AccountTestService{
		accountRepo: persistentProbeRepoStub{account: account},
		httpUpstream: persistentProbeUpstreamStub{do: func(req *http.Request, proxy string, id int64, concurrency int) (*http.Response, error) {
			calls++
			require.Equal(t, chatgptCodexAPIURL, req.URL.String())
			require.Equal(t, "chatgpt.com", req.Host)
			require.Equal(t, http.MethodPost, req.Method)
			require.Nil(t, req.GetBody)
			require.Equal(t, "Bearer stub-bearer", req.Header.Get("Authorization"))
			require.Equal(t, "application/json", req.Header.Get("Content-Type"))
			require.Equal(t, "text/event-stream", req.Header.Get("Accept"))
			require.True(t, HTTPUpstreamRedirectsDisabled(req.Context()))
			require.Equal(t, HTTPUpstreamProfileOpenAI, HTTPUpstreamProfileFromContext(req.Context()))
			deadline, ok := req.Context().Deadline()
			require.True(t, ok)
			require.LessOrEqual(t, time.Until(deadline), 45*time.Second)
			require.Equal(t, "https://proxy.example:1234", proxy)
			require.Equal(t, int64(42), id)
			require.Equal(t, 4, concurrency)
			payload, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			require.JSONEq(t, `{"model":"gpt-5.6-sol","reasoning":{"effort":"disabled"},"instructions":"Reply with OK.","input":[{"role":"user","content":[{"type":"input_text","text":"OK?"}]}],"stream":true,"store":false}`, string(payload))
			return &http.Response{StatusCode: 422, Body: body}, nil
		}},
	}
	result, err := svc.ProbeOpenAIPersistent(context.Background(), 42, " Team/Text ")
	require.NoError(t, err)
	require.Equal(t, &PersistentProbeResult{Model: "gpt-5.6-sol", Verdict: "rejected", Reason: "disabled_unsupported", HTTPStatus: 422}, result)
	require.Equal(t, 1, calls)
	require.True(t, body.closed)
}

func TestPersistentProbePreflight(t *testing.T) {
	for _, tc := range []struct {
		name   string
		alter  func(*Account)
		reason string
	}{
		{"setup token", func(a *Account) { a.Type = AccountTypeSetupToken }, "PERSISTENT_PROBE_ACCOUNT_UNSUPPORTED"},
		{"shadow", func(a *Account) { parent := int64(77); a.ParentAccountID = &parent }, "PERSISTENT_PROBE_ACCOUNT_UNSUPPORTED"},
		{"synthetic", func(a *Account) { a.Extra = map[string]any{"synthetic_ui_test": true} }, "PERSISTENT_PROBE_ACCOUNT_UNSUPPORTED"},
		{"agent identity", func(a *Account) { a.Credentials["auth_mode"] = "agentIdentity" }, "PERSISTENT_PROBE_ACCOUNT_UNSUPPORTED"},
		{"PAT", func(a *Account) { a.Credentials["auth_mode"] = "personalAccessToken" }, "PERSISTENT_PROBE_ACCOUNT_UNSUPPORTED"},
		{"legacy PAT", func(a *Account) { a.Credentials["openai_auth_mode"] = "personal_access_token" }, "PERSISTENT_PROBE_ACCOUNT_UNSUPPORTED"},
		{"missing token", func(a *Account) { delete(a.Credentials, "access_token") }, "token_missing"},
		{"missing proxy", func(a *Account) { id := int64(21); a.ProxyID = &id }, "proxy_unavailable"},
		{"credential target", func(a *Account) { a.Credentials["model_mapping"] = map[string]any{"team-text": "stub-bearer"} }, "PERSISTENT_PROBE_MODEL_UNSUPPORTED"},
		{"empty target", func(a *Account) { a.Credentials["model_mapping"] = map[string]any{"team-text": ""} }, "PERSISTENT_PROBE_MODEL_UNSUPPORTED"},
		{"image target", func(a *Account) { a.Credentials["model_mapping"] = map[string]any{"team-text": "gpt-image-1"} }, "PERSISTENT_PROBE_MODEL_UNSUPPORTED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "stub-bearer"}}
			tc.alter(account)
			svc := &AccountTestService{accountRepo: persistentProbeRepoStub{account: account}, httpUpstream: persistentProbeUpstreamStub{}}
			result, err := svc.ProbeOpenAIPersistent(context.Background(), 42, "team-text")
			if result == nil {
				require.Equal(t, tc.reason, infraerrors.Reason(err))
			} else {
				require.NoError(t, err)
				require.Equal(t, tc.reason, result.Reason)
				require.Equal(t, "inconclusive", result.Verdict)
			}
		})
	}
}

func TestPersistentProbeMutualExclusionAndCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered := make(chan struct{})
	resultCh := make(chan *PersistentProbeResult, 1)
	errCh := make(chan error, 1)
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "stub"}}
	repo := persistentProbeRepoStub{account: account}
	direct := persistentProbeUpstreamStub{do: func(*http.Request, string, int64, int) (*http.Response, error) {
		return &http.Response{StatusCode: 401, Body: io.NopCloser(strings.NewReader("secret"))}, nil
	}}
	blocking := persistentProbeUpstreamStub{do: func(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
		close(entered)
		<-req.Context().Done()
		return nil, req.Context().Err()
	}}
	first := &AccountTestService{accountRepo: repo, httpUpstream: blocking}
	second := &AccountTestService{accountRepo: repo, httpUpstream: direct}
	go func() {
		result, err := first.ProbeOpenAIPersistent(ctx, 42, "team-text")
		resultCh <- result
		errCh <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("probe did not reach upstream")
	}
	_, err := second.ProbeOpenAIPersistent(ctx, 42, "other-text")
	require.Equal(t, "PERSISTENT_PROBE_BUSY", infraerrors.Reason(err))
	_, err = second.ProbeOpenAIPersistent(ctx, 43, "other-text")
	require.NoError(t, err)
	cancel()
	require.Equal(t, "transport_error", (<-resultCh).Reason)
	require.NoError(t, <-errCh)
	result, err := second.ProbeOpenAIPersistent(context.Background(), 42, "other-text")
	require.NoError(t, err)
	require.Equal(t, 401, result.HTTPStatus)
	require.Equal(t, "upstream_http", result.Reason)
}
