package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadConfig_EnvOverrideServerToken(t *testing.T) {
	dir := t.TempDir()
	cfgFile := filepath.Join(dir, "serve.yaml")
	content := `server:
  http: ":8081"
agent:
  name: "reviewer"
`
	require.NoError(t, os.WriteFile(cfgFile, []byte(content), 0o600))

	t.Setenv("SERVER_TOKEN", "mock-env-secret")
	cfg, err := loadConfig(cfgFile)
	require.NoError(t, err)
	assert.Equal(t, ":8081", cfg.Server.HTTP)
	assert.Equal(t, "http://127.0.0.1:8081", cfg.Server.PublicURL)
	assert.Equal(t, "reviewer", cfg.Agent.Name)
	assert.Equal(t, "mock-env-secret", cfg.Server.Token)
}

func TestLoadConfig_TOMLWithPlaceholders(t *testing.T) {
	dir := t.TempDir()
	cfgFile := filepath.Join(dir, "config.toml")
	content := `[server]
http = ":8082"
token = "${API_TOKEN}"

[agent]
name = "api-agent"
workdir = "${WORK_DIR}"
allowedtools = ["Read", "Grep"]

[[agent.skills]]
id = "review_pr"
name = "PR Review"
description = "Review pull requests"

[a2a]
maxhops = 4
peers = ["http://127.0.0.1:8081"]
`
	require.NoError(t, os.WriteFile(cfgFile, []byte(content), 0o600))
	t.Setenv("API_TOKEN", "mock-toml-token")
	t.Setenv("WORK_DIR", "/workspace")

	cfg, err := loadConfig(cfgFile)
	require.NoError(t, err)
	assert.Equal(t, ":8082", cfg.Server.HTTP)
	assert.Equal(t, "http://127.0.0.1:8082", cfg.Server.PublicURL)
	assert.Equal(t, "mock-toml-token", cfg.Server.Token)
	assert.Equal(t, "/workspace", cfg.Agent.WorkDir)
	assert.Equal(t, 4, cfg.A2A.MaxHops)
	require.Len(t, cfg.Agent.Skills, 1)
	assert.Equal(t, "review_pr", cfg.Agent.Skills[0].ID)
}
