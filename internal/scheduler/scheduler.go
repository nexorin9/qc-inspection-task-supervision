// Package scheduler 承担常驻守护进程的后台批次扫描与到期计时。
//
// 时钟可注入；重复扫描幂等；收到停止信号后当前批次处理完才退出，不留半处理终态。
package scheduler

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"qc-inspection-task-supervision/internal/model"
)

// Clock 是可注入时钟。
type Clock interface {
	Now() time.Time
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

// RealClock 返回真实系统时钟。
func RealClock() Clock { return realClock{} }

// FakeClock 是测试与离线重放用的可控时钟。
type FakeClock struct {
	mu  sync.Mutex
	now time.Time
}

// NewFakeClock 在给定时刻构造可控时钟。
func NewFakeClock(now time.Time) *FakeClock { return &FakeClock{now: now} }

// Now 实现 Clock。
func (c *FakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Advance 推进时钟。
func (c *FakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// Set 直接设定时刻。
func (c *FakeClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

// Batch 是一个待处理批次；Generation 变化表示该批次有新工作。
type Batch struct {
	BatchNo    string
	Generation int64
}

// BatchSource 提供待办批次（如 QC 系统读 + 投递目录扫描的结果）。
type BatchSource interface {
	PendingBatches() []Batch
}

// BatchHandler 逐批处理检查单；必须完整处理完一批才返回。
type BatchHandler interface {
	ProcessBatch(batchNo string, now time.Time) error
}

// ErrStopped 表示扫描器已停止，不再接受新批次。
var ErrStopped = errors.New("调度器已停止")

// Scanner 周期性扫描批次。
type Scanner struct {
	clock    Clock
	source   BatchSource
	handler  BatchHandler
	interval time.Duration

	mu        sync.Mutex
	processed map[string]bool
	stopping  bool
	inFlight  bool
	lastErr   error
	stop      chan struct{}
	stopOnce  sync.Once
	wg        sync.WaitGroup
}

// NewScanner 构造扫描器。
func NewScanner(clock Clock, source BatchSource, handler BatchHandler, interval time.Duration) *Scanner {
	if clock == nil {
		clock = RealClock()
	}
	if interval <= 0 {
		interval = time.Minute
	}
	return &Scanner{
		clock: clock, source: source, handler: handler, interval: interval,
		processed: map[string]bool{}, stop: make(chan struct{}),
	}
}

// ScanOnce 执行一轮扫描；同一 batch_no + generation 只处理一次。
func (s *Scanner) ScanOnce() error {
	s.mu.Lock()
	if s.stopping {
		s.mu.Unlock()
		return ErrStopped
	}
	s.inFlight = true
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		s.inFlight = false
		s.mu.Unlock()
	}()

	if s.source == nil || s.handler == nil {
		return errors.New("批次来源或处理器未配置")
	}
	for _, b := range s.source.PendingBatches() {
		key := fmt.Sprintf("%s|%d", b.BatchNo, b.Generation)
		s.mu.Lock()
		seen := s.processed[key]
		if !seen {
			s.processed[key] = true
		}
		s.mu.Unlock()
		if seen {
			continue
		}
		if err := s.handler.ProcessBatch(b.BatchNo, s.clock.Now()); err != nil {
			s.mu.Lock()
			s.lastErr = err
			s.mu.Unlock()
			return err
		}
		// Stop 后当前批次已处理完即退出，不再启动下一批。
		s.mu.Lock()
		stopping := s.stopping
		s.mu.Unlock()
		if stopping {
			return nil
		}
	}
	return nil
}

// Start 启动后台扫描循环。
func (s *Scanner) Start() {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ticker := time.NewTicker(s.interval)
		defer ticker.Stop()
		for {
			select {
			case <-s.stop:
				return
			case <-ticker.C:
				_ = s.ScanOnce()
			}
		}
	}()
}

// Stop 发出停止信号并等待当前批次处理完；不会中断正在处理的批次。
func (s *Scanner) Stop() {
	s.mu.Lock()
	s.stopping = true
	s.stopOnce.Do(func() { close(s.stop) })
	s.mu.Unlock()
	s.wg.Wait()
}

// Wait 等待后台循环退出（需先调用 Stop）。
func (s *Scanner) Wait() { s.wg.Wait() }

// InFlight 返回当前是否有批次正在处理。
func (s *Scanner) InFlight() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inFlight
}

// LastError 返回最近一次扫描错误。
func (s *Scanner) LastError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastErr
}

// OverdueDeriver 产出到期事件（由 engine 实现）。
type OverdueDeriver interface {
	DeriveOverdue(now time.Time) []model.TaskEvent
}

// OverdueTimer 按固定间隔扫描超时任务；重复扫描不重复产事件。
type OverdueTimer struct {
	clock   Clock
	deriver OverdueDeriver

	mu     sync.Mutex
	seen   map[string]bool
	events []model.TaskEvent
}

// NewOverdueTimer 构造到期计时器。
func NewOverdueTimer(clock Clock, deriver OverdueDeriver) *OverdueTimer {
	if clock == nil {
		clock = RealClock()
	}
	return &OverdueTimer{clock: clock, deriver: deriver, seen: map[string]bool{}}
}

// Tick 扫描一次，返回本次新增的到期事件。
func (t *OverdueTimer) Tick() []model.TaskEvent {
	events := t.deriver.DeriveOverdue(t.clock.Now())
	t.mu.Lock()
	defer t.mu.Unlock()
	var fresh []model.TaskEvent
	for _, ev := range events {
		key := ev.IdempotencyKey
		if key == "" {
			key = ev.EventID
		}
		if key == "" || t.seen[key] {
			continue
		}
		t.seen[key] = true
		t.events = append(t.events, ev)
		fresh = append(fresh, ev)
	}
	return fresh
}

// Events 返回累计产出的到期事件（只读副本）。
func (t *OverdueTimer) Events() []model.TaskEvent {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]model.TaskEvent{}, t.events...)
}
