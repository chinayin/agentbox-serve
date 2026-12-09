package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	goxconfig "github.com/chinayin/gox/config"
	"github.com/goccy/go-yaml"
	"github.com/pelletier/go-toml/v2"

	"github.com/chinayin/agentbox-serve/internal/a2abridge"
	"github.com/chinayin/agentbox-serve/internal/runner"
)

const (
	defaultPermissionMode = "dontAsk"
	bypassPermissionMode  = "bypassPermissions"
)

var placeholderPattern = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// errMultiUserBypass 表示多用户模式与跳过权限检查同时配置，两者互相矛盾。
var errMultiUserBypass = errors.New("config: agent.userconfigroot cannot be combined with permissionmode bypassPermissions")

// AppConfig 定义 agentbox-serve 的完整配置结构（遵循 gox/config 无下划线键名约定）。
type AppConfig struct {
	Server ServerConfig `mapstructure:"server"`
	Log    LogConfig    `mapstructure:"log"`
	Agent  AgentConfig  `mapstructure:"agent"`
	A2A    A2AConfig    `mapstructure:"a2a"`
}

// ServerConfig 定义 HTTP/WS/A2A 监听地址与鉴权配置。
type ServerConfig struct {
	HTTP      string `default:":8080" mapstructure:"http"`
	PublicURL string `mapstructure:"publicurl"`
	Token     string `mapstructure:"token"`
}

// LogConfig 定义日志级别、格式与输出目标。
type LogConfig struct {
	Level  string `default:"info" mapstructure:"level"`
	Format string `default:"json" mapstructure:"format"`
	Output string `default:"stdout" mapstructure:"output"`
}

// SkillConfig 描述单个对外声明的 A2A 技能。
type SkillConfig struct {
	ID          string   `mapstructure:"id"`
	Name        string   `mapstructure:"name"`
	Description string   `mapstructure:"description"`
	Tags        []string `mapstructure:"tags"`
	Examples    []string `mapstructure:"examples"`
}

// AgentConfig 定义 Claude Code 执行护栏与 Agent 身份信息。
type AgentConfig struct {
	Name           string   `default:"agentbox" mapstructure:"name"`
	Description    string   `default:"AgentBox Claude Code API and A2A service" mapstructure:"description"`
	WorkDir        string   `default:"/workspace" mapstructure:"workdir"`
	Binary         string   `default:"claude" mapstructure:"binary"`
	PermissionMode string   `default:"dontAsk" mapstructure:"permissionmode"`
	AllowedTools   []string `mapstructure:"allowedtools"`
	// ExtraArgs 原样追加到 claude 命令行末尾，用来传服务端才能决定的开关（如 --tools、--strict-mcp-config）。
	ExtraArgs []string `mapstructure:"extraargs"`
	// PassEnv 是子进程可继承的环境变量白名单（条目以 * 结尾按前缀匹配）；为空表示全部继承。
	PassEnv []string `mapstructure:"passenv"`
	// RunEnv 是请求可以按次设置的环境变量名单。
	RunEnv []string `mapstructure:"runenv"`
	// UserConfigRoot 非空即启用多用户模式：请求必须带 user，每个用户用该目录下自己的 Claude 配置目录。
	UserConfigRoot string        `mapstructure:"userconfigroot"`
	SystemPrompt   string        `mapstructure:"systemprompt"`
	MaxConcurrency int           `default:"4" mapstructure:"maxconcurrency"`
	MaxBudgetUSD   float64       `default:"2.0" mapstructure:"maxbudgetusd"`
	TimeoutSeconds int           `default:"300" mapstructure:"timeoutseconds"`
	Skills         []SkillConfig `mapstructure:"skills"`
}

// A2AConfig 定义 A2A 防环上限与对端地址列表。Peers 非空时提供委派工具入口，模型只能委派给这里列出的对端。
type A2AConfig struct {
	MaxHops int      `default:"3" mapstructure:"maxhops"`
	Peers   []string `mapstructure:"peers"`
}

// SetDefaults 实现 gox/config.Defaultable，向 viper 注册可由环境变量覆盖的标量键（含 SERVER_TOKEN）。
func (c *AppConfig) SetDefaults(set goxconfig.DefaultOption) {
	set("server.http", ":8080")
	set("server.publicurl", "")
	set("server.token", "")
	set("log.level", "info")
	set("log.format", "json")
	set("log.output", "stdout")
	set("agent.name", "agentbox")
	set("agent.workdir", "/workspace")
	set("agent.binary", "claude")
	set("agent.permissionmode", defaultPermissionMode)
	set("agent.userconfigroot", "")
	set("agent.maxconcurrency", 4)
	set("agent.maxbudgetusd", 2.0)
	set("agent.timeoutseconds", 300)
	set("a2a.maxhops", 3)
}

// loadConfig 通过 gox/config 加载配置文件（兼容 .yaml 与 agentbox 挂载契约的 .toml），
// 未提供配置文件时回退至默认值与环境变量。
func loadConfig(path string) (AppConfig, error) {
	if path == "" {
		return loadDefaultConfig()
	}
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) && path == defaultConfigPath {
			return loadDefaultConfig()
		}
		return AppConfig{}, fmt.Errorf("config: stat %q: %w", path, err)
	}
	if strings.EqualFold(filepath.Ext(path), ".toml") {
		return loadTOMLConfig(path)
	}
	var cfg AppConfig
	if err := goxconfig.NewLoader().Load(path, &cfg); err != nil {
		return cfg, fmt.Errorf("config: load %q: %w", path, err)
	}
	normalizeConfig(&cfg)
	return cfg, validateConfig(cfg)
}

