package httpapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/gin-gonic/gin"

	"github.com/chinayin/agentbox-serve/internal/a2abridge"
	"github.com/chinayin/agentbox-serve/internal/reqctx"
	"github.com/chinayin/agentbox-serve/internal/runner"
)

const (
	mcpProtocolVersion = "2025-06-18"
	toolListAgents     = "list_agents"
	toolDelegate       = "delegate"

	rpcParseError     = -32700
	rpcMethodNotFound = -32601
	rpcInvalidParams  = -32602
)

// scopeLookup 按运行密钥找到正在执行的运行。
type scopeLookup interface {
	LookupScope(key string) (runner.RunScope, bool)
}

// peerCaller 抽象对端 agent 的发现与调用。
type peerCaller interface {
	Discover(ctx context.Context, skillID string) ([]a2abridge.PeerInfo, error)
	Send(ctx context.Context, req a2abridge.CallRequest) (a2a.SendMessageResult, error)
}

// MCPHandler 以 MCP（streamable HTTP，只回 JSON）向本机的 Claude Code 提供跨 agent 委派工具。
// 调用方用运行密钥证明自己属于哪次运行；用户、按次变量、跳数都取自该次运行，模型填的参数改不了它们。
// 字段名（protocolVersion、inputSchema、isError）由 MCP 协议规定，不遵循 snake_case。
type MCPHandler struct {
	agentName string
	version   string
	peerToken string
	scopes    scopeLookup
	peers     peerCaller
}

// NewMCPHandler 创建委派工具的 MCP 入口。peerToken 是调用对端时使用的 Bearer 令牌，只留在服务进程里。
func NewMCPHandler(agentName, version, peerToken string, scopes scopeLookup, peers peerCaller) *MCPHandler {
	if scopes == nil || peers == nil {
		panic("httpapi: NewMCPHandler: scopes and peers must not be nil")
	}
	return &MCPHandler{
		agentName: agentName,
		version:   version,
		peerToken: peerToken,
		scopes:    scopes,
		peers:     peers,
	}
}

type rpcRequest struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type mcpContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type mcpToolResult struct {
	Content []mcpContent `json:"content"`
	IsError bool         `json:"isError,omitempty"`
}

type mcpTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

// HandlePost 处理一条 JSON-RPC 消息。
func (h *MCPHandler) HandlePost(c *gin.Context) {
	key, _ := strings.CutPrefix(c.GetHeader("Authorization"), "Bearer ")
	scope, ok := h.scopes.LookupScope(key)
	if !ok {
		WriteErr(c, http.StatusUnauthorized, CodeInvalidToken, "运行密钥无效或该次运行已结束")
		return
	}

	var req rpcRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, rpcResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   &rpcError{Code: rpcParseError, Message: "invalid json-rpc message"},
		})
		return
	}
	if len(req.ID) == 0 {
		// 通知没有 id，不需要应答体。
		c.Status(http.StatusAccepted)
		return
	}

	result, rpcErr := h.dispatch(c.Request.Context(), scope, req)
	c.JSON(http.StatusOK, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: result, Error: rpcErr})
}

func (h *MCPHandler) dispatch(ctx context.Context, scope runner.RunScope, req rpcRequest) (any, *rpcError) {
	switch req.Method {
	case "initialize":
		return h.initialize(req.Params), nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": delegateTools()}, nil
	case "tools/call":
		return h.callTool(ctx, scope, req.Params)
	default:
		return nil, &rpcError{Code: rpcMethodNotFound, Message: "method not found: " + req.Method}
	}
}

func (h *MCPHandler) initialize(params json.RawMessage) map[string]any {
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(params, &p)
	if p.ProtocolVersion == "" {
		p.ProtocolVersion = mcpProtocolVersion
	}
	return map[string]any{
		"protocolVersion": p.ProtocolVersion,
		"capabilities":    map[string]any{"tools": map[string]any{}},
		"serverInfo":      map[string]any{"name": h.agentName, "version": h.version},
	}
}

func delegateTools() []mcpTool {
	return []mcpTool{
		{
			Name:        toolListAgents,
			Description: "List the other agents you can delegate to, with what each one does.",
			InputSchema: map[string]any{
				"type":                 "object",
				"properties":           map[string]any{},
				"additionalProperties": false,
			},
		},
		{
			Name: toolDelegate,
			Description: "Hand a task to another agent and wait for its answer. The other agent acts for the same " +
				"end user as you and does not see this conversation, so put everything it needs into the prompt.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"agent":      map[string]any{"type": "string", "description": "Agent name from list_agents."},
					"prompt":     map[string]any{"type": "string", "description": "The complete task for that agent."},
					"context_id": map[string]any{"type": "string", "description": "context_id of an earlier answer, to continue that exchange."},
				},
				"required":             []string{"agent", "prompt"},
				"additionalProperties": false,
			},
		},
	}
}

