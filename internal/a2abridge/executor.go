package a2abridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"strings"
	"sync"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"

	"github.com/chinayin/agentbox-serve/internal/runner"
)

// Runner 抽象 Claude Code 执行器，便于在单元测试中替换实现。
type Runner interface {
	Execute(ctx context.Context, runID string, req runner.RunRequest, onEvent runner.StreamCallback) (*runner.RunResult, error)
}

// Executor 实现官方 a2asrv.AgentExecutor，将 A2A Task 生命周期映射到 Claude Code 执行器。
type Executor struct {
	agentName string
	runner    Runner

	mu       sync.Mutex
	cancels  map[a2a.TaskID]context.CancelFunc
	sessions map[sessionKey]string // （用户, A2A contextId）-> Claude Code session_id
}

// sessionKey 把会话归到用户名下：别的用户拿同一个 contextId 接不上这段会话。
type sessionKey struct {
	user      string
	contextID string
}

// NewExecutor 创建 A2A 协议执行器。
func NewExecutor(agentName string, r Runner) *Executor {
	if r == nil {
		panic("a2abridge: NewExecutor: runner must not be nil")
	}
	return &Executor{
		agentName: agentName,
		runner:    r,
		cancels:   make(map[a2a.TaskID]context.CancelFunc),
		sessions:  make(map[sessionKey]string),
	}
}

// Execute 执行一次 A2A 任务，按标准状态机依次产出 submitted -> working -> artifact -> completed/failed/canceled。
func (e *Executor) Execute(ctx context.Context, execCtx *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		if execCtx.StoredTask == nil && !yield(a2a.NewSubmittedTask(execCtx, execCtx.Message), nil) {
			return
		}
		req, err := e.buildRunRequest(execCtx)
		if err != nil {
			e.emitFailed(execCtx, err.Error(), yield)
			return
		}
		if !yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateWorking, nil), nil) {
			return
		}
		e.executeAndEmit(ctx, execCtx, req, yield)
	}
}

func (e *Executor) executeAndEmit(
	ctx context.Context,
	execCtx *a2asrv.ExecutorContext,
	req runner.RunRequest,
	yield func(a2a.Event, error) bool,
) {
	runCtx, cancel := context.WithCancel(ctx)
	e.registerCancel(execCtx.TaskID, cancel)
	defer e.unregisterCancel(execCtx.TaskID, cancel)

	res, runErr := e.runner.Execute(runCtx, string(execCtx.TaskID), req, nil)
	if runErr != nil {
		e.emitErrorStatus(execCtx, runErr, yield)
		return
	}
	if res.SessionID != "" && execCtx.ContextID != "" {
		e.rememberSession(sessionKey{user: req.User, contextID: execCtx.ContextID}, res.SessionID)
	}
	if res.Status != runner.StatusSucceeded {
		errMsg := res.Error
		if errMsg == "" {
			errMsg = "agent execution failed"
		}
		e.emitFailed(execCtx, errMsg, yield)
		return
	}
	if !yield(e.buildArtifactEvent(execCtx, res), nil) {
		return
	}
	_ = yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCompleted, nil), nil)
}

func (e *Executor) emitFailed(execCtx *a2asrv.ExecutorContext, msg string, yield func(a2a.Event, error) bool) {
	failMsg := a2a.NewMessageForTask(a2a.MessageRoleAgent, execCtx, a2a.NewTextPart(msg))
	_ = yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateFailed, failMsg), nil)
}

// Cancel 取消正在执行的 A2A 任务进程组，并产出标准 canceled 状态事件。
func (e *Executor) Cancel(ctx context.Context, execCtx *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		e.mu.Lock()
		cancel := e.cancels[execCtx.TaskID]
		delete(e.cancels, execCtx.TaskID)
		e.mu.Unlock()

		if cancel != nil {
			cancel()
			slog.InfoContext(ctx, "a2abridge: task canceled", "task_id", string(execCtx.TaskID))
		}
		_ = yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCanceled, nil), nil)
	}
}

func (e *Executor) buildRunRequest(execCtx *a2asrv.ExecutorContext) (runner.RunRequest, error) {
	prompt, err := extractPrompt(execCtx.Message)
	if err != nil {
		return runner.RunRequest{}, err
	}
	user, runEnv, err := identityFrom(execCtx.ServiceParams)
	if err != nil {
		return runner.RunRequest{}, err
	}
	req := runner.RunRequest{
		Prompt:    prompt,
		User:      user,
		Env:       runEnv,
		SessionID: e.lookupSession(sessionKey{user: user, contextID: execCtx.ContextID}),
	}
	applyMetadata(&req, execCtx.Metadata)
	return req, nil
}

