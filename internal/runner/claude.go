package runner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	defaultBinary      = "claude"
	defaultTimeout     = 180 * time.Second
	defaultMaxTimeout  = 600 * time.Second
	maxScannerLineSize = 8 * 1024 * 1024 // 单行事件最大 8MB，避免长 tool_result 截断
	killGracePeriod    = 3 * time.Second
)

// ClaudeRunner 负责以受控子进程组方式执行 Claude Code CLI。
type ClaudeRunner struct {
	opts    Options
	limiter *Limiter
	scopes  *scopeRegistry
}

// NewClaudeRunner 创建 ClaudeRunner 实例并补全安全默认值。
func NewClaudeRunner(opts Options) *ClaudeRunner {
	if opts.Binary == "" {
		opts.Binary = defaultBinary
	}
	if opts.BaseWorkDir == "" {
		opts.BaseWorkDir = "/workspace"
	}
	if opts.DefaultTimeout <= 0 {
		opts.DefaultTimeout = defaultTimeout
	}
	if opts.MaxTimeout <= 0 {
		opts.MaxTimeout = defaultMaxTimeout
	}
	if opts.UserConfigRoot != "" {
		// 相对路径会随子进程工作目录漂移，这里固定成绝对路径；Abs 只在取不到当前目录时失败，此时保留原值。
		if abs, err := filepath.Abs(opts.UserConfigRoot); err == nil {
			opts.UserConfigRoot = abs
		}
	}
	return &ClaudeRunner{
		opts:    opts,
		limiter: NewLimiter(opts.MaxConcurrency),
		scopes:  newScopeRegistry(),
	}
}

// Execute 执行一次 Claude Code 推理；若 onEvent 非空，则会实时回调每条 stream-json 事件。
func (r *ClaudeRunner) Execute(ctx context.Context, runID string, req RunRequest, onEvent StreamCallback) (*RunResult, error) {
	if strings.TrimSpace(req.Prompt) == "" {
		return nil, ErrEmptyPrompt
	}
	if err := r.validateUser(req.User); err != nil {
		return nil, err
	}
	workDir, err := r.resolveWorkDir(req.WorkDir)
	if err != nil {
		return nil, err
	}
	args, err := r.buildArgs(req)
	if err != nil {
		return nil, err
	}
	env, err := r.buildChildEnv(ctx, req)
	if err != nil {
		return nil, err
	}

	release, err := r.limiter.Acquire(ctx, req.SessionID)
	if err != nil {
		return nil, err
	}
	defer release()

	// 运行密钥写在最后：请求即使被允许设置同名变量，生效的也是服务端生成的这一个。
	runKey, closeScope, err := r.scopes.open(newRunScope(ctx, req))
	if err != nil {
		return nil, err
	}
	defer closeScope()
	env = append(env, runKeyEnvName+"="+runKey)

	timeout := r.effectiveTimeout(req.TimeoutSeconds)
	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	res, err := r.runProcess(execCtx, ctx, runID, workDir, args, env, onEvent)
	if res != nil {
		res.User = req.User
	}
	return res, err
}

// buildArgs 将 RunRequest 与服务端默认护栏映射为 claude CLI 参数。
func (r *ClaudeRunner) buildArgs(req RunRequest) ([]string, error) {
	args := []string{
		"-p", req.Prompt,
		"--output-format", "stream-json",
		"--verbose",
	}
	if r.opts.PermissionMode != "" {
		args = append(args, "--permission-mode", r.opts.PermissionMode)
	}
	if tools := r.selectTools(req.AllowedTools); len(tools) > 0 {
		args = append(args, "--allowedTools", strings.Join(tools, ","))
	}
	if sp := mergeSystemPrompt(r.opts.SystemPrompt, req.AppendSystemPrompt); sp != "" {
		args = append(args, "--append-system-prompt", sp)
	}
	if req.SessionID != "" {
		args = append(args, "--resume", req.SessionID)
	}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	if req.MaxTurns > 0 {
		args = append(args, "--max-turns", strconv.Itoa(req.MaxTurns))
	}
	if budget, ok := r.effectiveBudget(req.MaxBudgetUSD); ok {
		args = append(args, "--max-budget-usd", strconv.FormatFloat(budget, 'f', -1, 64))
	}
	if len(bytes.TrimSpace(req.OutputSchema)) > 0 {
		if !json.Valid(req.OutputSchema) {
			return nil, ErrInvalidSchema
		}
		args = append(args, "--json-schema", string(bytes.TrimSpace(req.OutputSchema)))
	}
	return append(args, r.opts.ExtraArgs...), nil
}

