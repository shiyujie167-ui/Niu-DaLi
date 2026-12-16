package controller

import (
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

// GetClaudeTimestampShadowMetrics returns process-local counters for the
// opt-in Thinking timestamp overlay. Admin authentication protects the route.
func GetClaudeTimestampShadowMetrics(c *gin.Context) {
	common.ApiSuccess(c, service.ClaudeTimestampShadowMetrics())
}
