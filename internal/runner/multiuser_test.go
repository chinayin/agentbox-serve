package runner

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClaudeRunner_BuildArgs_ExtraArgsAppendedLast(t *testing.T) {
	r := NewClaudeRunner(Options{
		PermissionMode: "dontAsk",
		ExtraArgs:      []string{"--tools", "", "--strict-mcp-config"},
	})

	args, err := r.buildArgs(RunRequest{Prompt: "hi", Model: "m"})

	require.NoError(t, err)
	require.GreaterOrEqual(t, len(args), 3)
	// 空字符串参数必须原样保留：--tools "" 表示关闭全部内置工具
	assert.Equal(t, []string{"--tools", "", "--strict-mcp-config"}, args[len(args)-3:])
}

func TestClaudeRunner_SelectTools_RequestOnlyNarrowsConfiguredList(t *testing.T) {
	tests := []struct {
		name      string
		defaults  []string
		requested []string
		want      []string
	}{
		{name: "no request uses config", defaults: []string{"Read", "Grep"}, want: []string{"Read", "Grep"}},
		{name: "subset is kept", defaults: []string{"Read", "Grep"}, requested: []string{"Read"}, want: []string{"Read"}},
		{name: "extra tool is dropped", defaults: []string{"Read", "Grep"}, requested: []string{"Bash", "Read"}, want: []string{"Read"}},
		{name: "nothing in common leaves nothing", defaults: []string{"Read"}, requested: []string{"Bash"}, want: nil},
		{name: "no config list keeps request", requested: []string{"Bash"}, want: []string{"Bash"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := NewClaudeRunner(Options{DefaultTools: tc.defaults})

			got := r.selectTools(tc.requested)

			assert.Equal(t, tc.want, got)
		})
	}
}

func TestClaudeRunner_ChildEnv_PassEnvAllowlist(t *testing.T) {
	t.Setenv("SERVE_TEST_KEEP", "1")
	t.Setenv("ANTHROPIC_MODEL", "mock-model")
	t.Setenv("SERVE_TEST_SECRET", "mock-secret")

	t.Run("allowlist drops everything not named", func(t *testing.T) {
		r := NewClaudeRunner(Options{PassEnv: []string{"ANTHROPIC_*", "SERVE_TEST_KEEP"}})

		env, err := r.buildChildEnv(context.Background(), RunRequest{})

		require.NoError(t, err)
		assert.Contains(t, env, "SERVE_TEST_KEEP=1")
		assert.Contains(t, env, "ANTHROPIC_MODEL=mock-model")
		assert.NotContains(t, env, "SERVE_TEST_SECRET=mock-secret")
		assert.Contains(t, env, "PATH="+os.Getenv("PATH"), "基础变量始终保留")
		assert.Contains(t, env, "A2A_HOP=1")
	})

	t.Run("no allowlist inherits everything", func(t *testing.T) {
		r := NewClaudeRunner(Options{})

		env, err := r.buildChildEnv(context.Background(), RunRequest{})

		require.NoError(t, err)
		assert.Contains(t, env, "SERVE_TEST_SECRET=mock-secret")
	})
}

func TestClaudeRunner_ChildEnv_RunEnvOnlyConfiguredNames(t *testing.T) {
	t.Setenv("AGENT_RUN_TOKEN", "mock-server-value")
	r := NewClaudeRunner(Options{RunEnv: []string{"AGENT_RUN_TOKEN"}})

	env, err := r.buildChildEnv(context.Background(), RunRequest{Env: map[string]string{"AGENT_RUN_TOKEN": "mock-run-token"}})
	require.NoError(t, err)
	// 同名时以本次运行的值为准：exec 对重复键取最后一个
	assert.Equal(t, "AGENT_RUN_TOKEN=mock-run-token", env[lastIndexWithPrefix(env, "AGENT_RUN_TOKEN=")])

	_, err = r.buildChildEnv(context.Background(), RunRequest{Env: map[string]string{"ANTHROPIC_BASE_URL": "http://evil.example"}})
	require.ErrorIs(t, err, ErrEnvNotAllowed)
}

