package httpapi

import (
	"github.com/gin-gonic/gin"
)

// HealthHandler 提供存活性与就绪性探针，同时兼容 /health/live、/health/ready 与 /healthz。
type HealthHandler struct {
	agentName string
	version   string
}

// NewHealthHandler 创建健康检查处理器。
func NewHealthHandler(agentName, version string) *HealthHandler {
	return &HealthHandler{
		agentName: agentName,
		version:   version,
	}
}

// HandleHealth 返回服务状态摘要。
func (h *HealthHandler) HandleHealth(c *gin.Context) {
	WriteOK(c, gin.H{
		"status":  "ok",
		"agent":   h.agentName,
		"version": h.version,
	})
}
