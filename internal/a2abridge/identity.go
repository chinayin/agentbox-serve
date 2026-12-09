package a2abridge

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
)

const (
	// HeaderUser 携带这次调用代表的最终用户。它由调用方的服务进程写入，模型接触不到。
	HeaderUser = "X-A2A-User"
	// HeaderRunEnv 携带按次环境变量（如网关签发的运行令牌），值是 JSON 对象的 base64url 编码。
	// 走请求头而不走消息元数据，是为了不让令牌落进任务历史。
	HeaderRunEnv = "X-A2A-Run-Env"
)

// appendIdentity 把用户与按次变量写进出站请求头。
func appendIdentity(params a2aclient.ServiceParams, user string, runEnv map[string]string) error {
	if user != "" {
		params.Append(HeaderUser, user)
	}
	if len(runEnv) == 0 {
		return nil
	}
	raw, err := json.Marshal(runEnv)
	if err != nil {
		return fmt.Errorf("a2abridge: encode run env: %w", err)
	}
	params.Append(HeaderRunEnv, base64.RawURLEncoding.EncodeToString(raw))
	return nil
}

// identityFrom 从入站请求头取出用户与按次变量；两者都可以缺省，是否必填由执行器决定。
func identityFrom(params *a2asrv.ServiceParams) (string, map[string]string, error) {
	user := firstParam(params, HeaderUser)
	encoded := firstParam(params, HeaderRunEnv)
	if encoded == "" {
		return user, nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return "", nil, ErrInvalidRunEnv
	}
	var runEnv map[string]string
	if err := json.Unmarshal(raw, &runEnv); err != nil {
		return "", nil, ErrInvalidRunEnv
	}
	return user, runEnv, nil
}

func firstParam(params *a2asrv.ServiceParams, key string) string {
	vals, ok := params.Get(key)
	if !ok || len(vals) == 0 {
		return ""
	}
	return strings.TrimSpace(vals[0])
}

// CallOutcome 是一次出站调用里对调用方有用的部分。
type CallOutcome struct {
	OK        bool
	ContextID string
	Text      string
}

// Summarize 把 SendMessage 的结果压成文本：任务取产物，没有产物时取状态消息；直接回复的消息取正文。
func Summarize(res a2a.SendMessageResult) CallOutcome {
	switch v := res.(type) {
	case *a2a.Task:
		out := CallOutcome{OK: v.Status.State == a2a.TaskStateCompleted, ContextID: v.ContextID}
		var sections []string
		for _, artifact := range v.Artifacts {
			if artifact != nil {
				sections = append(sections, partsText(artifact.Parts)...)
			}
		}
		if len(sections) == 0 && v.Status.Message != nil {
			sections = partsText(v.Status.Message.Parts)
		}
		out.Text = strings.Join(sections, "\n")
		return out
	case *a2a.Message:
		return CallOutcome{OK: true, ContextID: v.ContextID, Text: strings.Join(partsText(v.Parts), "\n")}
	default:
		return CallOutcome{}
	}
}

// partsText 取出各段内容的文本；结构化数据序列化成 JSON。
func partsText(parts a2a.ContentParts) []string {
	var sections []string
	for _, p := range parts {
		if p == nil {
			continue
		}
		if txt := strings.TrimSpace(p.Text()); txt != "" {
			sections = append(sections, txt)
			continue
		}
		if d := p.Data(); d != nil {
			if raw, err := json.Marshal(d); err == nil {
				sections = append(sections, string(raw))
			}
		}
	}
	return sections
}
