package webhook

import (
	"sort"

	"qc-inspection-task-supervision/internal/model"
)

// Reorderer 按 seq 为主键、occurred_at 为次键把乱序到达的事件重排。
// 事件按序「就绪」后才交给状态机，避免先到的大 seq 事件先推进造成时序倒挂。
type Reorderer struct {
	pending     []Event
	next        int // 下一个期望 seq（默认 1，可由 SetNextSeq 配置起点）
	lastDrained int // 已按序交付的最大 seq，用于丢弃迟到旧事件
}

func NewReorderer() *Reorderer { return &Reorderer{next: 1} }

// SetNextSeq 配置期望的起始 seq（只在尚未交付任何事件时生效）。
func (r *Reorderer) SetNextSeq(seq int) {
	if r.lastDrained == 0 && seq > 0 {
		r.next = seq
	}
}

// Add 加入一个事件，返回本次可就绪交付的内部事件（可能为空）。
func (r *Reorderer) Add(ev Event) []model.TaskEvent {
	if ev.Seq <= r.lastDrained {
		// 迟到的旧事件：幂等丢弃，不再推进。
		return nil
	}
	r.pending = append(r.pending, ev)
	return r.Drain()
}

// Drain 按序取出所有连续就绪的事件。
func (r *Reorderer) Drain() []model.TaskEvent {
	sort.SliceStable(r.pending, func(i, j int) bool {
		if r.pending[i].Seq != r.pending[j].Seq {
			return r.pending[i].Seq < r.pending[j].Seq
		}
		return r.pending[i].OccurredAt.Before(r.pending[j].OccurredAt)
	})
	var ready []model.TaskEvent
	for len(r.pending) > 0 && r.pending[0].Seq == r.next {
		ev := r.pending[0]
		ready = append(ready, ev.ToTaskEvent())
		r.lastDrained = ev.Seq
		r.next++
		r.pending = r.pending[1:]
	}
	return ready
}

// Pending 返回缓冲中的事件数（用于观测乱序缺口）。
func (r *Reorderer) Pending() int { return len(r.pending) }

// SortEvents 纯函数形式：把一批事件按 seq + occurred_at 排序。
func SortEvents(events []Event) []Event {
	out := append([]Event(nil), events...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Seq != out[j].Seq {
			return out[i].Seq < out[j].Seq
		}
		return out[i].OccurredAt.Before(out[j].OccurredAt)
	})
	return out
}
