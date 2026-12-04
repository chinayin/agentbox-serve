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