// loadTOMLConfig 解析 TOML 文件并展开其中的 ${VAR} 占位符，再交由 gox/config 叠加默认值与环境变量。
func loadTOMLConfig(path string) (AppConfig, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return AppConfig{}, fmt.Errorf("config: read toml %q: %w", path, err)
	}
	var data map[string]any
	if err := toml.Unmarshal(raw, &data); err != nil {
		return AppConfig{}, fmt.Errorf("config: parse toml %q: %w", path, err)
	}
	expanded := expandPlaceholders(data)
	yamlBytes, err := yaml.Marshal(expanded)
	if err != nil {
		return AppConfig{}, fmt.Errorf("config: convert toml to yaml: %w", err)
	}
	return loadYAMLBytes(yamlBytes)
}

func loadYAMLBytes(data []byte) (AppConfig, error) {
	tmp, err := os.CreateTemp("", "agentbox-serve-*.yaml")
	if err != nil {
		return AppConfig{}, fmt.Errorf("config: create temp yaml: %w", err)
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return AppConfig{}, fmt.Errorf("config: write temp yaml: %w", err)
	}
	_ = tmp.Close()

	var cfg AppConfig
	if err := goxconfig.NewLoader().Load(name, &cfg); err != nil {
		return cfg, fmt.Errorf("config: load yaml: %w", err)
	}
	normalizeConfig(&cfg)
	return cfg, validateConfig(cfg)
}

func expandPlaceholders(v any) any {
	switch node := v.(type) {
	case string:
		return placeholderPattern.ReplaceAllStringFunc(node, func(m string) string {
			sub := placeholderPattern.FindStringSubmatch(m)
			if len(sub) == 2 {
				return os.Getenv(sub[1])
			}
			return m
		})
	case map[string]any:
		out := make(map[string]any, len(node))
		for k, val := range node {
			out[k] = expandPlaceholders(val)
		}
		return out
	case []any:
		out := make([]any, len(node))
		for i, item := range node {
			out[i] = expandPlaceholders(item)
		}
		return out
	default:
		return v
	}
}

func loadDefaultConfig() (AppConfig, error) {
	return loadYAMLBytes([]byte("{}\n"))
}

func normalizeConfig(cfg *AppConfig) {
	if cfg.Server.HTTP == "" {
		cfg.Server.HTTP = ":8080"
	}
	if cfg.Server.PublicURL == "" {
		addr := cfg.Server.HTTP
		if strings.HasPrefix(addr, ":") {
			addr = "127.0.0.1" + addr
		}
		cfg.Server.PublicURL = "http://" + addr
	}
	if cfg.Agent.MaxConcurrency <= 0 {
		cfg.Agent.MaxConcurrency = 4
	}
	if cfg.Agent.TimeoutSeconds <= 0 {
		cfg.Agent.TimeoutSeconds = 300
	}
	if cfg.A2A.MaxHops <= 0 {
		cfg.A2A.MaxHops = 3
	}
}

// validateConfig 拒绝互相矛盾的组合。
func validateConfig(cfg AppConfig) error {
	if cfg.multiUser() && cfg.Agent.PermissionMode == bypassPermissionMode {
		return errMultiUserBypass
	}
	return nil
}

// multiUser 表示是否启用多用户模式。
func (c AppConfig) multiUser() bool {
	return c.Agent.UserConfigRoot != ""
}

func (c AppConfig) runnerOptions() runner.Options {
	timeout := time.Duration(c.Agent.TimeoutSeconds) * time.Second
	maxTimeout := timeout * 2
	if maxTimeout < 10*time.Minute {
		maxTimeout = 10 * time.Minute
	}
	return runner.Options{
		AgentName:      c.Agent.Name,
		Binary:         c.Agent.Binary,
		BaseWorkDir:    c.Agent.WorkDir,
		PermissionMode: c.Agent.PermissionMode,
		DefaultTools:   c.Agent.AllowedTools,
		ExtraArgs:      c.Agent.ExtraArgs,
		PassEnv:        c.Agent.PassEnv,
		RunEnv:         c.Agent.RunEnv,
		UserConfigRoot: c.Agent.UserConfigRoot,
		SystemPrompt:   c.Agent.SystemPrompt,
		MaxConcurrency: c.Agent.MaxConcurrency,
		MaxBudgetUSD:   c.Agent.MaxBudgetUSD,
		DefaultTimeout: timeout,
		MaxTimeout:     maxTimeout,
	}
}

func (c AppConfig) cardSpec() a2abridge.CardSpec {
	skills := make([]a2abridge.SkillSpec, 0, len(c.Agent.Skills))
	for _, s := range c.Agent.Skills {
		skills = append(skills, a2abridge.SkillSpec{
			ID:          s.ID,
			Name:        s.Name,
			Description: s.Description,
			Tags:        s.Tags,
			Examples:    s.Examples,
		})
	}
	return a2abridge.CardSpec{
		Name:        c.Agent.Name,
		Description: c.Agent.Description,
		Version:     version,
		PublicURL:   c.Server.PublicURL,
		RequireAuth: c.Server.Token != "",
		Skills:      skills,
	}
}
