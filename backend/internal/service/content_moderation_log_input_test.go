//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/typesafe"
	"github.com/stretchr/testify/require"
)

func TestContentModerationLogInputKeepsContextAndProtectsCredentials(t *testing.T) {
	contextText := `https://example.org/docs?id=42 550e8400-e29b-41d4-a716-446655440000 const hash = "0123456789abcdef0123456789abcdef";`
	require.Equal(t, contextText, redactModerationCredentials(contextText))
	for _, sample := range []string{
		`{"password":"private-canary with spaces"}`, `export OPENAI_API_KEY='private-canary'`,
		`Authorization: Bearer private-canary`, `Authorization: Basic private-canary`,
		`secretKey := "private-canary"`, `Authorization: Token private-canary`,
		`Cookie: a=one; b=private-canary`, `x-api-key: private-canary`,
		`https://user:private-canary@example.org/doc`, `https://example.org/doc?access_token=private-canary&lang=zh`,
		`https://example.org/doc?X-Amz-Signature=private-canary`, `sk-proj-private-canary`,
		`ghp_private_canary`, `eyJhbGciOi.private-canary.signature`,
		"-----BEGIN PRIVATE KEY-----\nprivate-canary\n-----END PRIVATE KEY-----",
	} {
		protected := redactModerationCredentials(sample)
		require.NotContains(t, protected, "canary")
		require.Contains(t, protected, "[已脱敏]")
	}
}

func TestContentModerationLogInputUpstreamErrorDoesNotEchoBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		http.Error(writer, "private-canary", http.StatusBadRequest)
	}))
	defer server.Close()
	cfg := defaultContentModerationConfig()
	cfg.BaseURL, cfg.RecordNonHits = server.URL, true
	cfg.APIKeys = []string{"test"}
	repo := &contentModerationTestRepo{}
	svc := &ContentModerationService{httpClient: server.Client(), repo: repo, inputEncryptor: reversibleEncryptor{}}
	decision := svc.checkSync(context.Background(), ContentModerationCheckInput{}, cfg, ContentModerationInput{Text: "input"}, "", nil, true)
	require.True(t, decision.Allowed)
	logs := repo.snapshotLogs()
	require.Len(t, logs, 1)
	require.Equal(t, "moderation api status 400", logs[0].Error)
	require.Empty(t, logs[0].EncryptedInput)
}

func TestContentModerationLogInputMatchesJevState(t *testing.T) {
	submitted := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var body typesafe.Request
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Error(err)
			writer.WriteHeader(http.StatusBadRequest)
			return
		}
		submitted <- body.State
		answers := map[string]any{}
		for _, category := range ContentModerationCategories() {
			answers[category] = map[string]any{"type": "noul", "noul": 0.99}
		}
		_ = json.NewEncoder(writer).Encode(map[string]any{"model": "jev-fixed", "answers": answers})
	}))
	defer server.Close()
	cfg := defaultContentModerationConfig()
	cfg.Engine, cfg.Model, cfg.BaseURL = "typesafe", "jev-latest", server.URL
	cfg.APIKeys = []string{"test"}
	cfg.Mode = ContentModerationModeObserve
	repo := &contentModerationTestRepo{}
	svc := &ContentModerationService{httpClient: server.Client(), repo: repo, inputEncryptor: reversibleEncryptor{}}
	text := "https://example.org/doc " + strings.Repeat("合成", maxModerationInputRunes) + "outside"
	body := reminderTestBody(t, ContentModerationProtocolOpenAIResponses, []string{"<system-reminder>skip this</system-reminder>", text})
	content := ExtractContentModerationInput(ContentModerationProtocolOpenAIResponses, body)
	require.Len(t, []rune(content.Text), maxModerationInputRunes)
	delay := 1
	decision := svc.checkSync(context.Background(), ContentModerationCheckInput{Body: body}, cfg, content, content.Hash(), &delay, false)
	require.True(t, decision.Allowed)
	logs := requireContentModerationLogCount(t, repo, 1)
	require.True(t, logs[0].Flagged)
	require.Contains(t, logs[0].InputExcerpt, "https://example.org/doc")
	require.Len(t, []rune(logs[0].InputExcerpt), maxFlaggedModerationExcerptRunes)
	detail, err := svc.GetLogInput(context.Background(), logs[0].ID)
	require.NoError(t, err)
	require.Equal(t, "moderation", detail.Source)
	require.Equal(t, <-submitted, detail.Text)
	require.Equal(t, trimRunes(text, maxModerationInputRunes), detail.Text)
}

