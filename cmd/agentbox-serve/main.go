package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

const defaultConfigPath = "config/config.yaml"

var configPath string

var rootCmd = &cobra.Command{
	Use:     "agentbox-serve",
	Short:   "Thin HTTP/SSE/WebSocket and A2A v1.0 server wrapper for AgentBox Claude Code",
	Version: fmt.Sprintf("%s (commit=%s, date=%s)", version, commit, date),
}

func init() {
	rootCmd.PersistentFlags().StringVarP(&configPath, "config", "c", defaultConfigPath, "配置文件路径（YAML/TOML）")
}

func main() {
	if err := rootCmd.Execute(); err != nil {
		os.Exit(1)
	}
}
