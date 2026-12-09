package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/chinayin/agentbox-serve/internal/reqctx"
)

const (
	userConfigDirPerm = 0o700
	configDirEnvName  = "CLAUDE_CONFIG_DIR"
)

// userPattern 限定用户标识的形状：它会成为目录名，不得以点开头，不得含路径分隔符。
var userPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// baseEnvNames 是启用环境变量白名单后仍然保留的变量，没有它们子进程起不来。
var baseEnvNames = []string{"PATH", "HOME", "USER", "LANG", "LC_ALL", "TZ", "TMPDIR"}

// multiUser 表示是否启用了多用户模式（配置了用户配置根目录）。
func (r *ClaudeRunner) multiUser() bool {
	return r.opts.UserConfigRoot != ""
}

// validateUser 在多用户模式下要求请求带合法的用户标识；单用户模式下只校验形状。
func (r *ClaudeRunner) validateUser(user string) error {
	if user == "" {
		if r.multiUser() {
			return ErrUserRequired
		}
		return nil
	}
	if !userPattern.MatchString(user) {
		return ErrInvalidUser
	}
	return nil
}

// buildChildEnv 组装子进程环境：继承的变量（可经白名单过滤）、A2A 追踪变量、
// 本次运行的变量、以及多用户模式下该用户自己的配置目录。后写入的同名变量生效。
func (r *ClaudeRunner) buildChildEnv(ctx context.Context, req RunRequest) ([]string, error) {
	env := r.inheritedEnv()
	if tid, ok := reqctx.TraceIDFrom(ctx); ok {
		env = append(env, "A2A_TRACE_ID="+tid)
	}
	if rid, ok := reqctx.RequestIDFrom(ctx); ok {
		env = append(env, "A2A_REQUEST_ID="+rid)
	}
	hop := 0
	if h, ok := reqctx.HopFrom(ctx); ok {
		hop = h
	}
	env = append(env, "A2A_HOP="+strconv.Itoa(hop+1))

	for name, value := range req.Env {
		if !slices.Contains(r.opts.RunEnv, name) {
			return nil, fmt.Errorf("%w: %s", ErrEnvNotAllowed, name)
		}
		env = append(env, name+"="+value)
	}

	if r.multiUser() {
		dir, err := r.userConfigDir(req.User)
		if err != nil {
			return nil, err
		}
		env = append(env, configDirEnvName+"="+dir)
	}
	return env, nil
}

// inheritedEnv 返回从服务进程继承的变量；配置了白名单时只留基础变量与白名单命中的变量。
func (r *ClaudeRunner) inheritedEnv() []string {
	all := os.Environ()
	if len(r.opts.PassEnv) == 0 {
		return all
	}
	kept := make([]string, 0, len(all))
	for _, kv := range all {
		name, _, _ := strings.Cut(kv, "=")
		if slices.Contains(baseEnvNames, name) || matchesAnyEnvPattern(r.opts.PassEnv, name) {
			kept = append(kept, kv)
		}
	}
	return kept
}

// matchesAnyEnvPattern 判断变量名是否命中白名单；条目以 * 结尾时按前缀匹配。
func matchesAnyEnvPattern(patterns []string, name string) bool {
	for _, p := range patterns {
		if prefix, ok := strings.CutSuffix(p, "*"); ok {
			if strings.HasPrefix(name, prefix) {
				return true
			}
			continue
		}
		if p == name {
			return true
		}
	}
	return false
}

// userConfigDir 返回并创建该用户的配置目录，会话与记忆都落在这里。
func (r *ClaudeRunner) userConfigDir(user string) (string, error) {
	dir := filepath.Join(r.opts.UserConfigRoot, user)
	if err := os.MkdirAll(dir, userConfigDirPerm); err != nil {
		return "", fmt.Errorf("runner: create user config dir %q: %w", dir, err)
	}
	return dir, nil
}
