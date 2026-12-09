package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/chinayin/agentbox-serve/internal/runner"
)

// recordingExecutor 记下收到的请求，用来确认 HTTP 层把用户与按次变量原样交给执行器。
type recordingExecutor struct {
	got runner.RunRequest
}

func (r *recordingExecutor) Execute(_ context.Context, runID string, req runner.RunRequest, _ runner.StreamCallback) (*runner.RunResult, error) {
	r.got = req
	return &runner.RunResult{RunID: runID, Status: runner.StatusSucceeded}, nil
}

func doJSON(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader([]byte(body)))
	req.Header.Set("Authorization", "Bearer mock-token")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestHTTPAPI_Runs_PassesUserAndEnvToExecutor(t *testing.T) {
	exec := &recordingExecutor{}
	e := newTestRouter(exec, "mock-token", 3)

	rec := doJSON(t, e, http.MethodPost, "/v1/runs",
		`{"prompt":"hi","user":"mock-user-a","env":{"AGENT_RUN_TOKEN":"mock-run-token"}}`)

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "mock-user-a", exec.got.User)
	assert.Equal(t, map[string]string{"AGENT_RUN_TOKEN": "mock-run-token"}, exec.got.Env)
}

func TestHTTPAPI_Runs_IdentityErrorsAreBadRequests(t *testing.T) {
	for _, runErr := range []error{runner.ErrUserRequired, runner.ErrInvalidUser, runner.ErrEnvNotAllowed} {
		t.Run(runErr.Error(), func(t *testing.T) {
			e := newTestRouter(&fakeExecutor{err: runErr}, "mock-token", 3)

			rec := doJSON(t, e, http.MethodPost, "/v1/runs", `{"prompt":"hi"}`)

			assert.Equal(t, http.StatusBadRequest, rec.Code)
		})
	}
}

func TestHTTPAPI_Runs_AsyncRunBelongsToItsUser(t *testing.T) {
	e := newTestRouter(&fakeExecutor{}, "mock-token", 3)

	rec := doJSON(t, e, http.MethodPost, "/v1/runs", `{"prompt":"work","mode":"async","user":"mock-user-a"}`)
	require.Equal(t, http.StatusAccepted, rec.Code)
	var accepted struct {
		Data struct {
			RunID string `json:"run_id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &accepted))
	path := "/v1/runs/" + accepted.Data.RunID
	time.Sleep(30 * time.Millisecond)

	assert.Equal(t, http.StatusNotFound, doJSON(t, e, http.MethodGet, path, "").Code, "不带用户查不到")
	assert.Equal(t, http.StatusNotFound, doJSON(t, e, http.MethodGet, path+"?user=mock-user-b", "").Code, "别人查不到")
	assert.Equal(t, http.StatusNotFound, doJSON(t, e, http.MethodPost, path+"/cancel?user=mock-user-b", "").Code, "别人取消不了")
	assert.Equal(t, http.StatusOK, doJSON(t, e, http.MethodGet, path+"?user=mock-user-a", "").Code)
	assert.Equal(t, http.StatusOK, doJSON(t, e, http.MethodPost, path+"/cancel?user=mock-user-a", "").Code)
}
