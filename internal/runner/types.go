package runner

import (
	"encoding/json"
	"time"
)

// RunStatus 表示单次执行或异步任务的生命周期状态。
type RunStatus string

const (
	// StatusQueued 任务已入队等待执行。
	StatusQueued RunStatus = "queued"
	// StatusRunning 任务正在执行中。
	StatusRunning RunStatus = "running"
	// StatusSucceeded 任务执行成功。
	StatusSucceeded RunStatus = "succeeded"
	// StatusFailed 任务执行失败。
	StatusFailed RunStatus = "failed"
	// StatusTimeout 任务超时终止。
	StatusTimeout RunStatus = "timeout"
	// StatusCanceled 任务被调用方主动取消。
	StatusCanceled RunStatus = "canceled"
)

// Options 定义 ClaudeRunner 的服务端默认护栏与配置。
type Options struct {
	AgentName      string
	Binary         string
	BaseWorkDir    string
	PermissionMode string
	DefaultTools   []string
	// ExtraArgs 原样追加到 claude 命令行末尾，只能由服务端配置（如 --tools、--strict-mcp-config）。
	ExtraArgs []string
	// PassEnv 是子进程可继承的环境变量白名单，条目以 * 结尾时按前缀匹配；为空表示全部继承。
	PassEnv []string
	// RunEnv 是请求可以按次设置的环境变量名单。
	RunEnv []string
	// UserConfigRoot 非空即启用多用户模式：请求必须带用户，每个用户用自己的配置目录。
	UserConfigRoot    string
	SystemPrompt      string
	MaxConcurrency    int
	MaxBudgetUSD      float64
	DefaultTimeout    time.Duration
	MaxTimeout        time.Duration
	IncludeTraceEvent bool
}

// RunRequest 描述一次对 Claude Code 的结构化调用入参。
type RunRequest struct {
	Prompt             string            `json:"prompt"`
	SessionID          string            `json:"session_id,omitempty"`
	User               string            `json:"user,omitempty"`
	Env                map[string]string `json:"env,omitempty"`
	Model              string            `json:"model,omitempty"`
	WorkDir            string            `json:"workdir,omitempty"`
	AppendSystemPrompt string            `json:"append_system_prompt,omitempty"`
	AllowedTools       []string          `json:"allowed_tools,omitempty"`
	OutputSchema       json.RawMessage   `json:"output_schema,omitempty"`
	MaxTurns           int               `json:"max_turns,omitempty"`
	MaxBudgetUSD       *float64          `json:"max_budget_usd,omitempty"`
	TimeoutSeconds     int               `json:"timeout_seconds,omitempty"`
}

// Usage 汇总单次推理的 token 与缓存命中用量。
type Usage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
}

// RunResult 描述一次 Claude Code 调用的结构化出参。
type RunResult struct {
	RunID            string          `json:"run_id"`
	Agent            string          `json:"agent"`
	User             string          `json:"user,omitempty"`
	Status           RunStatus       `json:"status"`
	SessionID        string          `json:"session_id,omitempty"`
	Result           string          `json:"result,omitempty"`
	StructuredOutput json.RawMessage `json:"structured_output,omitempty"`
	Usage            Usage           `json:"usage"`
	TotalCostUSD     float64         `json:"total_cost_usd"`
	NumTurns         int             `json:"num_turns"`
	DurationMS       int64           `json:"duration_ms"`
	Error            string          `json:"error,omitempty"`
	CreatedAt        time.Time       `json:"created_at"`
	FinishedAt       *time.Time      `json:"finished_at,omitempty"`
}

// StreamEvent 表示 Claude Code --output-format stream-json 吐出的一条原始事件。
type StreamEvent struct {
	Type string          `json:"type"`
	Raw  json.RawMessage `json:"raw"`
}

// StreamCallback 用于实时消费 Claude Code 的流式事件。返回非 nil 错误时提前中止。
type StreamCallback func(ev StreamEvent) error