// selectTools 决定本次运行的免确认工具。服务端配置了列表时它是上限：请求只能从中挑，不能加。
func (r *ClaudeRunner) selectTools(requested []string) []string {
	if len(requested) == 0 {
		return r.opts.DefaultTools
	}
	if len(r.opts.DefaultTools) == 0 {
		return requested
	}
	var kept []string
	for _, tool := range requested {
		if slices.Contains(r.opts.DefaultTools, tool) {
			kept = append(kept, tool)
		}
	}
	return kept
}

func mergeSystemPrompt(base, extra string) string {
	base = strings.TrimSpace(base)
	extra = strings.TrimSpace(extra)
	switch {
	case base == "":
		return extra
	case extra == "":
		return base
	default:
		return base + "\n" + extra
	}
}

func (r *ClaudeRunner) effectiveBudget(reqBudget *float64) (float64, bool) {
	limit := r.opts.MaxBudgetUSD
	if reqBudget != nil && *reqBudget > 0 {
		if limit > 0 && *reqBudget > limit {
			return limit, true
		}
		return *reqBudget, true
	}
	if limit > 0 {
		return limit, true
	}
	return 0, false
}

func (r *ClaudeRunner) effectiveTimeout(reqSec int) time.Duration {
	d := r.opts.DefaultTimeout
	if reqSec > 0 {
		d = time.Duration(reqSec) * time.Second
	}
	if d > r.opts.MaxTimeout {
		return r.opts.MaxTimeout
	}
	return d
}

// resolveWorkDir 校验请求子目录必须严格落在 BaseWorkDir 之下，防止目录穿越。
func (r *ClaudeRunner) resolveWorkDir(sub string) (string, error) {
	base, err := filepath.Abs(r.opts.BaseWorkDir)
	if err != nil {
		return "", fmt.Errorf("runner: resolve base workdir: %w", err)
	}
	if strings.TrimSpace(sub) == "" {
		return base, nil
	}
	if filepath.IsAbs(sub) {
		return "", ErrInvalidWorkDir
	}
	joined := filepath.Clean(filepath.Join(base, sub))
	rel, err := filepath.Rel(base, joined)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", ErrInvalidWorkDir
	}
	return joined, nil
}

func (r *ClaudeRunner) runProcess(
	execCtx, parentCtx context.Context,
	runID, workDir string,
	args, env []string,
	onEvent StreamCallback,
) (*RunResult, error) {
	startedAt := time.Now().UTC()
	cmd := exec.Command(r.opts.Binary, args...)
	cmd.Dir = workDir
	cmd.Env = env
	cmd.Stdin = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("runner: stdout pipe: %w", err)
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("runner: start %s: %w", r.opts.Binary, err)
	}
	slog.InfoContext(execCtx, "runner: claude process started", "run_id", runID, "pid", cmd.Process.Pid)

	stopWatch := watchProcessGroup(execCtx, cmd)
	resultEv, streamErr := consumeStreamJSON(stdout, onEvent)
	waitErr := cmd.Wait()
	stopWatch()

	return r.finalizeResult(execCtx, parentCtx, runID, startedAt, resultEv, streamErr, waitErr, stderrBuf.String())
}

// watchProcessGroup 在 ctx 结束时向整个子进程组发送 SIGTERM，宽限期后升级为 SIGKILL。
func watchProcessGroup(ctx context.Context, cmd *exec.Cmd) func() {
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			terminateProcessGroup(cmd.Process.Pid)
		case <-done:
		}
	}()
	return func() { close(done) }
}

