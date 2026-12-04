package a2abridge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/chinayin/agentbox-serve/internal/reqctx"
	"github.com/chinayin/agentbox-serve/internal/runner"
)

type stubRunner struct {
	lastReq runner.RunRequest
	calls   int
}

func (s *stubRunner) Execute(_ context.Context, runID string, req runner.RunRequest, _ runner.StreamCallback) (*runner.RunResult, error) {
	s.calls++
	s.lastReq = req
	return &runner.RunResult{
		RunID:            runID,
		Agent:            "security-reviewer",
		Status:           runner.StatusSucceeded,
		SessionID:        "claude-sess-42",
		Result:           "done",
		StructuredOutput: json.RawMessage(`{"summary":"sql injection found","count":1}`),
		Usage:            runner.Usage{InputTokens: 120, OutputTokens: 30},
		TotalCostUSD:     0.02,
		NumTurns:         2,
		DurationMS:       85,
	}, nil
}

func TestA2ABridge_OfficialClientServer_EndToEnd(t *testing.T) {
	stub := &stubRunner{}
	exec := NewExecutor("security-reviewer", stub)
	reqHandler := a2asrv.NewHandler(exec)

	var srvURL string
	mux := http.NewServeMux()
	mux.HandleFunc(a2asrv.WellKnownAgentCardPath, func(w http.ResponseWriter, r *http.Request) {
		card := BuildAgentCard(CardSpec{
			Name:        "security-reviewer",
			Description: "Security specialist",
			Version:     "0.1.0",
			PublicURL:   srvURL,
			RequireAuth: true,
			Skills: []SkillSpec{
				{ID: "security_review", Name: "Security Review", Description: "Audit SQLi and secrets"},
			},
		})
		a2asrv.NewStaticAgentCardHandler(card).ServeHTTP(w, r)
	})

	var receivedAuth string
	var receivedHop string
	authWrap := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			receivedAuth = r.Header.Get("Authorization")
			receivedHop = r.Header.Get("X-A2A-Hop")
			next.ServeHTTP(w, r)
		})
	}
	mux.Handle("/a2a/rpc", authWrap(a2asrv.NewJSONRPCHandler(reqHandler)))
	mux.Handle("/a2a/", authWrap(http.StripPrefix("/a2a", a2asrv.NewRESTHandler(reqHandler))))

	srv := httptest.NewServer(mux)
	defer srv.Close()
	srvURL = srv.URL

	// 1. 验证标准 AgentCard 发现与按技能过滤
	disc := NewStaticDiscoverer([]string{srvURL}, srv.Client())
	peers, err := disc.Discover(context.Background(), "security_review")
	require.NoError(t, err)
	require.Len(t, peers, 1)
	assert.True(t, peers[0].Online)
	assert.Equal(t, "security-reviewer", peers[0].Card.Name)
	assert.Len(t, peers[0].Card.SupportedInterfaces, 2)

	none, err := disc.Discover(context.Background(), "unknown_skill")
	require.NoError(t, err)
	assert.Empty(t, none)

	// 2. 使用官方 a2aclient 发起标准 SendMessage，验证鉴权头、防环头、结构化 DataPart Artifact 与多轮 session 复用
	client := NewCallClient(disc, srv.Client())
	ctx := reqctx.WithHop(reqctx.WithRequestID(context.Background(), "req_a2a"), 1)
	res, err := client.Send(ctx, CallRequest{
		SkillID:      "security_review",
		Prompt:       "review app.py",
		ContextID:    "ctx-pr-42",
		OutputSchema: json.RawMessage(`{"type":"object"}`),
		Token:        "mock-token-1",
	})
	require.NoError(t, err)
	assert.Equal(t, "Bearer mock-token-1", receivedAuth)
	assert.Equal(t, "1", receivedHop)

	task, ok := res.(*a2a.Task)
	require.True(t, ok)
	assert.Equal(t, a2a.TaskStateCompleted, task.Status.State)
	require.Len(t, task.Artifacts, 1)
	require.Len(t, task.Artifacts[0].Parts, 1)
	dataMap, ok := task.Artifacts[0].Parts[0].Data().(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "sql injection found", dataMap["summary"])

	// 3. 同一 contextId 再次调用，应自动把上一轮 claude_session_id 带入 --resume
	_, err = client.Send(ctx, CallRequest{
		TargetName: "security-reviewer",
		Prompt:     "follow up",
		ContextID:  "ctx-pr-42",
		Token:      "mock-token-1",
	})
	require.NoError(t, err)
	assert.Equal(t, "claude-sess-42", stub.lastReq.SessionID)
}
