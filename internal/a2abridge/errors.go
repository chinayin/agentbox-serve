package a2abridge

import "errors"

var (
	// ErrAgentNotFound 表示在已配置的 peer 列表中未发现指定名称或技能的在线 Agent。
	ErrAgentNotFound = errors.New("a2abridge: target agent not found")
	// ErrEmptyMessage 表示收到的 A2A 消息中不包含可执行的文本或数据内容。
	ErrEmptyMessage = errors.New("a2abridge: message has no text or data parts")
	// ErrInvalidRunEnv 表示请求头里的按次环境变量不是 base64url 编码的 JSON 对象。
	ErrInvalidRunEnv = errors.New("a2abridge: " + HeaderRunEnv + " must be a base64url encoded json object")
)
