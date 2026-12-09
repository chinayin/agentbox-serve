package runner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"syscall"
)

// InteractiveSession 封装长驻的 claude --input-format stream-json --output-format stream-json 子进程，
// 用于支撑 WebSocket 双向流式对话与中途打断。
type InteractiveSession struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	stdout  io.ReadCloser
	release func()

	mu     sync.Mutex
	closed bool
}

// StartInteractiveSession 启动一个双向流式 Claude Code 会话。
// 多用户模式下拒绝：长驻进程没有单次超时与预算上限，也不按用户隔离。
func (r *ClaudeRunner) StartInteractiveSession(ctx context.Context, req RunRequest) (*InteractiveSession, error) {
	if r.multiUser() {
		return nil, ErrInteractiveDisabled
	}
	workDir, err := r.resolveWorkDir(req.WorkDir)
	if err != nil {
		return nil, err
	}
	env, err := r.buildChildEnv(ctx, req)
	if err != nil {
		return nil, err
	}
	release, err := r.limiter.Acquire(ctx, req.SessionID)
	if err != nil {
		return nil, err
	}

	args := r.buildInteractiveArgs(req)
	cmd := exec.Command(r.opts.Binary, args...)
	cmd.Dir = workDir
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		release()
		return nil, fmt.Errorf("runner: interactive stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		release()
		return nil, fmt.Errorf("runner: interactive stdout pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		release()
		return nil, fmt.Errorf("runner: start interactive claude: %w", err)
	}

	return &InteractiveSession{
		cmd:     cmd,
		stdin:   stdin,
		stdout:  stdout,
		release: release,
	}, nil
}

func (r *ClaudeRunner) buildInteractiveArgs(req RunRequest) []string {
	args := []string{
		"-p",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose",
	}
	if r.opts.PermissionMode != "" {
		args = append(args, "--permission-mode", r.opts.PermissionMode)
	}
	if tools := r.selectTools(req.AllowedTools); len(tools) > 0 {
		args = append(args, "--allowedTools", strings.Join(tools, ","))
	}
	if sp := mergeSystemPrompt(r.opts.SystemPrompt, req.AppendSystemPrompt); sp != "" {
		args = append(args, "--append-system-prompt", sp)
	}
	if req.SessionID != "" {
		args = append(args, "--resume", req.SessionID)
	}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	return append(args, r.opts.ExtraArgs...)
}

// SendUserMessage 按 Claude Code stream-json 协议写入一条用户消息。
func (s *InteractiveSession) SendUserMessage(text string) error {
	payload := map[string]any{
		"type": "user",
		"message": map[string]any{
			"role":    "user",
			"content": text,
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("runner: marshal user message: %w", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return fmt.Errorf("runner: session closed")
	}
	_, err = s.stdin.Write(append(raw, '\n'))
	if err != nil {
		return fmt.Errorf("runner: write stdin: %w", err)
	}
	return nil
}

// ReadEvents 持续读取子进程吐出的 stream-json 事件直到 EOF 或回调返回错误。
func (s *InteractiveSession) ReadEvents(onEvent StreamCallback) error {
	scanner := bufio.NewScanner(s.stdout)
	scanner.Buffer(make([]byte, 64*1024), maxScannerLineSize)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var env struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(line, &env); err != nil {
			continue
		}
		rawCopy := append(json.RawMessage(nil), line...)
		if err := onEvent(StreamEvent{Type: env.Type, Raw: rawCopy}); err != nil {
			return err
		}
	}
	return scanner.Err()
}

// Close 关闭输入流、终止子进程组并归还并发槽位。
func (s *InteractiveSession) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()

	_ = s.stdin.Close()
	if s.cmd.Process != nil {
		_ = syscall.Kill(-s.cmd.Process.Pid, syscall.SIGTERM)
	}
	err := s.cmd.Wait()
	s.release()
	return err
}
