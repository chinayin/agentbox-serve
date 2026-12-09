package runner

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/chinayin/agentbox-serve/internal/reqctx"
)

func TestClaudeRunner_Execute_RunScopeLivesOnlyDuringTheRun(t *testing.T) {
	// 假 claude 先吐一条带运行密钥的事件，再吐结果；事件回调发生在运行期间
	fakeBin := writeFakeClaude(t, `#!/bin/sh
printf '{"type":"system","key":"%s"}\n' "${AGENTBOX_RUN_KEY}"
printf '{"type":"result","is_error":false,"session_id":"s","result":"ok"}\n'
`)
	r := NewClaudeRunner(Options{
		Binary:         fakeBin,
		BaseWorkDir:    t.TempDir(),
		UserConfigRoot: t.TempDir(),
		RunEnv:         []string{"AGENT_RUN_TOKEN", "AGENTBOX_RUN_KEY"},
		DefaultTimeout: 10 * time.Second,
	})
	ctx := reqctx.WithHop(reqctx.WithTraceID(reqctx.WithRequestID(context.Background(), "req_1"), "trace_1"), 1)

	var key string
	var during RunScope
	var found bool
	_, err := r.Execute(ctx, "run_1", RunRequest{
		Prompt: "hi",
		User:   "mock-user-a",
		// 请求想自己指定运行密钥也没用：服务端生成的值写在最后
		Env: map[string]string{"AGENT_RUN_TOKEN": "mock-run-token", "AGENTBOX_RUN_KEY": "mock-forged-key"},
	}, func(ev StreamEvent) error {
		if ev.Type != "system" {
			return nil
		}
		var payload struct {
			Key string `json:"key"`
		}
		if jsonErr := json.Unmarshal(ev.Raw, &payload); jsonErr != nil {
			return jsonErr
		}
		key = payload.Key
		during, found = r.LookupScope(key)
		return nil
	})

	require.NoError(t, err)
	assert.Len(t, key, 64, "运行密钥是 32 字节随机数的十六进制")
	assert.NotEqual(t, "mock-forged-key", key)
	require.True(t, found, "运行期间能用密钥查到本次运行")
	assert.Equal(t, "mock-user-a", during.User)
	assert.Equal(t, "mock-run-token", during.Env["AGENT_RUN_TOKEN"])
	assert.Equal(t, 2, during.Hop, "对外再调用时的跳数是入站跳数加一")
	assert.Equal(t, "req_1", during.RequestID)
	assert.Equal(t, "trace_1", during.TraceID)

	_, found = r.LookupScope(key)
	assert.False(t, found, "运行结束后密钥失效")
	_, found = r.LookupScope("")
	assert.False(t, found, "空密钥永远查不到")
}
