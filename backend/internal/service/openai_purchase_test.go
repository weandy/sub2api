//go:build unit

package service

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/proxy"
)

type delayedPurchaseUpstream struct {
	*openAIResetRetryUpstream
	delay time.Duration
}

func (u *delayedPurchaseUpstream) Do(req *http.Request, proxy string, id int64, concurrency int) (*http.Response, error) {
	time.Sleep(10 * time.Second)
	reader, writer := io.Pipe()
	go func() {
		defer writer.Close()
		time.Sleep(u.delay)
		_, _ = io.WriteString(writer, openAIResetRetryCompletedStream)
	}()
	u.responses = []*http.Response{openAIResetRetryStreamResponse("slow", reader)}
	return u.openAIResetRetryUpstream.Do(req, proxy, id, concurrency)
}

func TestOpenAIPurchaseSlowHeadersAndBufferedStream(t *testing.T) {
	for _, seconds := range []int{15, 45, 60, 181} {
		t.Run(fmt.Sprint(seconds), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				upstream := &delayedPurchaseUpstream{&openAIResetRetryUpstream{}, time.Duration(seconds) * time.Second}
				c, _, body, svc := newOpenAIResetRetryForward(t, upstream, nil)
				svc.cfg.Gateway.StreamDataIntervalTimeout = 180
				start := time.Now()
				res, err := svc.Forward(c.Request.Context(), c, newOpenAIResetRetryAccount(), body)
				require.Len(t, upstream.requests, 1)
				if seconds > 180 {
					time.Sleep(2 * time.Second)
					require.ErrorIs(t, err, errOpenAIPurchaseInterrupted)
					require.Nil(t, res)
					return
				}
				require.NoError(t, err)
				require.GreaterOrEqual(t, time.Since(start), 10*time.Second+upstream.delay)
				require.Equal(t, 5, res.Usage.InputTokens)
				require.False(t, res.UsageEstimated)
			})
		})
	}
}

func TestOpenAIPurchasePartialStream(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		for _, metered := range []bool{false, true} {
			t.Run(fmt.Sprintf("passthrough=%t/usage=%t", passthrough, metered), func(t *testing.T) {
				stream := "data: {\"type\":\"response.reasoning_summary_text.delta\",\"delta\":\"abc\"}\n\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"text\"}\n\n"
				if metered {
					stream += "data: {\"type\":\"response.in_progress\",\"response\":{\"usage\":{\"input_tokens\":19,\"output_tokens\":3}}}\n\n"
				}
				upstream := &openAIResetRetryUpstream{responses: []*http.Response{openAIResetRetryStreamResponse("partial", &openAIStreamReadThenErrorCloser{reader: strings.NewReader(stream), err: io.ErrUnexpectedEOF})}}
				c, _, body, svc := newOpenAIResetRetryForward(t, upstream, nil)
				account := newOpenAIResetRetryAccount()
				account.Type = AccountTypeAPIKey
				account.Credentials = map[string]any{"api_key": "test"}
				account.Extra = map[string]any{"openai_passthrough": passthrough}
				res, err := svc.Forward(c.Request.Context(), c, account, body)
				require.Error(t, err)
				require.Len(t, upstream.requests, 1)
				require.NotNil(t, res)
				require.Equal(t, !metered, res.UsageEstimated)
				if metered {
					require.Equal(t, 19, res.Usage.InputTokens)
					require.Equal(t, 3, res.Usage.OutputTokens)
				} else {
					require.Equal(t, estimateOpenAIInputTokensConservative(upstream.bodies[0]), res.Usage.InputTokens)
					require.Equal(t, 3, res.Usage.OutputTokens)
				}
			})
		}
	}
}

