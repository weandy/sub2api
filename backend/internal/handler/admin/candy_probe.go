package admin

import (
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/candy"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/gin-gonic/gin"
)

func probeAccount(c *gin.Context) int64 {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		candyResponse(c, nil, candy.ErrInvalid)
		return 0
	}
	return id
}

func (h *CandyHandler) ProbeDashboard(c *gin.Context) {
	id := probeAccount(c)
	if id == 0 {
		return
	}
	var filter candy.SimFilter
	if c.ShouldBindQuery(&filter) != nil {
		candyResponse(c, nil, candy.ErrInvalid)
		return
	}
	data, err := h.Probes.Dashboard(c.Request.Context(), id, filter)
	candyResponse(c, data, err)
}

func (h *CandyHandler) ShadowHistory(c *gin.Context) {
	id := probeAccount(c)
	if id == 0 {
		return
	}
	var query struct {
		Days int   `form:"days"`
		Plan int64 `form:"plan"`
	}
	if c.ShouldBindQuery(&query) != nil {
		candyResponse(c, nil, candy.ErrInvalid)
		return
	}
	view, err := h.Probes.ShadowHistory(c.Request.Context(), id, query.Plan, query.Days)
	candyResponse(c, view, err)
}

func (h *CandyHandler) ShadowSettings(c *gin.Context) {
	id := probeAccount(c)
	var input candy.ShadowSettings
	if id == 0 || !readCandy(c, &input) {
		return
	}
	actor, _ := middleware.GetAuthSubjectFromContext(c)
	candyResponse(c, nil, h.Probes.SaveShadow(c.Request.Context(), id, actor.UserID, input))
}

func (h *CandyHandler) ProbePreview(c *gin.Context) {
	var cfg candy.ProbeSettings
	id := probeAccount(c)
	if id == 0 || !readCandy(c, &cfg) {
		return
	}
	if cfg.Identity == "" {
		candyResponse(c, nil, candy.ErrInvalid)
		return
	}
	data, err := h.Probes.Preflight(c.Request.Context(), id, cfg)
	candyResponse(c, data, err)
}

func (h *CandyHandler) ProbePolicy(c *gin.Context) {
	var input struct {
		candy.Policy
		Currency string `json:"currency"`
	}
	if probeAccount(c) == 0 || !readCandy(c, &input) {
		return
	}
	if input.Currency != "USD" {
		candyResponse(c, nil, candy.ErrInvalid)
		return
	}
	candyResponse(c, nil, h.Probes.SavePolicy(c.Request.Context(), input.Policy, false))
}

func (h *CandyHandler) ProbeStop(c *gin.Context) {
	var input struct {
		Revision int64 `json:"revision"`
	}
	if probeAccount(c) == 0 || !readCandy(c, &input) {
		return
	}
	if err := h.Probes.SavePolicy(c.Request.Context(), candy.Policy{Budget: candy.Budget{Revision: input.Revision}}, true); err != nil {
		candyResponse(c, nil, err)
		return
	}
	h.ProbeDashboard(c)
}

func (h *CandyHandler) ProbeUnfreeze(c *gin.Context) {
	var input struct {
		Revision int64 `json:"revision"`
	}
	if probeAccount(c) == 0 || !readCandy(c, &input) {
		return
	}
	actor, _ := middleware.GetAuthSubjectFromContext(c)
	candyResponse(c, nil, h.Probes.Unfreeze(c.Request.Context(), actor.UserID, input.Revision))
}

func (h *CandyHandler) ProbePlan(c *gin.Context) {
	var input candy.ProbeEdit
	id := probeAccount(c)
	if id == 0 || !readCandy(c, &input) {
		return
	}
	if !input.Archive && !input.Pause && input.Settings.Identity == "" {
		candyResponse(c, nil, candy.ErrInvalid)
		return
	}
	actor, _ := middleware.GetAuthSubjectFromContext(c)
	saved, err := h.Probes.SavePlan(c.Request.Context(), id, actor.UserID, input)
	candyResponse(c, saved, err)
}

func (h *CandyHandler) ProbeDiagnose(c *gin.Context) {
	var d candy.Diagnostic
	id := probeAccount(c)
	if id == 0 || !readCandy(c, &d) {
		return
	}
	actor, _ := middleware.GetAuthSubjectFromContext(c)
	attempt, err := h.Probes.Diagnose(c.Request.Context(), id, actor.UserID, d)
	candyResponse(c, gin.H{"id": attempt}, err)
}

func (h *CandyHandler) ProbeReview(c *gin.Context) {
	var review candy.Review
	id := probeAccount(c)
	if id == 0 || !readCandy(c, &review) {
		return
	}
	actor, _ := middleware.GetAuthSubjectFromContext(c)
	candyResponse(c, nil, h.Probes.Review(c.Request.Context(), id, actor.UserID, review))
}
