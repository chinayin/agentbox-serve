package a2abridge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newPeer 起一个只有 A2A 入口的对端，返回可直接调用它的客户端。
func newPeer(t *testing.T, r Runner) *CallClient {
	t.Helper()
	reqHandler := a2asrv.NewHandler(NewExecutor("room", r))

	var srvURL string
	mux := http.NewServeMux()
	mux.HandleFunc(a2asrv.WellKnownAgentCardPath, func(w http.ResponseWriter, req *http.Request) {
		card := BuildAgentCard(CardSpec{Name: "room", Version: "0.1.0", PublicURL: srvURL})
		a2asrv.NewStaticAgentCardHandler(card).ServeHTTP(w, req)
	})
	mux.Handle("/a2a/rpc", a2asrv.NewJSONRPCHandler(reqHandler))
	mux.Handle("/a2a/", http.StripPrefix("/a2a", a2asrv.NewRESTHandler(reqHandler)))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	srvURL = srv.URL

	return NewCallClient(NewStaticDiscoverer([]string{srvURL}, srv.Client()), srv.Client())
}

func TestA2ABridge_UserAndRunEnvTravelWithTheCall(t *testing.T) {
	stub := &stubRunner{}
	client := newPeer(t, stub)

	res, err := client.Send(context.Background(), CallRequest{
		TargetName: "room",
		Prompt:     "vacant rooms of building A",
		User:       "mock-user-a",
		RunEnv:     map[string]string{"AGENT_RUN_TOKEN": "mock-run-token"},
	})

	require.NoError(t, err)
	assert.Equal(t, "mock-user-a", stub.lastReq.User)
	assert.Equal(t, map[string]string{"AGENT_RUN_TOKEN": "mock-run-token"}, stub.lastReq.Env)
	// 身份走请求头，不进消息：任务历史里不能留下按次令牌
	task, ok := res.(*a2a.Task)
	require.True(t, ok)
	for _, msg := range task.History {
		assert.NotContains(t, msg.Metadata, "env")
	}
}

func TestA2ABridge_SessionsArePerUser(t *testing.T) {
	stub := &stubRunner{}
	client := newPeer(t, stub)
	send := func(user string) {
		_, err := client.Send(context.Background(), CallRequest{
			TargetName: "room", Prompt: "hi", ContextID: "ctx-shared", User: user,
		})
		require.NoError(t, err)
	}

	send("mock-user-a")
	assert.Empty(t, stub.lastReq.SessionID, "第一轮没有可续接的会话")

	send("mock-user-b")
	assert.Empty(t, stub.lastReq.SessionID, "别的用户拿同一个 contextId 接不上会话")

	send("mock-user-a")
	assert.Equal(t, "claude-sess-42", stub.lastReq.SessionID, "同一个用户能续接自己的会话")
}

func TestA2ABridge_MalformedRunEnvFailsTheTask(t *testing.T) {
	stub := &stubRunner{}
	exec := NewExecutor("room", stub)
	params := a2asrv.NewServiceParams(map[string][]string{HeaderRunEnv: {"not base64 json"}})

	_, err := exec.buildRunRequest(&a2asrv.ExecutorContext{
		Message:       a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi")),
		ServiceParams: params,
	})

	require.ErrorIs(t, err, ErrInvalidRunEnv)
}

func TestSummarize(t *testing.T) {
	t.Run("completed task with a text artifact", func(t *testing.T) {
		task := &a2a.Task{
			ContextID: "ctx-1",
			Status:    a2a.TaskStatus{State: a2a.TaskStateCompleted},
			Artifacts: []*a2a.Artifact{{Parts: a2a.ContentParts{a2a.NewTextPart("A-301 is vacant")}}},
		}

		got := Summarize(task)

		assert.Equal(t, CallOutcome{OK: true, ContextID: "ctx-1", Text: "A-301 is vacant"}, got)
	})

	t.Run("structured output becomes json text", func(t *testing.T) {
		task := &a2a.Task{
			Status:    a2a.TaskStatus{State: a2a.TaskStateCompleted},
			Artifacts: []*a2a.Artifact{{Parts: a2a.ContentParts{a2a.NewDataPart(map[string]any{"vacant": 2})}}},
		}

		assert.JSONEq(t, `{"vacant":2}`, Summarize(task).Text)
	})

	t.Run("failed task reports the status message", func(t *testing.T) {
		task := &a2a.Task{Status: a2a.TaskStatus{
			State:   a2a.TaskStateFailed,
			Message: a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("runner: user is required in multi-user mode")),
		}}

		got := Summarize(task)

		assert.False(t, got.OK)
		assert.Equal(t, "runner: user is required in multi-user mode", got.Text)
	})

	t.Run("direct message reply", func(t *testing.T) {
		msg := a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("hello"))
		msg.ContextID = "ctx-2"

		assert.Equal(t, CallOutcome{OK: true, ContextID: "ctx-2", Text: "hello"}, Summarize(msg))
	})
}
