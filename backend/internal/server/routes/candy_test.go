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

func TestCandyProbeGuards(t *testing.T) {
	r := gin.New()
	group := r.Group("/api/v1/admin", func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyUserRole), service.RoleAdmin)
		c.Set("auth_method", c.GetHeader("Method"))
		if c.GetHeader("Actor") == "user" {
			c.Set(string(middleware.ContextKeyUserRole), service.RoleUser)
		}
		if c.GetHeader("Actor") != "" {
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 17})
		}
	})
	h := admin.ProvideCandyHandler(nil, nil, nil, &candy.Probes{})
	registerCandyProbeRoutes(group, &handler.Handlers{Admin: &handler.AdminHandlers{Candy: h}})
	call := func(method, path, auth, actor string) int {
		req := httptest.NewRequest(method, "/api/v1/admin/candy/accounts/1/probes"+path, strings.NewReader(`{"unknown_field":true}`))
		req.Header.Set("Method", auth)
		req.Header.Set("Actor", actor)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code
	}
	jwt := service.AuditAuthMethodJWT
	for path, method := range map[string]string{"/shadow": "PUT", "/policy": "PUT", "/stop": "POST", "/plan": "PUT", "/review": "PUT", "/diagnose": "POST", "/unfreeze": "POST"} {
		require.Equal(t, 403, call(method, path, service.AuditAuthMethodAdminAPIKey, "actor"))
		require.Equal(t, 403, call(method, path, jwt, ""))
		require.Equal(t, 403, call(method, path, service.AuditAuthMethodMCPOAuth, "actor"))
		require.Equal(t, 403, call(method, path, jwt, "user"))
		// A signed-in administrator reaches strict input validation without TOTP.
		require.Equal(t, 400, call(method, path, jwt, "actor"))
	}
	require.Equal(t, 404, call("POST", "/receipt", jwt, "actor"))
	require.Equal(t, 403, call("GET", "/shadow", service.AuditAuthMethodAdminAPIKey, "actor"))
	require.Equal(t, 400, call("GET", "/shadow?days=3", jwt, "actor"))
	require.Equal(t, 403, call("GET", "", service.AuditAuthMethodAdminAPIKey, "actor"))
}

func TestCandySimulationGuards(t *testing.T) {
	for _, available := range []bool{false, true} {
		r := gin.New()
		group := r.Group("/api/v1/admin", func(c *gin.Context) {
			c.Set(string(middleware.ContextKeyUserRole), service.RoleAdmin)
			c.Set("auth_method", c.GetHeader("Method"))
			if c.GetHeader("Actor") != "" {
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 17})
			}
		})
		h := admin.NewCandyHandler(nil, nil)
		if available {
			h.Simulator = &candy.Simulator{}
		}
		registerCandySimulationRoutes(group, &handler.Handlers{Admin: &handler.AdminHandlers{Candy: h}}, func(c *gin.Context) { c.AbortWithStatus(http.StatusUnauthorized) })
		call := func(method, path, auth, actor string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(method, "/api/v1/admin/candy/simulation"+path, strings.NewReader(`{"url":"private-canary"}`))
			req.Header.Set("Method", auth)
			req.Header.Set("Actor", actor)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			require.NotContains(t, w.Body.String(), "private-canary")
			return w
		}
		jwt := service.AuditAuthMethodJWT
		status := call("GET", "/status", jwt, "")
		require.Equal(t, 200, status.Code)
		require.Equal(t, "no-store", status.Header().Get("Cache-Control"))
		if !available {
			require.Contains(t, status.Body.String(), `"available":false`)
			require.Equal(t, 404, call("POST", "/diagnose", jwt, "actor").Code)
			continue
		}
		require.Equal(t, 400, call("POST", "/preview", jwt, "actor").Code)
		for path, method := range map[string]string{"/policy": "PUT", "/stop": "POST", "/plan": "PUT", "/review": "PUT", "/diagnose": "POST", "/receipt": "POST", "/acknowledge": "POST"} {
			require.Equal(t, 403, call(method, path, service.AuditAuthMethodAdminAPIKey, "actor").Code)
			require.Equal(t, 403, call(method, path, jwt, "").Code)
			require.Equal(t, 401, call(method, path, jwt, "actor").Code)
		}
	}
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
