package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/chinayin/agentbox-serve/internal/a2abridge"
	"github.com/chinayin/agentbox-serve/internal/reqctx"
	"github.com/chinayin/agentbox-serve/internal/runner"
)

const mockRunKey = "mock-run-key"

// fakeScopes 只认一个运行密钥，对应一次属于 mock-user-a 的运行。
type fakeScopes struct{}

func (fakeScopes) LookupScope(key string) (runner.RunScope, bool) {
	if key != mockRunKey {
		return runner.RunScope{}, false
	}
	return runner.RunScope{
		User:      "mock-user-a",
		Env:       map[string]string{"AGENT_RUN_TOKEN": "mock-run-token"},
		Hop:       2,
		RequestID: "req_origin",
		TraceID:   "0123456789abcdef0123456789abcdef",
	}, true
}

// fakePeers 记下收到的出站调用，用来确认身份来自运行本身而不是模型填的参数。
type fakePeers struct {
	got     a2abridge.CallRequest
	gotHop  int
	gotReq  string
	sendErr error
}

func (f *fakePeers) Discover(context.Context, string) ([]a2abridge.PeerInfo, error) {
	return []a2abridge.PeerInfo{
		{BaseURL: "http://room", Online: true, Card: &a2a.AgentCard{
			Name:        "room",
			Description: "Room status",
			Skills:      []a2a.AgentSkill{{ID: "vacancy", Name: "Vacancy", Description: "Vacant rooms"}},
		}},
		{BaseURL: "http://down", Online: false, Error: "connection refused"},
	}, nil
}

func (f *fakePeers) Send(ctx context.Context, req a2abridge.CallRequest) (a2a.SendMessageResult, error) {
	f.got = req
	f.gotHop, _ = reqctx.HopFrom(ctx)
	f.gotReq, _ = reqctx.RequestIDFrom(ctx)
	if f.sendErr != nil {
		return nil, f.sendErr
	}
	return &a2a.Task{
		ContextID: "ctx-new",
		Status:    a2a.TaskStatus{State: a2a.TaskStateCompleted},
		Artifacts: []*a2a.Artifact{{Parts: a2a.ContentParts{a2a.NewTextPart("A-301 is vacant")}}},
	}, nil
}

func newMCPRouter(peers peerCaller) *gin.Engine {
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.HandleMethodNotAllowed = true
	e.Use(Recovery(), RequestID())
	e.POST("/mcp", NewMCPHandler("main", "test", "mock-peer-token", fakeScopes{}, peers).HandlePost)
	return e
}

func mcpCall(t *testing.T, e http.Handler, key, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader([]byte(body)))
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

// toolResult 取出 tools/call 的结果文本与出错标记。
func toolResult(t *testing.T, rec *httptest.ResponseRecorder) (string, bool) {
	t.Helper()
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var resp struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Result.Content, 1)
	return resp.Result.Content[0].Text, resp.Result.IsError
}

func TestMCP_RequiresALiveRunKey(t *testing.T) {
	e := newMCPRouter(&fakePeers{})
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`

	assert.Equal(t, http.StatusUnauthorized, mcpCall(t, e, "", body).Code)
	assert.Equal(t, http.StatusUnauthorized, mcpCall(t, e, "mock-other-key", body).Code)
	assert.Equal(t, http.StatusOK, mcpCall(t, e, mockRunKey, body).Code)
}

func TestMCP_Handshake(t *testing.T) {
	e := newMCPRouter(&fakePeers{})

	rec := mcpCall(t, e, mockRunKey, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{"tools":{}},"serverInfo":{"name":"main","version":"test"}}}`, rec.Body.String())

	// 通知没有 id，不需要应答体
	rec = mcpCall(t, e, mockRunKey, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	assert.Equal(t, http.StatusAccepted, rec.Code)
	assert.Empty(t, rec.Body.String())

	rec = mcpCall(t, e, mockRunKey, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	var list struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))
	require.Len(t, list.Result.Tools, 2)
	assert.Equal(t, "list_agents", list.Result.Tools[0].Name)
	assert.Equal(t, "delegate", list.Result.Tools[1].Name)

	rec = mcpCall(t, e, mockRunKey, `{"jsonrpc":"2.0","id":3,"method":"resources/list"}`)
	assert.Contains(t, rec.Body.String(), `"code":-32601`)

	req := httptest.NewRequest(http.MethodGet, "/mcp", nil)
	getRec := httptest.NewRecorder()
	e.ServeHTTP(getRec, req)
	assert.Equal(t, http.StatusMethodNotAllowed, getRec.Code, "不提供服务端推送流")
}

func TestMCP_ListAgents_OnlineOnly(t *testing.T) {
	e := newMCPRouter(&fakePeers{})

	text, isErr := toolResult(t, mcpCall(t, e, mockRunKey,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_agents","arguments":{}}}`))

	assert.False(t, isErr)
	assert.JSONEq(t, `[{"name":"room","description":"Room status","skills":[{"id":"vacancy","name":"Vacancy","description":"Vacant rooms"}]}]`, text)
}

func TestMCP_Delegate_IdentityComesFromTheRun(t *testing.T) {
	peers := &fakePeers{}
	e := newMCPRouter(peers)

	// 模型在参数里塞 user、env、token 都不起作用
	text, isErr := toolResult(t, mcpCall(t, e, mockRunKey, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"delegate","arguments":{
		"agent":"room","prompt":"vacant rooms of building A","context_id":"ctx-1",
		"user":"mock-user-b","env":{"AGENT_RUN_TOKEN":"mock-forged"},"token":"mock-forged"}}}`))

	assert.False(t, isErr)
	assert.JSONEq(t, `{"agent":"room","ok":true,"context_id":"ctx-new","result":"A-301 is vacant"}`, text)
	assert.Equal(t, a2abridge.CallRequest{
		TargetName: "room",
		Prompt:     "vacant rooms of building A",
		ContextID:  "ctx-1",
		Token:      "mock-peer-token",
		User:       "mock-user-a",
		RunEnv:     map[string]string{"AGENT_RUN_TOKEN": "mock-run-token"},
	}, peers.got)
	assert.Equal(t, 2, peers.gotHop, "跳数取自本次运行")
	assert.Equal(t, "req_origin", peers.gotReq, "请求号沿用入站那一个，整条链能串起来")
}

func TestMCP_Delegate_Failures(t *testing.T) {
	t.Run("missing agent or prompt", func(t *testing.T) {
		e := newMCPRouter(&fakePeers{})

		text, isErr := toolResult(t, mcpCall(t, e, mockRunKey,
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"delegate","arguments":{"agent":"room"}}}`))

		assert.True(t, isErr)
		assert.Contains(t, text, "agent and prompt are required")
	})

	t.Run("peer error is reported to the model, not raised", func(t *testing.T) {
		e := newMCPRouter(&fakePeers{sendErr: errors.New("a2abridge: target agent not found")})

		text, isErr := toolResult(t, mcpCall(t, e, mockRunKey,
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"delegate","arguments":{"agent":"ghost","prompt":"hi"}}}`))

		assert.True(t, isErr)
		assert.Contains(t, text, "target agent not found")
	})

	t.Run("unknown tool", func(t *testing.T) {
		e := newMCPRouter(&fakePeers{})

		rec := mcpCall(t, e, mockRunKey, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"shell","arguments":{}}}`)

		assert.Contains(t, rec.Body.String(), `"code":-32602`)
	})
}
