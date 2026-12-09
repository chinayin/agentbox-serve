package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeTOML(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	return p
}

func TestLoadConfig_DefaultPermissionModeIsDontAsk(t *testing.T) {
	cfg, err := loadConfig(writeTOML(t, "[agent]\nname = \"a\"\n"))

	require.NoError(t, err)
	assert.Equal(t, "dontAsk", cfg.Agent.PermissionMode)
}

func TestLoadConfig_MultiUserFields(t *testing.T) {
	root := t.TempDir()
	cfg, err := loadConfig(writeTOML(t, `[agent]
permissionmode = "dontAsk"
allowedtools = ["Skill"]
extraargs = ["--tools", "", "--strict-mcp-config"]
passenv = ["ANTHROPIC_*", "MISE_*"]
runenv = ["AGENT_RUN_TOKEN"]
userconfigroot = "`+root+`"
`))

	require.NoError(t, err)
	opts := cfg.runnerOptions()
	// 空字符串元素不能在 TOML -> YAML -> 结构体的转换里丢掉
	assert.Equal(t, []string{"--tools", "", "--strict-mcp-config"}, opts.ExtraArgs)
	assert.Equal(t, []string{"ANTHROPIC_*", "MISE_*"}, opts.PassEnv)
	assert.Equal(t, []string{"AGENT_RUN_TOKEN"}, opts.RunEnv)
	assert.Equal(t, root, opts.UserConfigRoot)
}

func TestLoadConfig_MultiUserRejectsBypassPermissions(t *testing.T) {
	_, err := loadConfig(writeTOML(t, `[agent]
permissionmode = "bypassPermissions"
userconfigroot = "/state/users"
`))

	require.ErrorIs(t, err, errMultiUserBypass)
}

func TestBuildEngine_Routes(t *testing.T) {
	status := func(cfg AppConfig, method, path string) int {
		req := httptest.NewRequest(method, path, nil)
		rec := httptest.NewRecorder()
		buildEngine(cfg).ServeHTTP(rec, req)
		return rec.Code
	}
	single, err := loadConfig(writeTOML(t, "[server]\ntoken = \"mock-token\"\n"))
	require.NoError(t, err)
	multi, err := loadConfig(writeTOML(t, "[server]\ntoken = \"mock-token\"\n[agent]\nuserconfigroot = \""+t.TempDir()+"\"\n"))
	require.NoError(t, err)
	withPeers, err := loadConfig(writeTOML(t, "[server]\ntoken = \"mock-token\"\n[agent]\nuserconfigroot = \""+t.TempDir()+"\"\n[a2a]\npeers = [\"http://127.0.0.1:1\"]\n"))
	require.NoError(t, err)

	// 单用户：三类入口都在，未带令牌得到 401 而不是 404
	assert.Equal(t, http.StatusUnauthorized, status(single, http.MethodGet, "/v1/ws"))
	assert.Equal(t, http.StatusUnauthorized, status(single, http.MethodPost, "/a2a/rpc"))
	assert.Equal(t, http.StatusOK, status(single, http.MethodGet, "/.well-known/agent-card.json"))

	// 多用户：A2A 入口照常提供，别的 agent 才调得进来；只有长驻的 WebSocket 不提供
	assert.Equal(t, http.StatusNotFound, status(multi, http.MethodGet, "/v1/ws"))
	assert.Equal(t, http.StatusUnauthorized, status(multi, http.MethodPost, "/a2a/rpc"))
	assert.Equal(t, http.StatusOK, status(multi, http.MethodGet, "/.well-known/agent-card.json"))
	assert.Equal(t, http.StatusUnauthorized, status(multi, http.MethodPost, "/v1/runs"))
	assert.Equal(t, http.StatusOK, status(multi, http.MethodGet, "/healthz"))

	// 委派工具的入口只在配置了对端时提供，凭运行密钥而不是服务令牌进入
	assert.Equal(t, http.StatusNotFound, status(multi, http.MethodPost, "/mcp"))
	assert.Equal(t, http.StatusUnauthorized, status(withPeers, http.MethodPost, "/mcp"))
}
