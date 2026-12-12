package engine

import (
	"errors"
	"sync"

	"qc-inspection-task-supervision/internal/model"
)

// ErrUnhandledTopic 表示没有消费者能处理该 topic，事件落入不可处理队列。
var ErrUnhandledTopic = errors.New("事件 topic 无消费者，已入不可处理事件队列")

// Handler 是某个 topic 的处理函数。
type Handler func(model.TaskEvent) error

// Bus 按 topic 分派事件；无法分派的事件进入不可处理队列，不静默丢弃。
type Bus struct {
	mu        sync.Mutex
	handlers  map[string]Handler
	unhandled []model.TaskEvent
}

// NewBus 构造一个空总线。
func NewBus() *Bus {
	return &Bus{handlers: map[string]Handler{}}
}

// Register 为 topic 注册消费者。重复注册同一 topic 返回错误。
func (b *Bus) Register(topic string, h Handler) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, exists := b.handlers[topic]; exists {
		return errors.New("topic 已注册：" + topic)
	}
	b.handlers[topic] = h
	return nil
}

// Dispatch 按 GetTopic 的结果把事件交给对应消费者。
func (b *Bus) Dispatch(ev model.TaskEvent) error {
	topic := GetTopic(ev)
	b.mu.Lock()
	h, ok := b.handlers[topic]
	b.mu.Unlock()
	if !ok {
		b.enqueue(ev)
		return ErrUnhandledTopic
	}
	return h(ev)
}

// enqueue 把事件放进不可处理队列。
func (b *Bus) enqueue(ev model.TaskEvent) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.unhandled = append(b.unhandled, ev)
}

// Unhandled 返回不可处理事件队列（只读副本）。
func (b *Bus) Unhandled() []model.TaskEvent {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]model.TaskEvent{}, b.unhandled...)
}

// KnownTopics 返回受支持的 topic（确定序）。
func KnownTopics() []string {
	return []string{
		TopicDispatch, TopicReport, TopicReview,
		TopicClose, TopicOverdue, TopicWithdraw,
	}
}