func extractPrompt(msg *a2a.Message) (string, error) {
	if msg == nil {
		return "", ErrEmptyMessage
	}
	sections := partsText(msg.Parts)
	if len(sections) == 0 {
		return "", ErrEmptyMessage
	}
	return strings.Join(sections, "\n"), nil
}

func applyMetadata(req *runner.RunRequest, meta map[string]any) {
	if len(meta) == 0 {
		return
	}
	applyStringMeta(req, meta)
	applyNumericMeta(req, meta)
	if tools := stringSliceFromAny(meta["allowed_tools"]); len(tools) > 0 {
		req.AllowedTools = tools
	}
	if schema, ok := meta["output_schema"]; ok && schema != nil {
		if raw, err := json.Marshal(schema); err == nil {
			req.OutputSchema = raw
		}
	}
}

func applyStringMeta(req *runner.RunRequest, meta map[string]any) {
	if v, ok := meta["model"].(string); ok && v != "" {
		req.Model = v
	}
	if v, ok := meta["workdir"].(string); ok && v != "" {
		req.WorkDir = v
	}
	if v, ok := meta["append_system_prompt"].(string); ok && v != "" {
		req.AppendSystemPrompt = v
	}
}

func applyNumericMeta(req *runner.RunRequest, meta map[string]any) {
	if v, ok := meta["max_budget_usd"].(float64); ok && v > 0 {
		req.MaxBudgetUSD = &v
	}
	if v, ok := meta["timeout_seconds"].(float64); ok && v > 0 {
		req.TimeoutSeconds = int(v)
	}
	if v, ok := meta["max_turns"].(float64); ok && v > 0 {
		req.MaxTurns = int(v)
	}
}

func stringSliceFromAny(v any) []string {
	rawSlice, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(rawSlice))
	for _, item := range rawSlice {
		if s, ok := item.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

func (e *Executor) buildArtifactEvent(execCtx *a2asrv.ExecutorContext, res *runner.RunResult) *a2a.TaskArtifactUpdateEvent {
	part := buildResultPart(res)
	ev := a2a.NewArtifactEvent(execCtx, part)
	ev.LastChunk = true
	ev.Artifact.Name = fmt.Sprintf("%s-result", e.agentName)
	ev.Artifact.Metadata = map[string]any{
		"agent":             e.agentName,
		"claude_session_id": res.SessionID,
		"usage": map[string]any{
			"input_tokens":                res.Usage.InputTokens,
			"output_tokens":               res.Usage.OutputTokens,
			"cache_creation_input_tokens": res.Usage.CacheCreationInputTokens,
			"cache_read_input_tokens":     res.Usage.CacheReadInputTokens,
		},
		"total_cost_usd": res.TotalCostUSD,
		"num_turns":      res.NumTurns,
		"duration_ms":    res.DurationMS,
	}
	return ev
}

func buildResultPart(res *runner.RunResult) *a2a.Part {
	if len(res.StructuredOutput) > 0 {
		var parsed any
		if err := json.Unmarshal(res.StructuredOutput, &parsed); err == nil {
			part := a2a.NewDataPart(parsed)
			part.MediaType = "application/json"
			return part
		}
	}
	part := a2a.NewTextPart(res.Result)
	part.MediaType = "text/plain"
	return part
}

func (e *Executor) emitErrorStatus(execCtx *a2asrv.ExecutorContext, err error, yield func(a2a.Event, error) bool) {
	state := a2a.TaskStateFailed
	if errors.Is(err, context.Canceled) {
		state = a2a.TaskStateCanceled
	}
	msg := a2a.NewMessageForTask(a2a.MessageRoleAgent, execCtx, a2a.NewTextPart(err.Error()))
	_ = yield(a2a.NewStatusUpdateEvent(execCtx, state, msg), nil)
}

func (e *Executor) registerCancel(id a2a.TaskID, cancel context.CancelFunc) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.cancels[id] = cancel
}

func (e *Executor) unregisterCancel(id a2a.TaskID, cancel context.CancelFunc) {
	cancel()
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.cancels, id)
}

func (e *Executor) rememberSession(key sessionKey, sessionID string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.sessions[key] = sessionID
}

func (e *Executor) lookupSession(key sessionKey) string {
	if key.contextID == "" {
		return ""
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.sessions[key]
}
