package reqctx

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
)

type ctxKey int

const (
	keyRequestID ctxKey = iota
	keyTraceID
	keyHop
)

// WithRequestID 将 request_id 写入上下文。
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, keyRequestID, id)
}

// RequestIDFrom 从上下文读取 request_id。
func RequestIDFrom(ctx context.Context) (string, bool) {
	v, ok := ctx.Value(keyRequestID).(string)
	return v, ok && v != ""
}

// WithTraceID 将跨服务链路 trace_id 写入上下文。
func WithTraceID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, keyTraceID, id)
}

// TraceIDFrom 从上下文读取 trace_id。
func TraceIDFrom(ctx context.Context) (string, bool) {
	v, ok := ctx.Value(keyTraceID).(string)
	return v, ok && v != ""
}

// WithHop 将 A2A 当前跳数写入上下文。
func WithHop(ctx context.Context, hop int) context.Context {
	return context.WithValue(ctx, keyHop, hop)
}

// HopFrom 从上下文读取 A2A 当前跳数。
func HopFrom(ctx context.Context) (int, bool) {
	v, ok := ctx.Value(keyHop).(int)
	return v, ok
}

// NewID 生成带前缀的随机唯一 ID，用于 request_id / run_id / trace_id。
func NewID(prefix string) string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return prefix + "0000000000000000"
	}
	return prefix + hex.EncodeToString(b[:])
}

// ParseTraceparent 从 W3C traceparent 请求头提取 32 位十六进制 trace_id。
// 格式：00-<trace_id>-<parent_id>-<flags>。格式不合法时返回空串。
func ParseTraceparent(header string) string {
	parts := strings.Split(strings.TrimSpace(header), "-")
	if len(parts) != 4 {
		return ""
	}
	traceID := parts[1]
	if len(traceID) != 32 || !isHex(traceID) {
		return ""
	}
	return traceID
}

// FormatTraceparent 使用给定 32 位 trace_id 构造合规的 W3C traceparent 请求头。
func FormatTraceparent(traceID string) string {
	if len(traceID) != 32 || !isHex(traceID) {
		var tb [16]byte
		_, _ = rand.Read(tb[:])
		traceID = hex.EncodeToString(tb[:])
	}
	var sb [8]byte
	_, _ = rand.Read(sb[:])
	return fmt.Sprintf("00-%s-%s-01", traceID, hex.EncodeToString(sb[:]))
}

func isHex(s string) bool {
	_, err := hex.DecodeString(s)
	return err == nil
}