func TestOpenAIPurchasePreflightAndMissingUsageBilling(t *testing.T) {
	repo := &openaiTransportAccountRepoStub{}
	bills := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: true}}
	logs := &openAIRecordUsageLogRepoStub{inserted: true}
	svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(logs, bills, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	svc.resolver = NewModelPricingResolver(nil, svc.billingService)
	svc.accountRepo = repo
	upstream := &openAIResetRetryUpstream{}
	svc.httpUpstream = upstream
	account := &Account{ID: 42, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "test"}}
	c, rec, _, _ := newOpenAIResetRetryForward(t, upstream, nil)
	_, err := svc.Forward(c.Request.Context(), c, account, []byte("{\"model\":\"pricing-missing-test-model\",\"input\":\"hello\"}"))
	require.ErrorIs(t, err, errOpenAIPricingMissing)
	require.Empty(t, upstream.requests)
	require.Equal(t, 400, rec.Code)
	require.NotContains(t, rec.Body.String(), "pricing-missing-test-model")
	for i := 0; i < 3; i++ {
		c, _, _, _ := newOpenAIResetRetryForward(t, upstream, nil)
		response := "{\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"content\":[{\"text\":\"hello\"}]}]}"
		upstream.responses = append(upstream.responses, &http.Response{StatusCode: 200, Header: http.Header{"X-Request-Id": {fmt.Sprint(i)}}, Body: io.NopCloser(strings.NewReader(response))})
		res, err := svc.Forward(c.Request.Context(), c, account, []byte("{\"model\":\"gpt-5.1\",\"input\":\"hello\"}"))
		require.NoError(t, err)
		require.True(t, res.UsageEstimated)
		events, _ := c.Get(OpsUpstreamErrorsKey)
		audit := events.([]*OpsUpstreamErrorEvent)
		require.NotEmpty(t, audit)
		require.Equal(t, "missing_usage", audit[len(audit)-1].Kind)
		require.True(t, audit[len(audit)-1].UsageEstimated)
		require.Equal(t, 2, res.Usage.OutputTokens)
		require.Equal(t, estimateOpenAIInputTokensConservative(upstream.bodies[i]), res.Usage.InputTokens)
		require.NoError(t, svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{Result: res, Account: account, User: &User{ID: 1}, APIKey: &APIKey{ID: 2}}))
		require.Positive(t, bills.lastCmd.BalanceCost)
		require.InDelta(t, bills.lastCmd.BalanceCost, logs.lastLog.ActualCost, 1e-12)
		if i < 2 {
			require.Empty(t, repo.tempUnschedCalls)
		}
	}
	require.Len(t, repo.tempUnschedCalls, 1)
	require.Equal(t, "missing_usage", repo.tempUnschedCalls[0].reason)
	require.True(t, repo.tempUnschedCalls[0].until.After(time.Now()))
}

func TestOpenAIPurchaseReplayEvidence(t *testing.T) {
	svc := &OpenAIGatewayService{}
	for _, tc := range []struct {
		status int
		body   string
		err    error
		want   openAICommitment
	}{
		{0, "", &net.DNSError{Err: "no such host"}, openAINotSent},
		{0, "", &net.OpError{Op: "dial", Err: io.EOF}, openAINotSent},
		{0, "", &net.OpError{Op: "socks connect", Err: io.EOF}, openAINotSent},
		{0, "", fmt.Errorf("SOCKS5 connect: %w", &net.OpError{Op: "socks connect", Err: io.EOF}), openAINotSent},
		{0, "", &net.OpError{Op: "proxyconnect", Err: io.EOF}, openAINotSent},
		{0, "", &net.OpError{Op: "read", Err: io.EOF}, openAIUnknown},
		{0, "", &net.OpError{Op: "write", Err: io.EOF}, openAIUnknown},
		{429, "{}", nil, openAIRejected},
		{429, "{\"id\":\"resp_received\"}", nil, openAIAccepted},
		{503, `{\"error\":{\"message\":\"no available capacity\"}}`, nil, openAIRejected},
		{502, `{\"error\":{\"code\":\"no_available_channel\"}}`, nil, openAIRejected},
		{502, `{\"error\":{\"message\":\"bad gateway\"}}`, nil, openAIUnknown},
		{504, `{}`, nil, openAIUnknown},
		{400, "data: {\"type\":\"response.created\"}\n\n", nil, openAIAccepted},
		{400, "{\"usage\":{\"input_tokens\":3}}", nil, openAIAccepted},
		{200, "", nil, openAIAccepted},
		{524, "", nil, openAIUnknown},
		{0, "", io.EOF, openAIUnknown},
	} {
		var resp *http.Response
		if tc.status > 0 {
			resp = &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}
		}
		p := &openAIPurchase{state: openAIUnknown}
		if tc.status == http.StatusBadGateway {
			p.account = &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"base_url": "https://relay.example"}}
		}
		svc.observeOpenAIHTTPPurchase(p, resp, tc.err)
		require.Equal(t, tc.want, p.state)
		require.Equal(t, tc.want == openAINotSent || tc.want == openAIRejected, p.canReplay())
	}
}

