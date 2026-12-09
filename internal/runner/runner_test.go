package runner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/chinayin/agentbox-serve/internal/reqctx"
)

func TestClaudeRunner_ResolveWorkDir_PathTraversalGuard(t *testing.T) {
	base := t.TempDir()
	r := NewClaudeRunner(Options{BaseWorkDir: base})

	tests := []struct {
		name    string
		sub     string
		wantErr error
	}{
		{name: "empty uses base", sub: "", wantErr: nil},
		{name: "nested subdir allowed", sub: "services/api", wantErr: nil},
		{name: "parent escape blocked", sub: "../outside", wantErr: ErrInvalidWorkDir},
		{name: "nested escape blocked", sub: "a/../../outside", wantErr: ErrInvalidWorkDir},
		{name: "absolute path blocked", sub: "/etc", wantErr: ErrInvalidWorkDir},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := r.resolveWorkDir(tc.sub)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.True(t, filepath.IsAbs(got))
		})
	}
}

func TestLimiter_Acquire_ConcurrencyAndSessionSerial(t *testing.T) {
	lim := NewLimiter(2)

	// 测试全局并发上限
	rel1, err := lim.Acquire(context.Background(), "")
	require.NoError(t, err)
	rel2, err := lim.Acquire(context.Background(), "")
	require.NoError(t, err)
	_, err = lim.Acquire(context.Background(), "")
	require.ErrorIs(t, err, ErrTooManyConcurrent)
	rel1()
	rel2()

	// 测试同一 session_id 严格串行
	var active atomic.Int32
	var maxActive atomic.Int32
	var wg sync.WaitGroup

	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rel, acqErr := lim.Acquire(context.Background(), "sess-shared")
			require.NoError(t, acqErr)
			cur := active.Add(1)
			if cur > maxActive.Load() {
				maxActive.Store(cur)
			}
			time.Sleep(30 * time.Millisecond)
			active.Add(-1)
			rel()
		}()
	}
	wg.Wait()
	assert.Equal(t, int32(1), maxActive.Load())
}

func TestClaudeRunner_Execute_SuccessAndStructuredOutput(t *testing.T) {
	ws := t.TempDir()
	fakeBin := writeFakeClaude(t, `#!/bin/sh
echo '{"type":"system","subtype":"init"}'
echo '{"type":"assistant","message":{"content":[{"type":"text","text":"working"}]}}'
printf '{"type":"result","is_error":false,"session_id":"sess-001","result":"ok","structured_output":{"hop":"%s","ok":true},"total_cost_usd":0.05,"num_turns":2,"duration_ms":120,"usage":{"input_tokens":100,"output_tokens":20,"cache_read_input_tokens":50}}\n' "${A2A_HOP}"
`)

	r := NewClaudeRunner(Options{
		AgentName:      "reviewer",
		Binary:         fakeBin,
		BaseWorkDir:    ws,
		PermissionMode: "bypassPermissions",
		MaxConcurrency: 2,
		MaxBudgetUSD:   1.0,
		DefaultTimeout: 10 * time.Second,
	})

	ctx := reqctx.WithHop(reqctx.WithRequestID(context.Background(), "req_1"), 1)
	var seenTypes []string
	res, err := r.Execute(ctx, "run_1", RunRequest{
		Prompt:       "review app.py",
		OutputSchema: json.RawMessage(`{"type":"object"}`),
	}, func(ev StreamEvent) error {
		seenTypes = append(seenTypes, ev.Type)
		return nil
	})

	require.NoError(t, err)
	assert.Equal(t, StatusSucceeded, res.Status)
	assert.Equal(t, "sess-001", res.SessionID)
	assert.Equal(t, 0.05, res.TotalCostUSD)
	assert.Equal(t, 100, res.Usage.InputTokens)
	assert.Equal(t, []string{"system", "assistant", "result"}, seenTypes)

	var structured map[string]any
	require.NoError(t, json.Unmarshal(res.StructuredOutput, &structured))
	assert.Equal(t, "2", structured["hop"])
	assert.Equal(t, true, structured["ok"])
}

func TestClaudeRunner_Execute_TimeoutKillsProcessGroup(t *testing.T) {
	ws := t.TempDir()
	fakeBin := writeFakeClaude(t, `#!/bin/sh
sleep 30
`)

	r := NewClaudeRunner(Options{
		AgentName:      "reviewer",
		Binary:         fakeBin,
		BaseWorkDir:    ws,
		DefaultTimeout: 1 * time.Second,
		MaxTimeout:     2 * time.Second,
	})

	start := time.Now()
	res, err := r.Execute(context.Background(), "run_timeout", RunRequest{
		Prompt:         "hang",
		TimeoutSeconds: 1,
	}, nil)

	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.NotNil(t, res)
	assert.Equal(t, StatusTimeout, res.Status)
	assert.Less(t, time.Since(start), 5*time.Second)
}

func TestClaudeRunner_StartInteractiveSession_RoundTrip(t *testing.T) {
	ws := t.TempDir()
	fakeBin := writeFakeClaude(t, `#!/bin/sh
while IFS= read -r line; do
  printf '{"type":"assistant","echo":%s}\n' "$line"
  break
done
`)

	r := NewClaudeRunner(Options{
		AgentName:   "chat",
		Binary:      fakeBin,
		BaseWorkDir: ws,
	})

	sess, err := r.StartInteractiveSession(context.Background(), RunRequest{})
	require.NoError(t, err)
	defer func() { _ = sess.Close() }()

	require.NoError(t, sess.SendUserMessage("hello ws"))
	var events []StreamEvent
	require.NoError(t, sess.ReadEvents(func(ev StreamEvent) error {
		events = append(events, ev)
		return nil
	}))
	require.Len(t, events, 1)
	assert.Equal(t, "assistant", events[0].Type)
}

func TestRunStore_LifecycleAndCancel(t *testing.T) {
	store := NewRunStore(2)
	canceled := false
	initial := store.Create("run_1", "agent", "", func() { canceled = true })
	assert.Equal(t, StatusRunning, initial.Status)

	snap, err := store.Cancel("run_1", "")
	require.NoError(t, err)
	assert.True(t, canceled)
	assert.Equal(t, StatusCanceled, snap.Status)

	_, err = store.Cancel("run_missing", "")
	require.ErrorIs(t, err, ErrRunNotFound)
}

func writeFakeClaude(t *testing.T, script string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "fake-claude")
	require.NoError(t, os.WriteFile(p, []byte(script), 0o755))
	return p
}
