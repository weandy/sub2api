package routes

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAdminNotificationRoutesRequireJWTAndStepUp(t *testing.T) {
	r := gin.New()
	admin := r.Group("/admin", func(c *gin.Context) {
		c.Set("auth_method", c.GetHeader("Method"))
		c.Set(string(middleware.ContextKeyUserRole), c.GetHeader("Role"))
	})
	h := &handler.Handlers{Admin: &handler.AdminHandlers{}}
	stepUp := func(c *gin.Context) { c.AbortWithStatus(http.StatusLocked) }
	registerSettingsRoutes(admin, h, stepUp)
	registerContentModerationRoutes(admin, h, stepUp)
	for _, route := range []struct{ method, path string }{
		{"GET", "/settings/notification-channels"},
		{"GET", "/settings/notification-channels/options"},
		{"GET", "/risk-control/admin-notifications"},
		{"PUT", "/settings/notification-channels"},
		{"PUT", "/risk-control/admin-notifications"},
		{"POST", "/settings/notification-channels/ch_1/test"},
		{"PUT", "/settings/email-templates/CONTENT_MODERATION.ADMIN_ALERT/zh"},
		{"POST", "/settings/email-templates/%20content_moderation.admin_alert%20/en/restore-official"},
	} {
		for _, identity := range []struct{ role, method string }{
			{"", ""}, {service.RoleAdmin, ""}, {service.RoleUser, service.AuditAuthMethodJWT},
			{service.RoleAdmin, service.AuditAuthMethodAdminAPIKey}, {service.RoleAdmin, service.AuditAuthMethodMCPOAuth},
			{service.RoleAdmin, service.AuditAuthMethodJWT},
		} {
			expected := http.StatusForbidden
			if identity.role == service.RoleAdmin && identity.method == service.AuditAuthMethodJWT {
				if route.method == "GET" {
					continue
				}
				expected = http.StatusLocked
			}
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(route.method, "/admin"+route.path, nil)
			req.Header.Set("Role", identity.role)
			req.Header.Set("Method", identity.method)
			r.ServeHTTP(rec, req)
			require.Equal(t, expected, rec.Code, route.path)
			require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
		}
	}
}

func TestAdminNotificationTemplateGateLeavesUserTemplatesAlone(t *testing.T) {
	r := gin.New()
	r.PUT("/:event", notificationTemplateWrite(func(c *gin.Context) { c.AbortWithStatus(403) }),
		func(c *gin.Context) { c.Status(http.StatusNoContent) })
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest("PUT", "/content_moderation.warning", nil))
	require.Equal(t, http.StatusNoContent, rec.Code)
}
