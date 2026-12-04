package reqctx

import (
	"context"
	"log/slog"
)

// ContextHandler 包装底层 slog.Handler，自动把 ctx 中的 request_id、trace_id 与 a2a_hop 注入日志。
type ContextHandler struct {
	slog.Handler
}

// Handle 将上下文中的追踪字段附加到每条日志记录后交由底层 Handler 输出。
func (h ContextHandler) Handle(ctx context.Context, r slog.Record) error {
	if id, ok := RequestIDFrom(ctx); ok {
		r.AddAttrs(slog.String("request_id", id))
	}
	if id, ok := TraceIDFrom(ctx); ok {
		r.AddAttrs(slog.String("trace_id", id))
	}
	if hop, ok := HopFrom(ctx); ok && hop > 0 {
		r.AddAttrs(slog.Int("a2a_hop", hop))
	}
	return h.Handler.Handle(ctx, r)
}

// WithAttrs 保留 ContextHandler 包装，避免子 logger 丢失上下文注入能力。
func (h ContextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return ContextHandler{Handler: h.Handler.WithAttrs(attrs)}
}

// WithGroup 保留 ContextHandler 包装。
func (h ContextHandler) WithGroup(name string) slog.Handler {
	return ContextHandler{Handler: h.Handler.WithGroup(name)}
}
