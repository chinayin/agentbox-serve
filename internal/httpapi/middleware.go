package httpapi

import (
	"context"
	"crypto/subtle"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/chinayin/agentbox-serve/internal/reqctx"
)

type slogBridge struct {
	level slog.Level
}

func (w slogBridge) Write(p []byte) (int, error) {
	msg := strings.TrimSpace(string(p))
	if msg != "" {
		slog.Log(context.Background(), w.level, msg, "source", "gin")
	}
	return len(p), nil
}

// ConfigureGinLogging 重定向 Gin 内部日志与恢复输出到 slog，防止绕过结构化日志。
func ConfigureGinLogging() {
	gin.DefaultWriter = slogBridge{level: slog.LevelInfo}
	gin.DefaultErrorWriter = slogBridge{level: slog.LevelError}
	gin.DebugPrintRouteFunc = func(method, path, handler string, _ int) {
		slog.Debug("httpapi: route registered", "method", method, "path", path, "handler", handler)
	}
}

// Recovery 捕获 handler panic 并输出统一错误体。
func Recovery() gin.HandlerFunc {
	return gin.CustomRecovery(func(c *gin.Context, recovered any) {
		slog.ErrorContext(c.Request.Context(), "httpapi: panic recovered", "panic", recovered)
		WriteErr(c, http.StatusInternalServerError, CodeInternalError, "服务内部错误，请稍后重试")
		c.Abort()
	})
}

// RequestID 复用入站 X-Request-Id 或生成新 ID，并提取 W3C traceparent 中的 trace_id 写入上下文。
func RequestID() gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		rid := strings.TrimSpace(c.GetHeader("X-Request-Id"))
		if rid == "" {
			rid = reqctx.NewID("req_")
		}
		ctx = reqctx.WithRequestID(ctx, rid)

		if tid := reqctx.ParseTraceparent(c.GetHeader("traceparent")); tid != "" {
			ctx = reqctx.WithTraceID(ctx, tid)
		}

		c.Request = c.Request.WithContext(ctx)
		c.Header("X-Request-Id", rid)
		c.Next()
	}
}

// AccessLog 输出单请求结构化访问日志，自动跳过健康探针路径。
func AccessLog(skipPaths ...string) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()

		path := c.Request.URL.Path
		if slices.Contains(skipPaths, path) {
			return
		}
		route := c.FullPath()
		if route == "" {
			route = path
		}
		slog.InfoContext(
			c.Request.Context(),
			"httpapi: access",
			"method", c.Request.Method,
			"route", route,
			"status", c.Writer.Status(),
			"duration_ms", time.Since(start).Milliseconds(),
		)
	}
}

// BearerAuth 使用常量时间比较校验 Authorization: Bearer <token>。
// 当 expectedToken 为空时不启用鉴权（仅适用于本机或受信任内部回环）。
func BearerAuth(expectedToken string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if expectedToken == "" {
			c.Next()
			return
		}
		raw := c.GetHeader("Authorization")
		token, ok := strings.CutPrefix(raw, "Bearer ")
		if !ok || token == "" {
			WriteErr(c, http.StatusUnauthorized, CodeUnauthorized, "缺少 Bearer 鉴权令牌")
			c.Abort()
			return
		}
		if subtle.ConstantTimeCompare([]byte(token), []byte(expectedToken)) != 1 {
			WriteErr(c, http.StatusUnauthorized, CodeInvalidToken, "鉴权令牌无效")
			c.Abort()
			return
		}
		c.Next()
	}
}

// HopGuard 解析 X-A2A-Hop 并阻断超过最大跳数的请求，防止多 Agent 递归死循环。
func HopGuard(maxHops int) gin.HandlerFunc {
	if maxHops <= 0 {
		maxHops = 3
	}
	return func(c *gin.Context) {
		hop := 0
		if raw := strings.TrimSpace(c.GetHeader("X-A2A-Hop")); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil || parsed < 0 {
				WriteErr(c, http.StatusBadRequest, CodeInvalidParam, "X-A2A-Hop 必须为非负整数")
				c.Abort()
				return
			}
			hop = parsed
		}
		if hop >= maxHops {
			slog.WarnContext(c.Request.Context(), "httpapi: a2a loop blocked", "hop", hop, "max_hops", maxHops)
			WriteErr(c, http.StatusUnprocessableEntity, CodeLoopDetected, "超过 A2A 最大调用跳数限制")
			c.Abort()
			return
		}
		ctx := reqctx.WithHop(c.Request.Context(), hop)
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	}
}
