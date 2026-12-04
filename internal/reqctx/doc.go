// Package reqctx 负责在 context.Context 中传递请求级标识（request_id、trace_id、hop）
// 并提供自动将其附加到 slog 日志记录的 Handler 包装器。
package reqctx
