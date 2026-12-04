package runner

import (
	"context"
	"sync"
	"time"
)

const defaultMaxStoredRuns = 500

// RunStore 维护异步任务的内存状态与取消句柄。
type RunStore struct {
	mu      sync.RWMutex
	maxSize int
	order   []string
	runs    map[string]*storedRun
}

type storedRun struct {
	result RunResult
	cancel context.CancelFunc
}

// NewRunStore 创建有界内存任务仓库，防止长时间运行导致内存无限增长。
func NewRunStore(maxSize int) *RunStore {
	if maxSize <= 0 {
		maxSize = defaultMaxStoredRuns
	}
	return &RunStore{
		maxSize: maxSize,
		runs:    make(map[string]*storedRun),
	}
}

// Create 登记一个新的排队中任务及其取消函数。
func (s *RunStore) Create(runID, agentName string, cancel context.CancelFunc) RunResult {
	now := time.Now().UTC()
	initial := RunResult{
		RunID:     runID,
		Agent:     agentName,
		Status:    StatusRunning,
		CreatedAt: now,
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.runs[runID] = &storedRun{result: initial, cancel: cancel}
	s.order = append(s.order, runID)
	s.evictLocked()
	return initial
}

// Complete 用最终结果更新任务记录并清理取消句柄。
func (s *RunStore) Complete(res RunResult) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.runs[res.RunID]
	if !ok {
		return
	}
	entry.result = res
	entry.cancel = nil
}

// Get 查询指定 runID 的任务快照。
func (s *RunStore) Get(runID string) (RunResult, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	entry, ok := s.runs[runID]
	if !ok {
		return RunResult{}, false
	}
	return entry.result, true
}

// Cancel 触发正在运行任务的取消回调；若任务已结束则直接返回当前快照。
func (s *RunStore) Cancel(runID string) (RunResult, error) {
	s.mu.Lock()
	entry, ok := s.runs[runID]
	if !ok {
		s.mu.Unlock()
		return RunResult{}, ErrRunNotFound
	}
	cancel := entry.cancel
	if cancel != nil {
		entry.result.Status = StatusCanceled
		entry.cancel = nil
	}
	snapshot := entry.result
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	return snapshot, nil
}

func (s *RunStore) evictLocked() {
	for len(s.order) > s.maxSize {
		oldest := s.order[0]
		s.order = s.order[1:]
		if entry, ok := s.runs[oldest]; ok && entry.cancel == nil {
			delete(s.runs, oldest)
		}
	}
}
