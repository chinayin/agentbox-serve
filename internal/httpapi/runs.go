package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/chinayin/agentbox-serve/internal/reqctx"
	"github.com/chinayin/agentbox-serve/internal/runner"
)

// runExecutor 抽象 RunsHandler 所需的最小执行器接口。
type runExecutor interface {
	Execute(ctx context.Context, runID string, req runner.RunRequest, onEvent runner.StreamCallback) (*runner.RunResult, error)
}

// runRegistry 抽象异步任务状态存储接口。
type runRegistry interface {
	Create(runID, agentName, user string, cancel context.CancelFunc) runner.RunResult
	Complete(res runner.RunResult)
	Get(runID, user string) (runner.RunResult, bool)
	Cancel(runID, user string) (runner.RunResult, error)
}

// createRunDTO 描述 POST /v1/runs 的请求体（snake_case JSON 字段）。
type createRunDTO struct {
	Prompt             string            `json:"prompt"`
	Mode               string            `json:"mode,omitempty"`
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

// RunsHandler 处理 /v1/runs 资源的同步、SSE 流式与异步任务接口。
type RunsHandler struct {
	agentName string
	executor  runExecutor
	store     runRegistry
}

// NewRunsHandler 创建 RunsHandler 实例，要求依赖非空。
func NewRunsHandler(agentName string, executor runExecutor, store runRegistry) *RunsHandler {
	if executor == nil {
		panic("httpapi: NewRunsHandler: executor must not be nil")
	}
	if store == nil {
		panic("httpapi: NewRunsHandler: store must not be nil")
	}
	return &RunsHandler{
		agentName: agentName,
		executor:  executor,
		store:     store,
	}
}

// HandleCreate 处理 POST /v1/runs，支持 sync（默认）、stream（SSE）与 async 三种模式。
func (h *RunsHandler) HandleCreate(c *gin.Context) {
	var dto createRunDTO
	if err := c.ShouldBindJSON(&dto); err != nil {
		WriteErr(c, http.StatusBadRequest, CodeInvalidParam, "请求体 JSON 格式不正确")
		return
	}
	req := dto.toRunRequest()
	mode := dto.Mode
	if mode == "" {
		mode = "sync"
	}

	switch mode {
	case "sync":
		h.handleSync(c, req)
	case "stream":
		h.handleStream(c, req)
	case "async":
		h.handleAsync(c, req)
	default:
		WriteErr(c, http.StatusBadRequest, CodeInvalidParam, "mode 仅支持 sync、stream 或 async")
	}
}

// HandleGet 处理 GET /v1/runs/:id，返回异步任务最新状态与结果。
// 任务创建时带了 user 的，查询必须用 ?user= 给出同一个用户，否则按不存在处理。
func (h *RunsHandler) HandleGet(c *gin.Context) {
	id := c.Param("id")
	if id == "" {
		WriteErr(c, http.StatusBadRequest, CodeInvalidParam, "缺少任务 ID")
		return
	}
	res, ok := h.store.Get(id, c.Query("user"))
	if !ok {
		WriteErr(c, http.StatusNotFound, CodeNotFound, "任务不存在")
		return
	}
	WriteOK(c, res)
}

// HandleCancel 处理 POST /v1/runs/:id/cancel，中止运行中的异步任务进程组。归属规则同 HandleGet。
func (h *RunsHandler) HandleCancel(c *gin.Context) {
	id := c.Param("id")
	if id == "" {
		WriteErr(c, http.StatusBadRequest, CodeInvalidParam, "缺少任务 ID")
		return
	}
	res, err := h.store.Cancel(id, c.Query("user"))
	if err != nil {
		if errors.Is(err, runner.ErrRunNotFound) {
			WriteErr(c, http.StatusNotFound, CodeNotFound, "任务不存在")
			return
		}
		slog.ErrorContext(c.Request.Context(), "httpapi: cancel run failed", "run_id", id, "error", err)
		WriteErr(c, http.StatusInternalServerError, CodeInternalError, "取消任务失败")
		return
	}
	WriteOK(c, res)
}

func (h *RunsHandler) handleSync(c *gin.Context, req runner.RunRequest) {
	ctx := c.Request.Context()
	runID := reqctx.NewID("run_")
	res, err := h.executor.Execute(ctx, runID, req, nil)
	if err != nil {
		writeRunnerErr(c, ctx, err)
		return
	}
	WriteOK(c, res)
}

func (h *RunsHandler) handleStream(c *gin.Context, req runner.RunRequest) {
	ctx := c.Request.Context()
	runID := reqctx.NewID("run_")

	flusher, ok := c.Writer.(http.Flusher)
	if !ok {
		WriteErr(c, http.StatusInternalServerError, CodeInternalError, "当前响应不支持流式输出")
		return
	}

	headersWritten := false
	writeSSE := func(ev runner.StreamEvent) error {
		if !headersWritten {
			c.Header("Content-Type", "text/event-stream; charset=utf-8")
			c.Header("Cache-Control", "no-cache")
			c.Header("Connection", "keep-alive")
			c.Status(http.StatusOK)
			headersWritten = true
		}
		if _, err := fmt.Fprintf(c.Writer, "event: %s\ndata: %s\n\n", ev.Type, ev.Raw); err != nil {
			return err
		}
		flusher.Flush()
		return nil
	}

	_, err := h.executor.Execute(ctx, runID, req, writeSSE)
	if err != nil && !headersWritten {
		writeRunnerErr(c, ctx, err)
		return
	}
	if err != nil {
		slog.WarnContext(ctx, "httpapi: stream run terminated with error", "run_id", runID, "error", err)
	}
}

func (h *RunsHandler) handleAsync(c *gin.Context, req runner.RunRequest) {
	if req.Prompt == "" {
		WriteErr(c, http.StatusBadRequest, CodeInvalidParam, "prompt 不能为空")
		return
	}
	runID := reqctx.NewID("run_")
	bgCtx, cancel := context.WithCancel(context.WithoutCancel(c.Request.Context()))
	initial := h.store.Create(runID, h.agentName, req.User, cancel)

	go func() {
		defer cancel()
		res, err := h.executor.Execute(bgCtx, runID, req, nil)
		if res != nil {
			h.store.Complete(*res)
			return
		}
		if err != nil {
			slog.WarnContext(bgCtx, "httpapi: async run failed before result", "run_id", runID, "error", err)
			failed := initial
			failed.Status = runner.StatusFailed
			failed.Error = err.Error()
			h.store.Complete(failed)
		}
	}()

	WriteAccepted(c, initial)
}

func writeRunnerErr(c *gin.Context, ctx context.Context, err error) {
	switch {
	case errors.Is(err, runner.ErrEmptyPrompt),
		errors.Is(err, runner.ErrInvalidWorkDir),
		errors.Is(err, runner.ErrInvalidSchema),
		errors.Is(err, runner.ErrUserRequired),
		errors.Is(err, runner.ErrInvalidUser),
		errors.Is(err, runner.ErrEnvNotAllowed):
		WriteErr(c, http.StatusBadRequest, CodeInvalidParam, err.Error())
	case errors.Is(err, runner.ErrTooManyConcurrent):
		WriteErr(c, http.StatusTooManyRequests, CodeTooManyRequests, "并发任务已满，请稍后重试")
	case errors.Is(err, context.DeadlineExceeded):
		WriteErr(c, http.StatusGatewayTimeout, CodeGatewayTimeout, "任务执行超时")
	case errors.Is(err, context.Canceled):
		WriteErr(c, http.StatusRequestTimeout, CodeGatewayTimeout, "任务已取消")
	default:
		slog.ErrorContext(ctx, "httpapi: execute run failed", "error", err)
		WriteErr(c, http.StatusInternalServerError, CodeInternalError, "执行失败，请查看服务端日志")
	}
}

func (d createRunDTO) toRunRequest() runner.RunRequest {
	return runner.RunRequest{
		Prompt:             d.Prompt,
		SessionID:          d.SessionID,
		User:               d.User,
		Env:                d.Env,
		Model:              d.Model,
		WorkDir:            d.WorkDir,
		AppendSystemPrompt: d.AppendSystemPrompt,
		AllowedTools:       d.AllowedTools,
		OutputSchema:       d.OutputSchema,
		MaxTurns:           d.MaxTurns,
		MaxBudgetUSD:       d.MaxBudgetUSD,
		TimeoutSeconds:     d.TimeoutSeconds,
	}
}