// 线上故障回归：SOCKS 代理连不上时请求从未发出，必须允许换号。
func TestOpenAIForwardUnreachableSOCKSProxyFailsOver(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().String()
	require.NoError(t, ln.Close())
	dialer, err := proxy.SOCKS5("tcp", addr, nil, proxy.Direct)
	require.NoError(t, err)
	_, dialErr := dialer.Dial("tcp", "chatgpt.com:443")
	require.ErrorContains(t, dialErr, "socks connect")

	upstream := &openAIResetRetryUpstream{errors: []error{&url.Error{Op: "Post", URL: "https://chatgpt.com/", Err: dialErr}}}
	c, rec, body, svc := newOpenAIResetRetryForward(t, upstream, nil)
	_, err = svc.Forward(c.Request.Context(), c, newOpenAIResetRetryAccount(), body)
	var failover *UpstreamFailoverError
	require.ErrorAs(t, err, &failover)
	require.True(t, failover.ShouldRetryNextAccount())
	require.False(t, failover.RetryableOnSameAccount)
	require.Zero(t, rec.Body.Len())
}

func TestOpenAIConservativeInputTokenEstimate(t *testing.T) {
	english := estimateOpenAIInputTokensConservative([]byte(`{"input":"` + strings.Repeat("a", 300) + `"}`))
	require.InDelta(t, 100, english, 8)
	chinese := estimateOpenAIInputTokensConservative([]byte(`{"input":"你好世界"}`))
	require.GreaterOrEqual(t, chinese, 4)
	image := []byte(`{"input":"data:image/png;base64,` + strings.Repeat("A", 2<<20) + `"}`)
	imageTokens := estimateOpenAIInputTokensConservative(image)
	require.Greater(t, imageTokens, 1600)
	require.Less(t, imageTokens, 5000)
}

func TestOpenAIPurchaseCachedLongContextFast(t *testing.T) {
	logs := &openAIRecordUsageLogRepoStub{inserted: true}
	svc := newOpenAIRecordUsageServiceForTest(logs, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	swapInOpenAILadderCatalog(t, svc)
	key := openAIRecordUsageAPIKeyWithGroup(svc, 123, true)
	key.Group.FreeOpenAIFast = false
	tier := "priority"
	account := &Account{ID: 42, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"base_url": "https://relay.example/v1"}, Extra: map[string]any{OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: true, "openai_long_context_billing_enabled": true}}
	res := &OpenAIForwardResult{RequestID: "cached", Model: "gpt-5.4-2026-03-05", ServiceTier: &tier, UpstreamResponseServiceTier: "default", Usage: OpenAIUsage{InputTokens: 300000, CacheReadInputTokens: 280000, OutputTokens: 2000}}
	require.NoError(t, svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{Result: res, Account: account, APIKey: key, User: &User{ID: 1}}))
	require.Equal(t, "priority", *logs.lastLog.ServiceTier)
	require.True(t, logs.lastLog.LongContextBillingApplied)
	require.Equal(t, 20000, logs.lastLog.InputTokens)
	require.Positive(t, logs.lastLog.CacheReadCost)
	require.InDelta(t, logs.lastLog.TotalCost*1.1, logs.lastLog.ActualCost, 1e-10)
}

func TestOpenAIPurchaseStageOverflowRetainsUsage(t *testing.T) {
	const first = "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_staged\",\"usage\":{\"input_tokens\":29}}}\n\n"
	line := "data: {\"type\":\"response.in_progress\",\"response\":{\"padding\":\"" + strings.Repeat("x", 1024*1024-256) + "\"}}\n\n"
	stream := first + strings.Repeat(line, 9)
	upstream := &openAIResetRetryUpstream{responses: []*http.Response{openAIResetRetryStreamResponse("overflow", io.NopCloser(strings.NewReader(stream)))}}
	c, rec, body, svc := newOpenAIResetRetryForward(t, upstream, nil)
	svc.cfg.Gateway.OpenAIFirstOutputTimeoutSeconds = 30
	svc.cfg.Gateway.MaxLineSize = 2 * 1024 * 1024
	result, err := svc.Forward(c.Request.Context(), c, newOpenAIResetRetryAccount(), body)
	require.ErrorIs(t, err, errOpenAIPurchaseInterrupted)
	require.Len(t, upstream.requests, 1)
	require.Empty(t, rec.Body.String())
	require.NotNil(t, result)
	require.Equal(t, 29, result.Usage.InputTokens)
	require.False(t, result.UsageEstimated)
}

func TestOpenAIPurchaseLegacyDeductionFailure(t *testing.T) {
	logs := &openAIRecordUsageLogRepoStub{}
	userRepo := &openAIRecordUsageUserRepoStub{deductErr: io.ErrUnexpectedEOF}
	svc := newOpenAIRecordUsageServiceForTest(logs, userRepo, &openAIRecordUsageSubRepoStub{}, nil)
	result := &OpenAIForwardResult{RequestID: "interrupted-billing", Model: "gpt-5.1", Usage: OpenAIUsage{InputTokens: 9, OutputTokens: 8}}
	err := svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{Result: result, APIKey: &APIKey{ID: 1}, User: &User{ID: 2}, Account: &Account{ID: 3, Platform: PlatformOpenAI}})
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	require.Equal(t, 1, userRepo.deductCalls)
	require.Positive(t, userRepo.lastAmount)
	require.Zero(t, logs.calls)
}

