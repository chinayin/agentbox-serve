package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/chinayin/agentbox-serve/internal/a2abridge"
	"github.com/chinayin/agentbox-serve/internal/reqctx"
)

// 以下环境变量由父级 agentbox-serve 在拉起 Claude Code 子进程时自动注入，
// 供容器内运行的 discover / call 子命令透传跨 Agent 链路追踪与防环跳数。
const (
	envA2APeers     = "A2A_PEERS"
	envA2ATraceID   = "A2A_TRACE_ID"
	envA2ARequestID = "A2A_REQUEST_ID"
	envA2AHop       = "A2A_HOP"
	envServerToken  = "SERVER_TOKEN"
)

var (
	flagPeers        string
	flagSkill        string
	flagTarget       string
	flagPrompt       string
	flagContextID    string
	flagOutputSchema string
	flagToken        string
)

var discoverCmd = &cobra.Command{
	Use:   "discover",
	Short: "探测并列出在线的对端 A2A Agent 及其技能（读取标准 /.well-known/agent-card.json）",
	RunE:  runDiscover,
}

var callCmd = &cobra.Command{
	Use:   "call",
	Short: "通过标准 A2A 协议向目标 Agent 委派任务并输出 JSON 结果",
	RunE:  runCall,
}

func init() {
	discoverCmd.Flags().StringVar(&flagPeers, "peers", "", "逗号分隔的对端地址列表（默认读配置或 A2A_PEERS）")
	discoverCmd.Flags().StringVar(&flagSkill, "skill", "", "按技能 ID 过滤在线 Agent")

	callCmd.Flags().StringVar(&flagPeers, "peers", "", "逗号分隔的对端地址列表（默认读配置或 A2A_PEERS）")
	callCmd.Flags().StringVar(&flagTarget, "to", "", "目标 Agent 名称（可与 --skill 二选一或同时指定）")
	callCmd.Flags().StringVar(&flagSkill, "skill", "", "按技能 ID 自动匹配目标 Agent")
	callCmd.Flags().StringVar(&flagPrompt, "prompt", "", "发送给目标 Agent 的任务提示词")
	callCmd.Flags().StringVar(&flagContextID, "context-id", "", "可选 A2A contextId，用于多轮会话续接")
	callCmd.Flags().StringVar(&flagOutputSchema, "output-schema", "", "可选 JSON Schema 字符串，要求目标返回结构化 DataPart")
	callCmd.Flags().StringVar(&flagToken, "token", "", "Bearer 鉴权令牌（默认读配置或 SERVER_TOKEN）")

	rootCmd.AddCommand(discoverCmd, callCmd)
}

func runDiscover(cmd *cobra.Command, _ []string) error {
	peers, _ := resolvePeersAndToken()
	disc := a2abridge.NewStaticDiscoverer(peers, nil)
	items, err := disc.Discover(cmd.Context(), flagSkill)
	if err != nil {
		return err
	}
	return writeJSONStdout(items)
}

func runCall(cmd *cobra.Command, args []string) error {
	prompt := strings.TrimSpace(flagPrompt)
	if prompt == "" && len(args) > 0 {
		prompt = strings.Join(args, " ")
	}
	if prompt == "" {
		return fmt.Errorf("call: 必须通过 --prompt 或位置参数提供任务内容")
	}

	peers, token := resolvePeersAndToken()
	ctx := enrichOutboundContext(cmd.Context())
	client := a2abridge.NewCallClient(a2abridge.NewStaticDiscoverer(peers, nil), nil)

	var schema json.RawMessage
	if trimmed := strings.TrimSpace(flagOutputSchema); trimmed != "" {
		if !json.Valid([]byte(trimmed)) {
			return fmt.Errorf("call: --output-schema 不是合法的 JSON")
		}
		schema = json.RawMessage(trimmed)
	}

	res, err := client.Send(ctx, a2abridge.CallRequest{
		TargetName:   flagTarget,
		SkillID:      flagSkill,
		Prompt:       prompt,
		ContextID:    flagContextID,
		OutputSchema: schema,
		Token:        token,
	})
	if err != nil {
		return err
	}
	return writeJSONStdout(res)
}

func resolvePeersAndToken() ([]string, string) {
	var peers []string
	var token string

	if cfg, err := loadConfig(configPath); err == nil {
		peers = append(peers, cfg.A2A.Peers...)
		token = cfg.Server.Token
	}
	if flagPeers != "" {
		peers = splitCSV(flagPeers)
	} else if len(peers) == 0 {
		if env := os.Getenv(envA2APeers); env != "" {
			peers = splitCSV(env)
		}
	}
	if flagToken != "" {
		token = flagToken
	} else if token == "" {
		token = os.Getenv(envServerToken)
	}
	return peers, token
}

func enrichOutboundContext(ctx context.Context) context.Context {
	if tid := strings.TrimSpace(os.Getenv(envA2ATraceID)); tid != "" {
		ctx = reqctx.WithTraceID(ctx, tid)
	}
	if rid := strings.TrimSpace(os.Getenv(envA2ARequestID)); rid != "" {
		ctx = reqctx.WithRequestID(ctx, rid)
	}
	if rawHop := strings.TrimSpace(os.Getenv(envA2AHop)); rawHop != "" {
		if hop, err := strconv.Atoi(rawHop); err == nil && hop > 0 {
			ctx = reqctx.WithHop(ctx, hop)
		}
	}
	return ctx
}

func splitCSV(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func writeJSONStdout(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