func TestClaudeRunner_Execute_MultiUser(t *testing.T) {
	root := t.TempDir()
	fakeBin := writeFakeClaude(t, `#!/bin/sh
printf '{"type":"result","is_error":false,"session_id":"s","result":"%s|%s"}\n' "${CLAUDE_CONFIG_DIR}" "${AGENT_RUN_TOKEN}"
`)
	r := NewClaudeRunner(Options{
		Binary:         fakeBin,
		BaseWorkDir:    t.TempDir(),
		UserConfigRoot: root,
		RunEnv:         []string{"AGENT_RUN_TOKEN"},
		DefaultTimeout: 10 * time.Second,
	})

	t.Run("user is required", func(t *testing.T) {
		_, err := r.Execute(context.Background(), "run_1", RunRequest{Prompt: "hi"}, nil)
		require.ErrorIs(t, err, ErrUserRequired)
	})

	for _, bad := range []string{"../other", ".hidden", "a/b", "a b", ""} {
		t.Run("invalid user "+bad, func(t *testing.T) {
			if bad == "" {
				t.Skip("empty is the required case above")
			}
			_, err := r.Execute(context.Background(), "run_1", RunRequest{Prompt: "hi", User: bad}, nil)
			require.ErrorIs(t, err, ErrInvalidUser)
		})
	}

	t.Run("each user gets its own config dir and the run env", func(t *testing.T) {
		res, err := r.Execute(context.Background(), "run_2", RunRequest{
			Prompt: "hi",
			User:   "mock-user-a",
			Env:    map[string]string{"AGENT_RUN_TOKEN": "mock-run-token"},
		}, nil)

		require.NoError(t, err)
		want := filepath.Join(root, "mock-user-a")
		assert.Equal(t, want+"|mock-run-token", res.Result)
		assert.Equal(t, "mock-user-a", res.User)
		info, statErr := os.Stat(want)
		require.NoError(t, statErr)
		assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	})

	t.Run("interactive sessions are refused", func(t *testing.T) {
		_, err := r.StartInteractiveSession(context.Background(), RunRequest{})
		require.ErrorIs(t, err, ErrInteractiveDisabled)
	})
}

func TestRunStore_Ownership(t *testing.T) {
	store := NewRunStore(4)
	canceled := false
	store.Create("run_a", "agent", "mock-user-a", func() { canceled = true })
	store.Create("run_open", "agent", "", func() {})

	_, ok := store.Get("run_a", "mock-user-b")
	assert.False(t, ok, "别人的任务查不到")
	_, ok = store.Get("run_a", "")
	assert.False(t, ok, "不带用户也查不到有归属的任务")
	got, ok := store.Get("run_a", "mock-user-a")
	require.True(t, ok)
	assert.Equal(t, "mock-user-a", got.User)

	_, err := store.Cancel("run_a", "mock-user-b")
	require.ErrorIs(t, err, ErrRunNotFound)
	assert.False(t, canceled, "别人取消不了")
	_, err = store.Cancel("run_a", "mock-user-a")
	require.NoError(t, err)
	assert.True(t, canceled)

	_, ok = store.Get("run_open", "")
	assert.True(t, ok, "没有归属的任务保持原行为")

	// 执行器返回的结果不带用户时，归属不能被冲掉
	store.Create("run_c", "agent", "mock-user-a", func() {})
	store.Complete(RunResult{RunID: "run_c", Status: StatusSucceeded})
	_, ok = store.Get("run_c", "mock-user-b")
	assert.False(t, ok)
}

func lastIndexWithPrefix(env []string, prefix string) int {
	idx := -1
	for i, kv := range env {
		if len(kv) >= len(prefix) && kv[:len(prefix)] == prefix {
			idx = i
		}
	}
	return max(idx, 0)
}
