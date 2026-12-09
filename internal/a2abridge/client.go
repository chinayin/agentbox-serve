package a2abridge

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"

	"github.com/chinayin/agentbox-serve/internal/reqctx"
)

const defaultClientTimeout = 5 * time.Minute

// CallRequest 描述向远端 A2A Agent 发起标准 SendMessage 调用的参数。
type CallRequest struct {
	TargetName   string
	SkillID      string
	Prompt       string
	ContextID    string
	OutputSchema json.RawMessage
	AllowedTools []string
	MaxBudgetUSD float64
	Token        string
	// User 与 RunEnv 是这次调用代表的最终用户及其按次变量，随请求头交给对端。
	User   string
	RunEnv map[string]string
}

// CallClient 基于官方 a2aclient 与 Discoverer 实现标准 A2A 出站调用。
type CallClient struct {
	discoverer Discoverer
	httpClient *http.Client
}

// NewCallClient 创建标准 A2A 出站调用客户端。
func NewCallClient(discoverer Discoverer, httpClient *http.Client) *CallClient {
	if discoverer == nil {
		panic("a2abridge: NewCallClient: discoverer must not be nil")
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultClientTimeout}
	}
	return &CallClient{
		discoverer: discoverer,
		httpClient: httpClient,
	}
}

// Discover 列出已配置的对端及其 AgentCard。
func (c *CallClient) Discover(ctx context.Context, skillID string) ([]PeerInfo, error) {
	return c.discoverer.Discover(ctx, skillID)
}

// Send 先按目标名称或技能发现对端 AgentCard，再通过官方 A2A 协议发送消息并返回 Task/Message 结果。
func (c *CallClient) Send(ctx context.Context, req CallRequest) (a2a.SendMessageResult, error) {
	peers, err := c.discoverer.Discover(ctx, req.SkillID)
	if err != nil {
		return nil, fmt.Errorf("a2abridge: discover peers: %w", err)
	}
	card := pickPeerCard(peers, req.TargetName)
	if card == nil {
		return nil, fmt.Errorf("%w: name=%q skill=%q", ErrAgentNotFound, req.TargetName, req.SkillID)
	}

	client, err := a2aclient.NewFromCard(
		ctx,
		card,
		a2aclient.WithRESTTransport(c.httpClient),
		a2aclient.WithJSONRPCTransport(c.httpClient),
	)
	if err != nil {
		return nil, fmt.Errorf("a2abridge: create client for %q: %w", card.Name, err)
	}
	defer func() { _ = client.Destroy() }()

	callCtx, err := attachOutboundParams(ctx, req)
	if err != nil {
		return nil, err
	}
	msg := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart(req.Prompt))
	msg.ContextID = req.ContextID

	sendReq := &a2a.SendMessageRequest{
		Message:  msg,
		Metadata: buildOutboundMetadata(req),
	}
	res, err := client.SendMessage(callCtx, sendReq)
	if err != nil {
		return nil, fmt.Errorf("a2abridge: send message to %q: %w", card.Name, err)
	}
	return res, nil
}

func pickPeerCard(peers []PeerInfo, targetName string) *a2a.AgentCard {
	for _, p := range peers {
		if !p.Online || p.Card == nil {
			continue
		}
		if targetName == "" || p.Card.Name == targetName {
			return p.Card
		}
	}
	return nil
}

func attachOutboundParams(ctx context.Context, req CallRequest) (context.Context, error) {
	params := a2aclient.ServiceParams{}
	if req.Token != "" {
		params.Append("Authorization", "Bearer "+req.Token)
	}
	if rid, ok := reqctx.RequestIDFrom(ctx); ok {
		params.Append("X-Request-Id", rid)
	}
	if tid, ok := reqctx.TraceIDFrom(ctx); ok {
		params.Append("traceparent", reqctx.FormatTraceparent(tid))
	}
	if hop, ok := reqctx.HopFrom(ctx); ok && hop > 0 {
		params.Append("X-A2A-Hop", strconv.Itoa(hop))
	}
	if err := appendIdentity(params, req.User, req.RunEnv); err != nil {
		return nil, err
	}
	return a2aclient.AttachServiceParams(ctx, params), nil
}

func buildOutboundMetadata(req CallRequest) map[string]any {
	meta := map[string]any{}
	if len(req.OutputSchema) > 0 {
		var parsed any
		if err := json.Unmarshal(req.OutputSchema, &parsed); err == nil {
			meta["output_schema"] = parsed
		}
	}
	if len(req.AllowedTools) > 0 {
		meta["allowed_tools"] = req.AllowedTools
	}
	if req.MaxBudgetUSD > 0 {
		meta["max_budget_usd"] = req.MaxBudgetUSD
	}
	if len(meta) == 0 {
		return nil
	}
	return meta
}