func (h *MCPHandler) callTool(ctx context.Context, scope runner.RunScope, params json.RawMessage) (any, *rpcError) {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &rpcError{Code: rpcInvalidParams, Message: "invalid tools/call params"}
	}
	switch p.Name {
	case toolListAgents:
		return h.listAgents(ctx), nil
	case toolDelegate:
		return h.delegate(ctx, scope, p.Arguments), nil
	default:
		return nil, &rpcError{Code: rpcInvalidParams, Message: "unknown tool: " + p.Name}
	}
}

type agentSkillInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

type agentInfo struct {
	Name        string           `json:"name"`
	Description string           `json:"description"`
	Skills      []agentSkillInfo `json:"skills"`
}

func (h *MCPHandler) listAgents(ctx context.Context) mcpToolResult {
	peers, err := h.peers.Discover(ctx, "")
	if err != nil {
		return toolFailure(err.Error())
	}
	agents := make([]agentInfo, 0, len(peers))
	for _, p := range peers {
		if !p.Online || p.Card == nil {
			continue
		}
		info := agentInfo{Name: p.Card.Name, Description: p.Card.Description, Skills: []agentSkillInfo{}}
		for _, s := range p.Card.Skills {
			info.Skills = append(info.Skills, agentSkillInfo{ID: s.ID, Name: s.Name, Description: s.Description})
		}
		agents = append(agents, info)
	}
	return toolJSON(agents, false)
}

type delegateResult struct {
	Agent     string `json:"agent"`
	OK        bool   `json:"ok"`
	ContextID string `json:"context_id,omitempty"`
	Result    string `json:"result"`
}

func (h *MCPHandler) delegate(ctx context.Context, scope runner.RunScope, arguments json.RawMessage) mcpToolResult {
	// 只取这三个字段：模型多填的 user、env、token 之类直接被丢掉。
	var args struct {
		Agent     string `json:"agent"`
		Prompt    string `json:"prompt"`
		ContextID string `json:"context_id"`
	}
	_ = json.Unmarshal(arguments, &args)
	if strings.TrimSpace(args.Agent) == "" || strings.TrimSpace(args.Prompt) == "" {
		return toolFailure("agent and prompt are required")
	}

	res, err := h.peers.Send(outboundContext(ctx, scope), a2abridge.CallRequest{
		TargetName: args.Agent,
		Prompt:     args.Prompt,
		ContextID:  args.ContextID,
		Token:      h.peerToken,
		User:       scope.User,
		RunEnv:     scope.Env,
	})
	if err != nil {
		slog.WarnContext(ctx, "httpapi: delegate failed", "user", scope.User, "target", args.Agent, "error", err)
		return toolFailure(err.Error())
	}
	outcome := a2abridge.Summarize(res)
	slog.InfoContext(ctx, "httpapi: delegate finished", "user", scope.User, "target", args.Agent, "ok", outcome.OK)
	return toolJSON(delegateResult{
		Agent:     args.Agent,
		OK:        outcome.OK,
		ContextID: outcome.ContextID,
		Result:    outcome.Text,
	}, !outcome.OK)
}

// outboundContext 让出站调用沿用入站那次运行的请求号、链路号与跳数。
func outboundContext(ctx context.Context, scope runner.RunScope) context.Context {
	ctx = reqctx.WithHop(ctx, scope.Hop)
	if scope.RequestID != "" {
		ctx = reqctx.WithRequestID(ctx, scope.RequestID)
	}
	if scope.TraceID != "" {
		ctx = reqctx.WithTraceID(ctx, scope.TraceID)
	}
	return ctx
}

func toolJSON(v any, isError bool) mcpToolResult {
	raw, err := json.Marshal(v)
	if err != nil {
		return toolFailure(err.Error())
	}
	return mcpToolResult{Content: []mcpContent{{Type: "text", Text: string(raw)}}, IsError: isError}
}

func toolFailure(msg string) mcpToolResult {
	return mcpToolResult{Content: []mcpContent{{Type: "text", Text: msg}}, IsError: true}
}
