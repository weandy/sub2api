package admin

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/candy"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

type CandyHandler struct {
	ProbeStepUp gin.HandlerFunc
	Probes      *candy.Probes
	Simulator   *candy.Simulator
	store       candy.Store
	accounts    service.AccountRepository
}

func NewCandyHandler(store candy.Store, accounts service.AccountRepository) *CandyHandler {
	return &CandyHandler{store: store, accounts: accounts}
}

func readCandy(c *gin.Context, body any) bool {
	d := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10))
	d.DisallowUnknownFields()
	if d.Decode(body) != nil || d.Decode(new(any)) != io.EOF {
		response.BadRequest(c, "Invalid candy input")
		return false
	}
	return true
}

func candyResponse(c *gin.Context, data any, err error) {
	switch {
	case err == nil:
		response.Success(c, data)
	case errors.Is(err, candy.ErrConflict):
		response.ErrorWithDetails(c, http.StatusConflict, err.Error(), "CANDY_CONFLICT", nil)
	case errors.Is(err, candy.ErrDuplicate):
		response.ErrorWithDetails(c, http.StatusConflict, err.Error(), "CANDY_DUPLICATE", nil)
	case errors.Is(err, candy.ErrTiming):
		response.ErrorWithDetails(c, http.StatusConflict, err.Error(), "CANDY_TIMING", nil)
	case errors.Is(err, candy.ErrInvalid):
		response.BadRequest(c, err.Error())
	case errors.Is(err, service.ErrAccountNotFound):
		response.NotFound(c, "Account not found")
	default:
		response.InternalError(c, "Candy storage unavailable")
	}
}

func (h *CandyHandler) account(c *gin.Context) *service.Account {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		response.BadRequest(c, "Invalid account")
		return nil
	}
	a, err := h.accounts.GetByID(c.Request.Context(), id)
	if err != nil {
		candyResponse(c, nil, err)
		return nil
	}
	if a == nil || a.ID != id || a.IsShadow() || a.IsSyntheticUITest() || !(a.IsOpenAIOAuth() || a.IsOpenAIApiKey()) {
		response.BadRequest(c, "Expected a direct OpenAI OAuth or API Key account")
		return nil
	}
	return a
}

func candyTarget(a *service.Account, model string) (candy.Target, error) {
	if !candy.ValidModel(model) || !a.IsModelSupported(model) {
		return candy.Target{}, candy.ErrInvalid
	}
	mapped := model
	if !a.IsOpenAIPassthroughEnabled() {
		mapped = a.GetMappedModel(model)
	}
	if !candy.ValidModel(mapped) {
		return candy.Target{}, candy.ErrInvalid
	}
	protocol := "responses"
	if a.IsOpenAIApiKey() && !openai_compat.ShouldUseResponsesAPI(a.Extra) {
		protocol = "chat"
	}
	return candy.Target{AccountID: a.ID, Model: model, Mapped: mapped, Protocol: protocol, Auth: a.Type, Version: candy.Version}, nil
}

func (h *CandyHandler) Overview(c *gin.Context) {
	a := h.account(c)
	if a == nil {
		return
	}
	data, err := h.store.Overview(c.Request.Context(), a.ID)
	// The account test catalog may perform live discovery. Use local names only.
	data.Models = []string{}
	for model := range a.GetModelMapping() {
		if candy.ValidModel(model) {
			data.Models = append(data.Models, model)
		}
	}
	if len(data.Models) == 0 {
		for _, model := range openai.DefaultModels {
			if a.IsModelSupported(model.ID) {
				data.Models = append(data.Models, model.ID)
			}
		}
	}
	sort.Strings(data.Models)
	candyResponse(c, data, err)
}

func (h *CandyHandler) SaveBudget(c *gin.Context) {
	var b candy.Budget
	if !readCandy(c, &b) {
		return
	}
	saved, err := h.store.SaveBudget(c.Request.Context(), b)
	candyResponse(c, saved, err)
}

func (h *CandyHandler) SaveRule(c *gin.Context) {
	var req struct {
		ID       int64          `json:"id"`
		Revision int64          `json:"revision"`
		Model    string         `json:"model"`
		Settings candy.Settings `json:"settings"`
	}
	if !readCandy(c, &req) {
		return
	}
	a := h.account(c)
	if a == nil {
		return
	}
	target, err := candyTarget(a, req.Model)
	if err != nil {
		candyResponse(c, nil, err)
		return
	}
	saved, err := h.store.SaveRule(c.Request.Context(), candy.Rule{ID: req.ID, Revision: req.Revision, Target: target, Settings: req.Settings})
	candyResponse(c, saved, err)
}

func (h *CandyHandler) Record(c *gin.Context) {
	var req struct {
		RuleID   int64          `json:"rule_id"`
		Revision int64          `json:"revision"`
		Model    string         `json:"model"`
		Mode     string         `json:"mode"`
		Samples  []candy.Sample `json:"samples"`
	}
	if !readCandy(c, &req) {
		return
	}
	if req.Mode != "diagnostic" && req.Mode != "replay" {
		candyResponse(c, nil, candy.ErrInvalid)
		return
	}
	a := h.account(c)
	if a == nil {
		return
	}
	target, err := candyTarget(a, req.Model)
	if err != nil {
		candyResponse(c, nil, err)
		return
	}
	results, err := h.store.Record(c.Request.Context(), candy.Rule{ID: req.RuleID, Revision: req.Revision, Target: target}, req.Mode == "diagnostic", req.Samples)
	candyResponse(c, results, err)
}

func (h *CandyHandler) History(c *gin.Context) {
	a := h.account(c)
	if a == nil {
		return
	}
	id, err := strconv.ParseInt(c.Query("rule_id"), 10, 64)
	days, _ := strconv.Atoi(c.DefaultQuery("days", "1"))
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	if err != nil || id <= 0 {
		candyResponse(c, nil, candy.ErrInvalid)
		return
	}
	data, err := h.store.History(c.Request.Context(), a.ID, id, days, page)
	candyResponse(c, data, err)
}
