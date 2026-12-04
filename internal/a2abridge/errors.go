package a2abridge

import "errors"

var (
	// ErrAgentNotFound 表示在已配置的 peer 列表中未发现指定名称或技能的在线 Agent。
	ErrAgentNotFound = errors.New("a2abridge: target agent not found")
	// ErrEmptyMessage 表示收到的 A2A 消息中不包含可执行的文本或数据内容。
	ErrEmptyMessage = errors.New("a2abridge: message has no text or data parts")
)
