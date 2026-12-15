package admin

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"unicode/utf8"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/gin-gonic/gin"
)

type persistentProbeRequest struct {
	ModelID string `json:"model_id"`
}

func (h *AccountHandler) PersistentProbe(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		response.ErrorFrom(c, infraerrors.BadRequest("INVALID_ACCOUNT_ID", "Invalid account ID."))
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 4<<10))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		response.ErrorFrom(c, infraerrors.New(http.StatusRequestEntityTooLarge, "PROBE_REQUEST_TOO_LARGE", "Probe request is too large."))
		return
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	var req *persistentProbeRequest
	if err != nil || !utf8.Valid(body) || decoder.Decode(&req) != nil || req == nil ||
		!errors.Is(decoder.Decode(new(json.RawMessage)), io.EOF) {
		response.ErrorFrom(c, infraerrors.BadRequest("INVALID_PROBE_MODEL", "Enter a valid model ID."))
		return
	}
	result, err := h.accountTestService.ProbeOpenAIPersistent(c.Request.Context(), id, req.ModelID)
	if c.Request.Context().Err() != nil {
		return
	}
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, result)
}
