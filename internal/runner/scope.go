package runner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"maps"
	"sync"

	"github.com/chinayin/agentbox-serve/internal/reqctx"
)

const (
	// runKeyEnvName 是子进程拿到的运行密钥变量名，回调服务端的工具用它证明自己属于哪次运行。
	runKeyEnvName = "AGENTBOX_RUN_KEY"
	runKeyBytes   = 32
)

// RunScope 是一次运行的身份与追踪信息。运行期间回调服务端的工具（如跨 agent 委派）从这里取身份，
// 而不是从模型填的参数里取。
type RunScope struct {
	User      string
	Env       map[string]string
	Hop       int // 本次运行再向外调用时使用的跳数
	TraceID   string
	RequestID string
}

// scopeRegistry 保存正在执行的运行，键是只在该次运行期间有效的随机密钥。
type scopeRegistry struct {
	mu     sync.Mutex
	scopes map[string]RunScope
}

func newScopeRegistry() *scopeRegistry {
	return &scopeRegistry{scopes: make(map[string]RunScope)}
}

// open 登记一次运行，返回它的密钥与注销函数。
func (s *scopeRegistry) open(scope RunScope) (string, func(), error) {
	var raw [runKeyBytes]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", nil, fmt.Errorf("runner: generate run key: %w", err)
	}
	key := hex.EncodeToString(raw[:])

	s.mu.Lock()
	s.scopes[key] = scope
	s.mu.Unlock()

	return key, func() {
		s.mu.Lock()
		delete(s.scopes, key)
		s.mu.Unlock()
	}, nil
}

func (s *scopeRegistry) lookup(key string) (RunScope, bool) {
	if key == "" {
		return RunScope{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	scope, ok := s.scopes[key]
	return scope, ok
}

// LookupScope 按运行密钥查找正在执行的运行；运行结束后密钥立即失效。
func (r *ClaudeRunner) LookupScope(key string) (RunScope, bool) {
	return r.scopes.lookup(key)
}

// newRunScope 从入站请求的上下文与请求体收集本次运行的身份与追踪信息。
func newRunScope(ctx context.Context, req RunRequest) RunScope {
	scope := RunScope{
		User: req.User,
		Env:  maps.Clone(req.Env),
		Hop:  outboundHop(ctx),
	}
	scope.TraceID, _ = reqctx.TraceIDFrom(ctx)
	scope.RequestID, _ = reqctx.RequestIDFrom(ctx)
	return scope
}

// outboundHop 返回本次运行再向外调用时的跳数：入站跳数加一。
func outboundHop(ctx context.Context) int {
	hop, _ := reqctx.HopFrom(ctx)
	return hop + 1
}
