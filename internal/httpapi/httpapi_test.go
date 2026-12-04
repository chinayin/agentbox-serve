package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/chinayin/agentbox-serve/internal/runner"
)

type fakeExecutor struct {
	err error
}

func (f *fakeExecutor) Execute(_ context.Context, runID string, req runner.RunRequest, onEvent runner.StreamCallback) (*runner.RunResult, error) {
	if f.err != nil {
		return nil, f.err
	}
	if onEvent != nil {
		_ = onEvent(runner.StreamEvent{Type: "assistant", Raw: json.RawMessage(`{"type":"assistant","text":"hi"}`)})
		_ = onEvent(runner.StreamEvent{Type: "result", Raw: json.RawMessage(`{"type":"result","result":"done"}`)})
	}
	return &runner.RunResult{
		RunID:            runID,
		Agent:            "demo",
		Status:           runner.StatusSucceeded,
		SessionID:        "sess-demo",
		Result:           "echo: " + req.Prompt,
		StructuredOutput: json.RawMessage(`{"ok":true}`),
	}, nil
}

func newTestRouter(exec runExecutor, token string, maxHops int) *gin.Engine {
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.RedirectTrailingSlash = false
	e.RedirectFixedPath = false
	e.HandleMethodNotAllowed = true
	e.Use(Recovery(), RequestID(), AccessLog("/health/live", "/health/ready", "/healthz"))

	health := NewHealthHandler("demo", "test")
	runs := NewRunsHandler("demo", exec, runner.NewRunStore(10))

	e.GET("/health/live", health.HandleHealth)
	e.GET("/healthz", health.HandleHealth)

	g := e.Group("", BearerAuth(token), HopGuard(maxHops))
	g.POST("/v1/runs", runs.HandleCreate)
	g.GET("/v1/runs/:id", runs.HandleGet)
	g.POST("/v1/runs/:id/cancel", runs.HandleCancel)
	return e
}

func TestHTTPAPI_AuthAndHopGuard(t *testing.T) {
	e := newTestRouter(&fakeExecutor{}, "mock-secret", 3)

	tests := []struct {
		name       string
		path       string
		auth       string
		hop        string
		wantStatus int
	}{
		{name: "healthz skips auth", path: "/healthz", wantStatus: http.StatusOK},
		{name: "missing auth rejected", path: "/v1/runs", wantStatus: http.StatusUnauthorized},
		{name: "wrong auth rejected", path: "/v1/runs", auth: "Bearer mock-wrong", wantStatus: http.StatusUnauthorized},
		{name: "loop hop rejected", path: "/v1/runs", auth: "Bearer mock-secret", hop: "3", wantStatus: http.StatusUnprocessableEntity},
		{name: "valid sync run succeeds", path: "/v1/runs", auth: "Bearer mock-secret", hop: "1", wantStatus: http.StatusOK},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			method := http.MethodPost
			var body *bytes.Reader
			if tc.path == "/healthz" {
				method = http.MethodGet
				body = bytes.NewReader(nil)
			} else {
				body = bytes.NewReader([]byte(`{"prompt":"hello"}`))
			}
			req := httptest.NewRequest(method, tc.path, body)
			req.Header.Set("Content-Type", "application/json")
			if tc.auth != "" {
				req.Header.Set("Authorization", tc.auth)
			}
			if tc.hop != "" {
				req.Header.Set("X-A2A-Hop", tc.hop)
			}
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)
			assert.Equal(t, tc.wantStatus, rec.Code)
			assert.NotEmpty(t, rec.Header().Get("X-Request-Id"))
		})
	}
}

func TestHTTPAPI_Runs_StreamAsyncAndRateLimit(t *testing.T) {
	e := newTestRouter(&fakeExecutor{}, "mock-token", 3)

	// 1. SSE 流式模式
	req := httptest.NewRequest(http.MethodPost, "/v1/runs", bytes.NewReader([]byte(`{"prompt":"hi","mode":"stream"}`)))
	req.Header.Set("Authorization", "Bearer mock-token")
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Header().Get("Content-Type"), "text/event-stream")
	assert.Contains(t, rec.Body.String(), "event: result")

	// 2. 异步提交与查询
	req = httptest.NewRequest(http.MethodPost, "/v1/runs", bytes.NewReader([]byte(`{"prompt":"async work","mode":"async"}`)))
	req.Header.Set("Authorization", "Bearer mock-token")
	rec = httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusAccepted, rec.Code)

	var accepted struct {
		Data struct {
			RunID string `json:"run_id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &accepted))
	require.NotEmpty(t, accepted.Data.RunID)

	time.Sleep(30 * time.Millisecond)
	getReq := httptest.NewRequest(http.MethodGet, "/v1/runs/"+accepted.Data.RunID, nil)
	getReq.Header.Set("Authorization", "Bearer mock-token")
	getRec := httptest.NewRecorder()
	e.ServeHTTP(getRec, getReq)
	assert.Equal(t, http.StatusOK, getRec.Code)
	assert.Contains(t, getRec.Body.String(), "succeeded")

	// 3. 并发满返回 429
	busyEngine := newTestRouter(&fakeExecutor{err: runner.ErrTooManyConcurrent}, "mock-token", 3)
	busyReq := httptest.NewRequest(http.MethodPost, "/v1/runs", bytes.NewReader([]byte(`{"prompt":"hi"}`)))
	busyReq.Header.Set("Authorization", "Bearer mock-token")
	busyRec := httptest.NewRecorder()
	busyEngine.ServeHTTP(busyRec, busyReq)
	assert.Equal(t, http.StatusTooManyRequests, busyRec.Code)
}

func TestHTTPAPI_WebSocket_Bidirectional(t *testing.T) {
	fakeBin := filepath.Join(t.TempDir(), "fake-claude")
	script := `#!/bin/sh
while IFS= read -r line; do
  printf '{"type":"assistant","received":%s}\n' "$line"
  break
done
`
	require.NoError(t, os.WriteFile(fakeBin, []byte(script), 0o755))

	claudeRunner := runner.NewClaudeRunner(runner.Options{
		AgentName:   "ws-demo",
		Binary:      fakeBin,
		BaseWorkDir: t.TempDir(),
	})

	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.Use(Recovery(), RequestID())
	ws := NewWSHandler(claudeRunner)
	e.GET("/v1/ws", BearerAuth("mock-ws-token"), ws.HandleConnect)

	srv := httptest.NewServer(e)
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/ws"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer mock-ws-token"}},
	})
	require.NoError(t, err)
	defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()

	require.NoError(t, conn.Write(ctx, websocket.MessageText, []byte(`{"type":"message","content":"ping ws"}`)))
	_, reply, err := conn.Read(ctx)
	require.NoError(t, err)
	assert.Contains(t, string(reply), "ping ws")
}
