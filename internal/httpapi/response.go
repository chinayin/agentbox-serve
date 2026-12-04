package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/chinayin/agentbox-serve/internal/reqctx"
)

// 规范错误码定义（遵循团队 HTTP 规范）。
const (
	CodeOK                 = 0
	CodeInvalidParam       = 4000
	CodeUnauthorized       = 4010
	CodeInvalidToken       = 4011
	CodeForbidden          = 4030
	CodeNotFound           = 4040
	CodeLoopDetected       = 4220
	CodeTooManyRequests    = 4290
	CodeInternalError      = 5000
	CodeServiceUnavailable = 5030
	CodeGatewayTimeout     = 5040
)

type okResponse struct {
	Code     int    `json:"code"`
	Message  string `json:"message"`
	Data     any    `json:"data,omitempty"`
	Metadata any    `json:"metadata,omitempty"`
}

type errResponse struct {
	Code      int    `json:"code"`
	Message   string `json:"message"`
	Errors    any    `json:"errors,omitempty"`
	RequestID string `json:"request_id,omitempty"`
}

// WriteOK 使用统一成功信封写出 JSON 响应。
func WriteOK(c *gin.Context, data any) {
	c.JSON(http.StatusOK, okResponse{
		Code:    CodeOK,
		Message: "ok",
		Data:    data,
	})
}

// WriteAccepted 使用统一成功信封写出 202 Accepted 响应，适用于异步任务提交。
func WriteAccepted(c *gin.Context, data any) {
	c.JSON(http.StatusAccepted, okResponse{
		Code:    CodeOK,
		Message: "accepted",
		Data:    data,
	})
}

// WriteErr 使用统一错误信封写出错误响应，自动附带上下文中的 request_id。
func WriteErr(c *gin.Context, httpStatus, code int, msg string) {
	rid, _ := reqctx.RequestIDFrom(c.Request.Context())
	c.JSON(httpStatus, errResponse{
		Code:      code,
		Message:   msg,
		RequestID: rid,
	})
}
