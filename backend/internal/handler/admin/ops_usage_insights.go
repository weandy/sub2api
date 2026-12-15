package admin

import (
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func respondOpsUsageInsights(c *gin.Context, result *service.OpsErrorLogList) {
	pages := result.Total / result.PageSize
	if result.Total%result.PageSize != 0 {
		pages++
	}
	response.Success(c, struct {
		response.PaginatedData
		Insights *service.OpsUsageInsights `json:"insights"`
	}{
		PaginatedData: response.PaginatedData{
			Items:    result.Errors,
			Total:    int64(result.Total),
			Page:     result.Page,
			PageSize: result.PageSize,
			Pages:    max(1, pages),
		},
		Insights: result.Insights,
	})
}
