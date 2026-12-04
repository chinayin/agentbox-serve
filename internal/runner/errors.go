package runner

import "errors"

var (
	// ErrEmptyPrompt 表示请求缺少提示词。
	ErrEmptyPrompt = errors.New("runner: prompt must not be empty")
	// ErrTooManyConcurrent 表示容器内正在执行的推理数已达到并发上限。
	ErrTooManyConcurrent = errors.New("runner: concurrent execution limit reached")
	// ErrInvalidWorkDir 表示请求指定的工作目录越出了允许的根工作区。
	ErrInvalidWorkDir = errors.New("runner: workdir escapes base workspace")
	// ErrInvalidSchema 表示传入的 output_schema 不是合法的 JSON 对象。
	ErrInvalidSchema = errors.New("runner: output_schema must be valid json")
	// ErrRunNotFound 表示指定的异步任务不存在。
	ErrRunNotFound = errors.New("runner: run not found")
	// ErrNoResultEvent 表示 Claude Code 进程退出前未输出标准 result 事件。
	ErrNoResultEvent = errors.New("runner: claude exited without result event")
)
