package admin

import (
	"github.com/Wei-Shaw/sub2api/internal/candy"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func ProvideCandyHandler(store candy.Store, accounts service.AccountRepository, sim *candy.Simulator, probes *candy.Probes, totp *service.TotpService, users *service.UserService) *CandyHandler {
	h := NewCandyHandler(store, accounts)
	h.Simulator = sim
	h.Probes = probes
	// Paid operations always require a verified administrator session.
	h.ProbeStepUp = func(c *gin.Context) { middleware.EnforceStepUpAlways(c, totp, users) }
	return h
}

func (h *CandyHandler) SimulationStatus(c *gin.Context) {
	response.Success(c, gin.H{"available": h.Simulator != nil})
}

func (h *CandyHandler) Simulation(c *gin.Context) {
	var f candy.SimFilter
	if c.ShouldBindQuery(&f) != nil {
		candyResponse(c, nil, candy.ErrInvalid)
		return
	}
	data, err := h.Simulator.Dashboard(c.Request.Context(), f)
	candyResponse(c, data, err)
}

func (h *CandyHandler) SimPreview(c *gin.Context) {
	var cfg candy.SimSettings
	if !readCandy(c, &cfg) {
		return
	}
	pre, err := cfg.Preview()
	candyResponse(c, pre, err)
}

func (h *CandyHandler) SimPolicy(c *gin.Context) {
	var input candy.Policy
	if !readCandy(c, &input) {
		return
	}
	candyResponse(c, nil, h.Simulator.SavePolicy(c.Request.Context(), input, false))
}

func (h *CandyHandler) SimStop(c *gin.Context) {
	var input struct {
		Revision int64 `json:"revision"`
	}
	if !readCandy(c, &input) {
		return
	}
	err := h.Simulator.SavePolicy(c.Request.Context(), candy.Policy{Budget: candy.Budget{Revision: input.Revision}}, true)
	if err != nil {
		candyResponse(c, nil, err)
		return
	}
	h.Simulation(c)
}

func (h *CandyHandler) SimPlan(c *gin.Context) {
	var input candy.EditPlan
	if !readCandy(c, &input) {
		return
	}
	actor, _ := middleware.GetAuthSubjectFromContext(c)
	saved, err := h.Simulator.SavePlan(c.Request.Context(), actor.UserID, input)
	candyResponse(c, saved, err)
}

func (h *CandyHandler) SimDiagnose(c *gin.Context) {
	var input candy.Diagnostic
	if !readCandy(c, &input) {
		return
	}
	actor, _ := middleware.GetAuthSubjectFromContext(c)
	id, err := h.Simulator.Diagnose(c.Request.Context(), actor.UserID, input)
	candyResponse(c, gin.H{"id": id}, err)
}

func (h *CandyHandler) SimAcknowledge(c *gin.Context) {
	var input struct {
		Revision int64 `json:"revision"`
	}
	if readCandy(c, &input) {
		candyResponse(c, nil, h.Simulator.Acknowledge(c.Request.Context(), input.Revision))
	}
}

func (h *CandyHandler) SimReceipt(c *gin.Context) {
	var input struct {
		ID int64 `json:"id"`
	}
	if readCandy(c, &input) {
		candyResponse(c, nil, h.Simulator.DeliverReceipt(c.Request.Context(), input.ID))
	}
}

func (h *CandyHandler) SimReview(c *gin.Context) {
	var input candy.Review
	if !readCandy(c, &input) {
		return
	}
	actor, _ := middleware.GetAuthSubjectFromContext(c)
	candyResponse(c, nil, h.Simulator.Review(c.Request.Context(), actor.UserID, input))
}