func TestOpenAIPurchaseMissingUsageStreakResets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		repo := &openaiTransportAccountRepoStub{}
		svc := &OpenAIGatewayService{accountRepo: repo}
		account := &Account{ID: 13, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
		for _, missing := range []bool{true, true, false, true, true} {
			svc.trackMissingOpenAIUsage(context.Background(), account, missing)
		}
		time.Sleep(3 * time.Minute)
		svc.trackMissingOpenAIUsage(context.Background(), account, true)
		require.Empty(t, repo.tempUnschedCalls)
	})
}

func TestOpenAIPurchaseStreamFailedAfterOutputWithoutUsageSkipsEstimation(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		for _, metered := range []bool{false, true} {
			t.Run(fmt.Sprintf("passthrough=%t/usage=%t", passthrough, metered), func(t *testing.T) {
				usageJSON := "null"
				if metered {
					usageJSON = `{"input_tokens":19,"output_tokens":3,"total_tokens":22}`
				}
				stream := strings.Join([]string{
					`data: {"type":"response.created","response":{"id":"resp_midfail","model":"gpt-6.2-sol","status":"in_progress"}}`,
					"",
					`data: {"type":"response.output_text.delta","delta":"partial answer"}`,
					"",
					`event: response.failed`,
					fmt.Sprintf(`data: {"type":"response.failed","response":{"id":"resp_midfail","model":"gpt-6.2-sol","status":"failed","error":{"code":"smart_route_stream_commit_failure","message":"upstream stream interrupted"},"usage":%s}}`, usageJSON),
					"",
				}, "\n")
				upstream := &openAIResetRetryUpstream{
					responses: []*http.Response{
						openAIResetRetryStreamResponse("midfail", io.NopCloser(strings.NewReader(stream))),
					},
				}
				c, _, body, svc := newOpenAIResetRetryForward(t, upstream, nil)
				account := newOpenAIResetRetryAccount()
				account.Type = AccountTypeAPIKey
				account.Credentials = map[string]any{"api_key": "test"}
				account.Extra = map[string]any{"openai_passthrough": passthrough}

				res, err := svc.Forward(c.Request.Context(), c, account, body)
				require.Error(t, err)
				require.Len(t, upstream.requests, 1)
				require.NotNil(t, res)
				require.False(t, res.UsageEstimated)

				if metered {
					require.True(t, res.HasBillableUsage())
					require.Equal(t, 19, res.Usage.InputTokens)
					require.Equal(t, 3, res.Usage.OutputTokens)
				} else {
					require.False(t, res.HasBillableUsage())
					require.Zero(t, res.Usage.InputTokens)
					require.Zero(t, res.Usage.OutputTokens)
					if raw, ok := c.Get(OpsUpstreamErrorsKey); ok {
						for _, ev := range raw.([]*OpsUpstreamErrorEvent) {
							require.NotEqual(t, "missing_usage", ev.Kind)
						}
					}
				}
			})
		}
	}

	t.Run("bare_error_after_output_without_usage", func(t *testing.T) {
		stream := strings.Join([]string{
			`data: {"type":"response.created","response":{"id":"resp_bare","model":"gpt-6.2-sol","status":"in_progress"}}`,
			"",
			`data: {"type":"response.output_text.delta","delta":"partial answer"}`,
			"",
			`event: error`,
			`data: {"type":"error","error":{"code":"server_error","message":"upstream crashed"}}`,
			"",
		}, "\n")
		upstream := &openAIResetRetryUpstream{
			responses: []*http.Response{
				openAIResetRetryStreamResponse("bare", io.NopCloser(strings.NewReader(stream))),
			},
		}
		c, _, body, svc := newOpenAIResetRetryForward(t, upstream, nil)
		account := newOpenAIResetRetryAccount()
		account.Type = AccountTypeAPIKey
		account.Credentials = map[string]any{"api_key": "test"}

		res, err := svc.Forward(c.Request.Context(), c, account, body)
		require.Error(t, err)
		require.NotNil(t, res)
		require.False(t, res.UsageEstimated)
		require.False(t, res.HasBillableUsage())
		require.Zero(t, res.Usage.InputTokens)
		require.Zero(t, res.Usage.OutputTokens)
	})
}
