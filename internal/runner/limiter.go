package runner

import (
	"context"
	"sync"
)

// Limiter 同时负责容器级全局并发上限与按 session_id 的串行互斥锁。
type Limiter struct {
	sem chan struct{}

	mu       sync.Mutex
	sessions map[string]*sessionLock
}

type sessionLock struct {
	ch   chan struct{}
	refs int
}

// NewLimiter 创建并发治理器，maxConcurrency <= 0 时默认允许 4 并发。
func NewLimiter(maxConcurrency int) *Limiter {
	if maxConcurrency <= 0 {
		maxConcurrency = 4
	}
	return &Limiter{
		sem:      make(chan struct{}, maxConcurrency),
		sessions: make(map[string]*sessionLock),
	}
}

// Acquire 抢占一个全局并发槽位；若指定了 sessionID，还会等待该会话的独占锁。
// 返回的 release 函数必须且只能调用一次以归还锁与槽位。
func (l *Limiter) Acquire(ctx context.Context, sessionID string) (func(), error) {
	select {
	case l.sem <- struct{}{}:
	default:
		return nil, ErrTooManyConcurrent
	}

	if sessionID == "" {
		var once sync.Once
		return func() {
			once.Do(func() { <-l.sem })
		}, nil
	}

	sl := l.retainSession(sessionID)
	select {
	case sl.ch <- struct{}{}:
	case <-ctx.Done():
		l.releaseSessionRef(sessionID, sl)
		<-l.sem
		return nil, ctx.Err()
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			<-sl.ch
			l.releaseSessionRef(sessionID, sl)
			<-l.sem
		})
	}, nil
}

func (l *Limiter) retainSession(sessionID string) *sessionLock {
	l.mu.Lock()
	defer l.mu.Unlock()
	sl, ok := l.sessions[sessionID]
	if !ok {
		sl = &sessionLock{ch: make(chan struct{}, 1)}
		l.sessions[sessionID] = sl
	}
	sl.refs++
	return sl
}

func (l *Limiter) releaseSessionRef(sessionID string, sl *sessionLock) {
	l.mu.Lock()
	defer l.mu.Unlock()
	sl.refs--
	if sl.refs == 0 && l.sessions[sessionID] == sl {
		delete(l.sessions, sessionID)
	}
}
