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

## 开发与校验

```bash
make check   # 运行固定版本 golangci-lint 格式化/检查 + 带 -race 的单元测试
make release # 本地打包多平台 snapshot 归档
```
