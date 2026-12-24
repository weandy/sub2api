package routes

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/candy"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type fixtureAccounts struct {
	service.AccountRepository
	account *service.Account
}

func (f fixtureAccounts) GetByID(context.Context, int64) (*service.Account, error) {
	return f.account, nil
}

type fixtureCandyStore struct{ candy.Store }

func (s fixtureCandyStore) SaveRule(_ context.Context, r candy.Rule) (candy.Rule, error) {
	return r, nil
}

func TestCandyRoutes(t *testing.T) {
	account := &service.Account{ID: 5, Platform: "openai", Type: "oauth",
		Credentials: map[string]any{"model_mapping": map[string]any{"public-model": "mapped-model"}, "unrelated": "private-canary"},
		Extra:       map[string]any{"openai_responses_supported": false}}
	r := gin.New()
	group := r.Group("/api/v1/admin", func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyUserRole), service.RoleAdmin)
		c.Set("auth_method", c.GetHeader("Method"))
	})
	h := admin.NewCandyHandler(fixtureCandyStore{}, fixtureAccounts{account: account})
	registerCandyRoutes(group, &handler.Handlers{Admin: &handler.AdminHandlers{Candy: h}})
	call := func(auth string, method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		request := httptest.NewRequest(method, "/api/v1/admin/candy/"+path, strings.NewReader(body))
		request.Header.Set("Method", auth)
		r.ServeHTTP(w, request)
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		require.NotContains(t, w.Body.String(), "private-canary")
		return w
	}
	for path, method := range map[string]string{"accounts/5": "GET", "accounts/5/history": "GET", "accounts/5/rules": "PUT", "accounts/5/observations": "POST", "budget": "PUT"} {
		for _, auth := range []string{"", service.AuditAuthMethodAdminAPIKey, service.AuditAuthMethodMCPOAuth} {
			require.Equal(t, http.StatusForbidden, call(auth, method, path, "").Code)
		}
	}
	body, err := json.Marshal(map[string]any{"model": "public-model", "settings": candy.Defaults()})
	require.NoError(t, err)
	for auth, protocol := range map[string]string{"oauth": "responses", "apikey": "chat"} {
		account.Type = auth
		w := call(service.AuditAuthMethodJWT, "PUT", "accounts/5/rules", string(body))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var result struct {
			Data candy.Rule `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
		require.Equal(t, candy.Target{AccountID: 5, Auth: auth, Model: "public-model", Mapped: "mapped-model", Protocol: protocol, Version: candy.Version}, result.Data.Target)
	}
	for _, input := range []string{`{"api_key":"private-canary"}`, `{"mode":"online"}`, `{}{}`, strings.Repeat(" ", 16385) + "{}"} {
		require.Equal(t, 400, call(service.AuditAuthMethodJWT, "POST", "accounts/5/observations", input).Code)
	}
	account.Type = "setup-token"
	require.Equal(t, 400, call(service.AuditAuthMethodJWT, "PUT", "accounts/5/rules", string(body)).Code)
}
