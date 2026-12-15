//go:build unit

package handler

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestRegistrationEmailAliasOAuthCallbackResponse(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		t.Run(method, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(method, "/callback", nil)
			require.True(t, handleRegistrationEmailAliasCallbackError(c, "/auth/oauth/callback", service.ErrEmailAliasNotAllowed))
			cookies := rec.Result().Cookies()
			require.Len(t, cookies, 2)
			for _, cookie := range cookies {
				require.Less(t, cookie.MaxAge, 0)
			}
			if method == http.MethodGet {
				require.Equal(t, http.StatusFound, rec.Code)
				location, err := url.Parse(rec.Header().Get("Location"))
				require.NoError(t, err)
				values, err := url.ParseQuery(location.Fragment)
				require.NoError(t, err)
				require.Equal(t, "EMAIL_ALIAS_NOT_ALLOWED", values.Get("error"))
			} else {
				require.Equal(t, http.StatusBadRequest, rec.Code)
				require.Contains(t, rec.Body.String(), `"reason":"EMAIL_ALIAS_NOT_ALLOWED"`)
			}
		})
	}
}