func terminateProcessGroup(pid int) {
	if pid <= 0 {
		return
	}
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	timer := time.NewTimer(killGracePeriod)
	defer timer.Stop()
	<-timer.C
	_ = syscall.Kill(-pid, syscall.SIGKILL)
}

type claudeResultPayload struct {
	Type             string          `json:"type"`
	IsError          bool            `json:"is_error"`
	SessionID        string          `json:"session_id"`
	Result           string          `json:"result"`
	StructuredOutput json.RawMessage `json:"structured_output"`
	TotalCostUSD     float64         `json:"total_cost_usd"`
	NumTurns         int             `json:"num_turns"`
	DurationMS       int64           `json:"duration_ms"`
	Usage            Usage           `json:"usage"`
}

func consumeStreamJSON(r io.Reader, onEvent StreamCallback) (*claudeResultPayload, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), maxScannerLineSize)

	var resultEv *claudeResultPayload
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var envelope struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(line, &envelope); err != nil {
			continue
		}
		rawCopy := append(json.RawMessage(nil), line...)
		if envelope.Type == "result" {
			var parsed claudeResultPayload
			if err := json.Unmarshal(rawCopy, &parsed); err == nil {
				resultEv = &parsed
			}
		}
		if onEvent != nil {
			if err := onEvent(StreamEvent{Type: envelope.Type, Raw: rawCopy}); err != nil {
				return resultEv, err
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return resultEv, fmt.Errorf("runner: scan stdout: %w", err)
	}
	return resultEv, nil
}

func (r *ClaudeRunner) finalizeResult(
	execCtx, parentCtx context.Context,
	runID string,
	startedAt time.Time,
	resultEv *claudeResultPayload,
	streamErr, waitErr error,
	stderrText string,
) (*RunResult, error) {
	finishedAt := time.Now().UTC()
	durationMS := finishedAt.Sub(startedAt).Milliseconds()
	res := &RunResult{
		RunID:      runID,
		Agent:      r.opts.AgentName,
		DurationMS: durationMS,
		CreatedAt:  startedAt,
		FinishedAt: &finishedAt,
	}

	if status, errMsg, terminated := classifyCancellation(execCtx, parentCtx); terminated {
		res.Status = status
		res.Error = errMsg
		return res, execCtx.Err()
	}
	if resultEv == nil {
		res.Status = StatusFailed
		res.Error = summarizeFailure(streamErr, waitErr, stderrText)
		return res, fmt.Errorf("%w: %s", ErrNoResultEvent, res.Error)
	}

	res.SessionID = resultEv.SessionID
	res.Result = resultEv.Result
	res.StructuredOutput = resultEv.StructuredOutput
	res.Usage = resultEv.Usage
	res.TotalCostUSD = resultEv.TotalCostUSD
	res.NumTurns = resultEv.NumTurns
	if resultEv.DurationMS > 0 {
		res.DurationMS = resultEv.DurationMS
	}
	if resultEv.IsError {
		res.Status = StatusFailed
		res.Error = resultEv.Result
		return res, nil
	}
	res.Status = StatusSucceeded
	return res, nil
}

func classifyCancellation(execCtx, parentCtx context.Context) (RunStatus, string, bool) {
	if execCtx.Err() == nil {
		return "", "", false
	}
	if errors.Is(execCtx.Err(), context.DeadlineExceeded) && parentCtx.Err() == nil {
		return StatusTimeout, "execution timed out", true
	}
	return StatusCanceled, "execution canceled", true
}

func summarizeFailure(streamErr, waitErr error, stderrText string) string {
	trimmed := strings.TrimSpace(stderrText)
	if len(trimmed) > 512 {
		trimmed = trimmed[:512]
	}
	if trimmed != "" {
		return trimmed
	}
	if streamErr != nil {
		return streamErr.Error()
	}
	if waitErr != nil {
		return waitErr.Error()
	}
	return "unknown claude failure"
}
