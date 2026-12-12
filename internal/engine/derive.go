package engine

import (
	"time"

	"qc-inspection-task-supervision/internal/model"
)

// Blocker 是「卡在哪一步」的六种稳定卡点类型。
type Blocker string

const (
	BlockerUnassigned       Blocker = "未派发"
	BlockerAwaitReport      Blocker = "待科室回报"
	BlockerAwaitReview      Blocker = "待专员复核"
	BlockerAwaitWriteback   Blocker = "待确认回写"
	BlockerOverdueUnhandled Blocker = "已到期未处理"
	BlockerClosed           Blocker = "已闭环"
)

// Derivation 是从状态机确定性推导出的「卡点 + 该谁动」视图。
type Derivation struct {
	BatchNo     string
	TaskID      string
	State       model.State
	Blocker     Blocker
	Owner       string
	OverdueDays int
}

// Derive 是纯函数：同一种检查单状态必得同一派生视图，不写库、不依赖运行时刻。
func Derive(st TaskState) Derivation {
	return DeriveAt(st, st.OverdueDays)
}

// DeriveAt 用显式传入的逾期天数派生，便于固定时钟复现。
func DeriveAt(st TaskState, overdueDays int) Derivation {
	d := Derivation{
		BatchNo:     st.Task.BatchNo,
		TaskID:      st.Task.TaskID,
		State:       st.State,
		OverdueDays: overdueDays,
	}
	switch st.State {
	case model.StateIssued, model.StateWithdrawn:
		d.Blocker = BlockerUnassigned
		d.Owner = "质控科"
	case model.StateDispatched:
		d.Blocker = BlockerAwaitReport
		d.Owner = "责任科室"
	case model.StateExecuting:
		d.Blocker = BlockerAwaitReview
		d.Owner = "责任科室"
	case model.StatePendingReview:
		d.Blocker = BlockerAwaitWriteback
		d.Owner = "质控科"
	case model.StateOverdue:
		d.Blocker = BlockerOverdueUnhandled
		d.Owner = "质控科"
	case model.StateClosed:
		d.Blocker = BlockerClosed
		d.Owner = "无"
	default:
		d.Blocker = BlockerUnassigned
		d.Owner = "质控科"
	}
	return d
}

// DeriveAll 按输入顺序派生一组检查单的卡点视图。
func DeriveAll(states []TaskState) []Derivation {
	out := make([]Derivation, 0, len(states))
	for _, st := range states {
		out = append(out, Derive(st))
	}
	return out
}

// DeriveWithClock 在给定判定时点与口径提供者下重算逾期天数并派生。
// 提供者为 nil 或未绑定批次时保持自然日旧行为，保证 replay 竖切不变。
func DeriveWithClock(e *Engine, st TaskState, now time.Time) Derivation {
	days := st.OverdueDays
	if e != nil && !st.Task.Deadline.IsZero() && now.After(st.Task.Deadline) {
		e.mu.Lock()
		days = e.overdueDaysLocked(&st, now)
		e.mu.Unlock()
	}
	return DeriveAt(st, days)
}
