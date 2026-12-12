package engine

import (
	"fmt"
	"sync"

	"qc-inspection-task-supervision/internal/model"
)

// Monitor 是同一状态事件的一个消费者（窗口列表 / 到期清单 / 催办草稿 / 审计 / 指标）。
type Monitor interface {
	Notify(ev model.TaskEvent) error
}

// MonitorFunc 把函数适配成 Monitor。
type MonitorFunc func(model.TaskEvent) error

// Notify 实现 Monitor。
func (f MonitorFunc) Notify(ev model.TaskEvent) error { return f(ev) }

// NoopMonitor 是无订阅者时的空实现：事件推进不报错、不阻塞。
type NoopMonitor struct{}

// NewNoopMonitor 返回空监视器。
func NewNoopMonitor() Monitor { return NoopMonitor{} }

// Notify 实现 Monitor。
func (NoopMonitor) Notify(model.TaskEvent) error { return nil }

// MonitorError 记录单个消费者的失败，便于结构化日志与指标统计。
type MonitorError struct {
	Index int
	Err   error
}

// Error 实现 error。
func (e MonitorError) Error() string { return fmt.Sprintf("monitor[%d]: %v", e.Index, e.Err) }

// MultiMonitor 按注册顺序把同一事件推给多个消费者；单个消费者失败或 panic
// 不影响其余消费者，失败被记录并可计入指标。
type MultiMonitor struct {
	mu       sync.Mutex
	monitors []Monitor
	errors   []MonitorError
}

// NewMultiMonitor 用给定消费者构造组合监视器。
func NewMultiMonitor(monitors ...Monitor) *MultiMonitor {
	return &MultiMonitor{monitors: append([]Monitor{}, monitors...)}
}

// Add 追加一个消费者（顺序即通知顺序）。
func (m *MultiMonitor) Add(mon Monitor) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.monitors = append(m.monitors, mon)
}

// Notify 实现 Monitor：按稳定顺序通知全部消费者，始终返回 nil，
// 保证任一消费者失败不影响事件推进；失败条目通过 Failures/Errors 读取并计入指标。
func (m *MultiMonitor) Notify(ev model.TaskEvent) error {
	_ = m.NotifyAll(ev)
	return nil
}

// NotifyAll 按稳定顺序通知全部消费者；返回本次失败条目（可能为空）。
func (m *MultiMonitor) NotifyAll(ev model.TaskEvent) []MonitorError {
	m.mu.Lock()
	ordered := append([]Monitor{}, m.monitors...)
	m.mu.Unlock()

	var failed []MonitorError
	for i, mon := range ordered {
		if mon == nil {
			continue
		}
		if err := safeNotify(mon, ev); err != nil {
			me := MonitorError{Index: i, Err: err}
			failed = append(failed, me)
			m.mu.Lock()
			m.errors = append(m.errors, me)
			m.mu.Unlock()
		}
	}
	return failed
}

// safeNotify 捕获消费者 panic，把它转成错误供统计，不影响后续消费者。
func safeNotify(mon Monitor, ev model.TaskEvent) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("消费者 panic: %v", r)
		}
	}()
	return mon.Notify(ev)
}

// Failures 返回累计失败数（供指标使用）。
func (m *MultiMonitor) Failures() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.errors)
}

// Errors 返回累计失败条目（只读副本）。
func (m *MultiMonitor) Errors() []MonitorError {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]MonitorError{}, m.errors...)
}