func TestContentModerationLogInputKeywordUsesWholeCheckAndCountsEachHit(t *testing.T) {
	cfg := defaultContentModerationConfig()
	cfg.Enabled, cfg.AutoBanEnabled, cfg.BanThreshold = true, true, 2
	cfg.KeywordBlockingMode = ContentModerationKeywordModeKeywordOnly
	cfg.BlockedKeywords = []string{"marker"}
	raw, err := json.Marshal(cfg)
	require.NoError(t, err)
	repo := &contentModerationTestRepo{}
	users := &contentModerationTestUserRepo{user: &User{ID: 42, Role: RoleUser, Status: StatusActive}}
	settings := &contentModerationTestSettingRepo{values: map[string]string{
		SettingKeyRiskControlEnabled: "true", SettingKeyContentModerationConfig: string(raw),
	}}
	svc := ProvideContentModerationService(settings, repo, nil, nil, users, nil, nil, nil, reversibleEncryptor{})
	t.Cleanup(svc.Stop)
	text := strings.Repeat("字", maxModerationInputRunes+1) + " <system-reminder>marker</system-reminder>"
	body := []byte(`{"messages":[{"role":"user","content":"old"},{"role":"user","content":"` + text + `"}]}`)
	for attempt := 1; attempt <= 2; attempt++ {
		decision, err := svc.Check(context.Background(), ContentModerationCheckInput{UserID: 42, Protocol: ContentModerationProtocolOpenAIChat, Body: body})
		require.NoError(t, err)
		require.Equal(t, ContentModerationActionKeywordBlock, decision.Action)
		logs := requireContentModerationLogCount(t, repo, attempt)
		record := logs[attempt-1]
		require.Equal(t, attempt, record.ViolationCount)
		require.Equal(t, attempt == 2, record.AutoBanned)
		require.NotContains(t, record.InputExcerpt, "marker")
		require.NotEmpty(t, record.EncryptedInput)
	}
	detail, err := svc.GetLogInput(context.Background(), 2)
	require.NoError(t, err)
	require.Equal(t, &ContentModerationLogInput{Source: "keyword", Text: text}, detail)
	require.Len(t, users.updated, 1)
}

type failedInputEncryptor struct{ reversibleEncryptor }

func (failedInputEncryptor) Encrypt(value string) (string, error) {
	return "", errors.New(value)
}

func TestContentModerationLogInputFallbackAndLogOnly(t *testing.T) {
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&output, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	cfg := defaultContentModerationConfig()
	repo := &contentModerationTestRepo{}
	svc := &ContentModerationService{repo: repo, inputEncryptor: failedInputEncryptor{}}
	build := func(action string, flagged bool, text string) *ContentModerationLog {
		return svc.buildLog(ContentModerationCheckInput{riskControlLogOnly: true}, cfg, action, flagged, "", 0, nil, text, nil, nil, "")
	}
	failed := build(ContentModerationActionBlock, true, "private-canary")
	require.Empty(t, failed.EncryptedInput)
	require.NotContains(t, output.String(), "private-canary")
	require.Contains(t, output.String(), "input_encryption_failed")
	svc.inputEncryptor = reversibleEncryptor{}
	require.Empty(t, build(ContentModerationActionAllow, false, "clean").EncryptedInput)
	require.Empty(t, build(ContentModerationActionError, false, "error").EncryptedInput)
	require.Empty(t, build(ContentModerationActionBlock, true, "").EncryptedInput)
	hash := build(ContentModerationActionHashBlock, true, "hash input")
	require.Equal(t, ContentModerationActionAllow, hash.Action)
	hash.ID = 1
	repo.logs = []ContentModerationLog{*hash, {ID: 2, Flagged: true, EncryptedInput: "enc:unrelated-secret"}}
	detail, err := svc.GetLogInput(context.Background(), 1)
	require.NoError(t, err)
	require.Equal(t, &ContentModerationLogInput{Source: "hash", Text: "hash input"}, detail)
	detail, err = svc.GetLogInput(context.Background(), 2)
	require.Error(t, err)
	require.Nil(t, detail)
	require.NotContains(t, err.Error(), "unrelated-secret")
}
