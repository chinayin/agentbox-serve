package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"

	"github.com/chinayin/agentbox-serve/internal/runner"
)

// interactiveStarter 抽象双向流式 Claude 会话启动接口。
type interactiveStarter interface {
	StartInteractiveSession(ctx context.Context, req runner.RunRequest) (*runner.InteractiveSession, error)
}

type wsClientMsg struct {
	Type    string `json:"type"`
	Content string `json:"content,omitempty"`
}

// WSHandler 处理 GET /v1/ws 双向流式对话连接。
type WSHandler struct {
	starter interactiveStarter
}

// NewWSHandler 创建 WebSocket 处理器。
func NewWSHandler(starter interactiveStarter) *WSHandler {
	if starter == nil {
		panic("httpapi: NewWSHandler: starter must not be nil")
	}
	return &WSHandler{starter: starter}
}

// HandleConnect 升级 WebSocket 并将消息双向桥接到 Claude Code 的 stream-json 管道。
// 客户端协议：
//   - 发送 {"type":"message","content":"..."} 发起或继续对话
//   - 发送 {"type":"cancel"} 主动终止当前会话
//   - 服务端持续推送 Claude Code 原始 stream-json 事件文本帧
func (h *WSHandler) HandleConnect(c *gin.Context) {
	ctx := c.Request.Context()
	req := runner.RunRequest{
		SessionID: c.Request.URL.Query().Get("session_id"),
		Model:     c.Request.URL.Query().Get("model"),
		WorkDir:   c.Request.URL.Query().Get("workdir"),
	}

	sess, err := h.starter.StartInteractiveSession(ctx, req)
	if err != nil {
		writeRunnerErr(c, ctx, err)
		return
	}

	conn, err := websocket.Accept(c.Writer, c.Request, &websocket.AcceptOptions{
		InsecureSkipVerify: true,
	})
	if err != nil {
		_ = sess.Close()
		slog.WarnContext(ctx, "httpapi: websocket accept failed", "error", err)
		return
	}
	defer func() {
		_ = sess.Close()
		_ = conn.Close(websocket.StatusNormalClosure, "session closed")
	}()

	wsCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	go pumpSessionToWS(wsCtx, cancel, conn, sess)
	readWSToSession(wsCtx, conn, sess)
}

func pumpSessionToWS(ctx context.Context, cancel context.CancelFunc, conn *websocket.Conn, sess *runner.InteractiveSession) {
	defer cancel()
	err := sess.ReadEvents(func(ev runner.StreamEvent) error {
		return conn.Write(ctx, websocket.MessageText, ev.Raw)
	})
	if err != nil && !errors.Is(err, context.Canceled) {
		slog.DebugContext(ctx, "httpapi: websocket stream ended", "error", err)
	}
}

func readWSToSession(ctx context.Context, conn *websocket.Conn, sess *runner.InteractiveSession) {
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		var msg wsClientMsg
		if err := json.Unmarshal(data, &msg); err != nil {
			_ = writeWSError(ctx, conn, "invalid json payload")
			continue
		}
		if msg.Type == "cancel" {
			return
		}
		if msg.Type == "message" && strings.TrimSpace(msg.Content) != "" {
			if err := sess.SendUserMessage(msg.Content); err != nil {
				_ = writeWSError(ctx, conn, "failed to write message to agent")
				return
			}
		}
	}
}

func writeWSError(ctx context.Context, conn *websocket.Conn, message string) error {
	raw, _ := json.Marshal(map[string]string{
		"type":  "error",
		"error": message,
	})
	return conn.Write(ctx, websocket.MessageText, raw)
}
