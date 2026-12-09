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
	// ErrUserRequired 表示多用户模式下请求没有带用户标识。
	ErrUserRequired = errors.New("runner: user is required in multi-user mode")
	// ErrInvalidUser 表示用户标识含有不允许的字符。
	ErrInvalidUser = errors.New("runner: user must match [A-Za-z0-9][A-Za-z0-9._-]{0,63}")
	// ErrEnvNotAllowed 表示请求想设置的环境变量不在服务端允许的名单里。
	ErrEnvNotAllowed = errors.New("runner: env name not allowed by agent.runenv")
	// ErrInteractiveDisabled 表示多用户模式下不提供长驻的双向会话。
	ErrInteractiveDisabled = errors.New("runner: interactive sessions are disabled in multi-user mode")
	// ErrNoResultEvent 表示 Claude Code 进程退出前未输出标准 result 事件。
	ErrNoResultEvent = errors.New("runner: claude exited without result event")
)
