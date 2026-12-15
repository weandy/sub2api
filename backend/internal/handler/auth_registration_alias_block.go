package handler

import (
	"errors"
	"net/http"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func handleRegistrationEmailAliasCallbackError(c *gin.Context, frontendCallback string, err error) bool {
	if !errors.Is(err, service.ErrEmailAliasNotAllowed) {
		return false
	}
	secure := isRequestHTTPS(c)
	clearOAuthPendingSessionCookie(c, secure)
	clearOAuthPendingBrowserCookie(c, secure)
	if c.Request.Method == http.MethodGet {
		redirectOAuthError(c, frontendCallback, infraerrors.Reason(err), infraerrors.Message(err), "")
	} else {
		response.ErrorFrom(c, err)
	}
	return true
}
