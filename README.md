# agentbox-serve

面向 [agentbox](https://github.com/chinayin/agentbox) 的轻量 HTTP / SSE / WebSocket 与标准 **A2A v1.0** 薄层服务，底层直调 `claude -p` 并基于官方 Go SDK（`github.com/a2aproject/a2a-go/v2`）实现标准协议互操作。

## 能力一览

- **单兵对外 API**：
  - `POST /v1/runs`：支持 `sync`（同步 JSON）、`stream`（SSE 实时事件流）、`async`（异步任务 + `GET /v1/runs/:id` + `POST /v1/runs/:id/cancel`），完整映射 `--json-schema`、`--allowedTools`、`--resume`、`--max-budget-usd`、`--max-turns`。
  - `GET /v1/ws`：双向流式 WebSocket，底层桥接 `claude -p --input-format stream-json --output-format stream-json`，支持实时对话与 `{"type":"cancel"}` 中断。
- **标准 A2A v1.0 协议**：
  - `GET /.well-known/agent-card.json`：发布标准 AgentCard，同时声明 `HTTP+JSON`（`/a2a`）与 `JSONRPC`（`/a2a/rpc`）双传输绑定及 `Bearer` 安全方案。
  - `/a2a/*` 与 `/a2a/rpc`：分别由官方 `a2asrv.NewRESTHandler` 与 `a2asrv.NewJSONRPCHandler` 提供完整 `SendMessage`、`StreamMessage`、`GetTask`、`CancelTask` 能力。
  - `agentbox-serve discover` / `agentbox-serve call`：内置基于官方 `a2aclient.NewFromCard` 的出站 CLI，供容器内 Claude Code 动态发现与委派其他 Agent，自动透传 `traceparent`、`X-Request-Id` 与 `X-A2A-Hop`。
- **生产级治理护栏**：
  - 独立进程组（`Setpgid`），超时/取消时 `SIGTERM → SIGKILL` 清理整个进程组，防止孙进程耗尽 `pids: 512`；
  - 容器级并发上限（超限返回 `429`）+ 同 `session_id` 串行锁；
  - `X-A2A-Hop` 防环闸门（超 `maxhops` 返回 `422`）+ 工作目录防穿越校验。

## 快速开始

```bash
make build
SERVER_TOKEN=mock-token ./bin/agentbox-serve run --config config/config.yaml
```

查看在线对端 Agent 与跨 Agent 委派：

```bash
./bin/agentbox-serve discover --peers http://127.0.0.1:8081,http://127.0.0.1:8082
./bin/agentbox-serve call --peers http://127.0.0.1:8081 --skill security_review --token mock-token --prompt "审查 /workspace/app.py"
```

## 权限与多用户

`agent` 段里决定模型能做什么的配置，都只能由服务端给出，请求改不了：

| 配置 | 作用 |
|---|---|
| `permissionmode` | 传给 `--permission-mode`，默认 `dontAsk`：没有放行的工具一律拒绝 |
| `allowedtools` | 免确认的工具列表，也是上限：请求里的 `allowed_tools` 只能从中挑，不能加 |
| `extraargs` | 原样追加到 `claude` 命令行末尾。`allowedtools` 只免确认、不移除工具，要让模型没有 shell 必须在这里传 `--tools`；MCP 相关的 `--mcp-config`、`--strict-mcp-config` 也放这里 |
| `passenv` | 子进程可继承的环境变量白名单，条目以 `*` 结尾按前缀匹配。不配则全部继承，服务端的密钥也会进子进程 |
| `runenv` | 请求可以用 `env` 字段按次设置的环境变量名单，名单外的名字返回 `400` |
| `userconfigroot` | 非空即启用多用户模式，见下 |

多用户模式（一个实例给多个最终用户共用）：

- `POST /v1/runs` 必须带 `user`，每个用户的 Claude 配置目录是 `<userconfigroot>/<user>`，会话互不可见：拿别人的 `session_id` 续接会失败。
- 带 `user` 创建的异步任务，查询与取消要用 `?user=` 给出同一个用户，否则返回 `404`。
- 只提供 `/v1/runs` 与健康探针。WebSocket 是没有单次超时与预算的长驻进程，A2A 的调用方是另一个由模型驱动的 agent，两者在该模式下都不注册。
- 与 `permissionmode = "bypassPermissions"` 同时配置会在启动时报错。
- 身份由调用方（网关）在 `user` 与 `env` 里给出，模型没有 shell 时读不到也改不了。

```toml
[agent]
permissionmode = "dontAsk"
allowedtools = ["Skill", "Read(//workspace/.claude/skills/**)", "mcp__tools__query"]
extraargs = ["--tools", "Skill,Read", "--strict-mcp-config", "--mcp-config", "/workspace/mcp.json", "--setting-sources", "project"]
passenv = ["ANTHROPIC_*", "CLAUDE_CODE_*", "MISE_*"]
runenv = ["AGENT_RUN_TOKEN"]
userconfigroot = "/state/users"
```

从 0.1 升级要注意两点：`permissionmode` 的默认值由 `bypassPermissions` 改为 `dontAsk`，依赖旧默认值的配置要显式写出；请求里的 `allowed_tools` 不再能超出配置的 `allowedtools`。

## 开发与校验

```bash
make check   # 运行固定版本 golangci-lint 格式化/检查 + 带 -race 的单元测试
make release # 本地打包多平台 snapshot 归档
```
