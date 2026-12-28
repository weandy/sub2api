//go:build unit

package admin

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type moderationInputRepo struct {
	moderationAccountsHandlerStubRepo
	log    service.ContentModerationLog
	reads  int
	filter service.ContentModerationLogFilter
}

func (repo *moderationInputRepo) ListLogs(_ context.Context, filter service.ContentModerationLogFilter) ([]service.ContentModerationLog, *pagination.PaginationResult, error) {
	repo.filter = filter
	return []service.ContentModerationLog{repo.log}, &pagination.PaginationResult{Total: 1, Page: 1, PageSize: 1}, nil
}

func TestContentModerationLogLookupByID(t *testing.T) {
	repo := &moderationInputRepo{log: service.ContentModerationLog{ID: 7, EncryptedInput: "private-canary"}}
	svc := service.NewContentModerationService(nil, repo, nil, nil, nil, nil, nil, nil)
	t.Cleanup(svc.Stop)
	h := NewContentModerationHandler(svc)
	r := gin.New()
	r.GET("/logs", func(c *gin.Context) {
		c.Set("auth_method", c.GetHeader("Method"))
		c.Set(string(middleware.ContextKeyUserRole), service.RoleAdmin)
	}, h.ListLogs)
	request := func(method, query string, expected int) {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/logs?log_id="+query, nil)
		req.Header.Set("Method", method)
		r.ServeHTTP(rec, req)
		require.Equal(t, expected, rec.Code)
		require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
		require.NotContains(t, rec.Body.String(), "private-canary")
	}
	for _, id := range []string{"", "0", "-1", "07", "1&log_id=2", "9007199254740992", "1.1", "2a"} {
		request(service.AuditAuthMethodJWT, id, http.StatusBadRequest)
	}
	request(service.AuditAuthMethodMCPOAuth, "7", http.StatusForbidden)
	request(service.AuditAuthMethodAdminAPIKey, "7", http.StatusForbidden)
	require.Zero(t, repo.filter.LogID)
	request(service.AuditAuthMethodJWT, "7&search=foo&page=2&from=invalid", http.StatusOK)
	require.EqualValues(t, 7, repo.filter.LogID)
	require.Equal(t, 1, repo.filter.Pagination.PageSize)
	require.Equal(t, 1, repo.filter.Pagination.Page)
	require.Empty(t, repo.filter.Search)
	require.Zero(t, repo.reads)
}

func (repo *moderationInputRepo) CreateLog(_ context.Context, log *service.ContentModerationLog) error {
	repo.log = *log
	return nil
}

func (repo *moderationInputRepo) GetLogInputCiphertext(_ context.Context, id int64) (string, error) {
	repo.reads++
	if id == 7 {
		return repo.log.EncryptedInput, nil
	}
	return "", nil
}

func TestContentModerationLogInputAdminSessionOnly(t *testing.T) {
	key := make([]byte, 32)
	_, err := rand.Read(key)
	require.NoError(t, err)
	encryptor, err := repository.NewAESEncryptor(&config.Config{Totp: config.TotpConfig{EncryptionKey: hex.EncodeToString(key)}})
	require.NoError(t, err)
	settings := &moderationAccountsHandlerSettingRepo{values: map[string]string{service.SettingKeyRiskControlEnabled: "true"}}
	repo := &moderationInputRepo{}
	svc := service.ProvideContentModerationService(settings, repo, nil, nil, nil, nil, nil, nil, encryptor)
	t.Cleanup(svc.Stop)
	prompt := strings.Repeat("图", 300) + " https://example.org/doc?id=42"
	svc.RecordImageSafetyEvent(context.Background(), service.ImageSafetyRecordInput{Prompt: prompt + " password=private-canary", UpstreamMessage: "upstream refusal"})
	require.NotEmpty(t, repo.log.EncryptedInput)
	require.NotContains(t, repo.log.EncryptedInput, "https://")
	public, err := json.Marshal(repo.log)
	require.NoError(t, err)
	require.NotContains(t, string(public), repo.log.EncryptedInput)
	require.Contains(t, string(public), "example.org")
	require.NotContains(t, string(public), "private-canary")

	handler := NewContentModerationHandler(svc)
	request := func(role, method, id string, status int) string {
		t.Helper()
		router := gin.New()
		router.GET("/logs/:id/input", func(ctx *gin.Context) {
			ctx.Set(string(middleware.ContextKeyUserRole), role)
			ctx.Set("auth_method", method)
		}, handler.GetLogInput)
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/logs/"+id+"/input", nil))
		require.Equal(t, status, recorder.Code)
		require.Equal(t, "no-store", recorder.Header().Get("Cache-Control"))
		payload := recorder.Body.String()
		require.NotContains(t, payload, "private-canary")
		require.NotContains(t, payload, "upstream refusal")
		require.NotContains(t, payload, repo.log.EncryptedInput)
		if status != http.StatusOK {
			require.NotContains(t, payload, "example.org")
		}
		return payload
	}
	request("", "", "7", http.StatusForbidden)
	request(service.RoleUser, service.AuditAuthMethodJWT, "7", http.StatusForbidden)
	request(service.RoleAdmin, service.AuditAuthMethodAdminAPIKey, "7", http.StatusForbidden)
	request(service.RoleAdmin, service.AuditAuthMethodJWT, "0", http.StatusBadRequest)
	require.Zero(t, repo.reads)
	request(service.RoleAdmin, service.AuditAuthMethodJWT, "8", http.StatusNotFound)
	success := request(service.RoleAdmin, service.AuditAuthMethodJWT, "7", http.StatusOK)
	require.Contains(t, success, `"source":"image_prompt"`)
	require.Contains(t, success, prompt)
	repo.log.EncryptedInput = "corrupt-ciphertext"
	request(service.RoleAdmin, service.AuditAuthMethodJWT, "7", http.StatusInternalServerError)
}
