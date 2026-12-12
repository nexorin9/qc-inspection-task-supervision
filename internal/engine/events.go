// Package engine 是检查单生命周期的状态机内核。
//
// 机制来源与改写说明见 spec.md §10「开源对照」：源产品主能力是「事件按 topic
// 分发推进执行单元生命周期」，本产品保留该主路径，把对象换成检查单：
// 事件 topic 由 /tasks/* 改写为 /inspection/*，状态只能经事件推进，
// 非法跃迁一律拒绝并记审计，不静默改数据。
package engine

import (
	"errors"
	"fmt"

	"qc-inspection-task-supervision/internal/model"
)

// 检查单生命周期事件的 topic。
const (
	// TopicDispatch 已派发：专员把检查单指派到责任科室。
	TopicDispatch = "/inspection/dispatch"
	// TopicReport 回报：科室交回材料。
	TopicReport = "/inspection/report"
	// TopicReview 复核：专员复核科室交回的材料。
	TopicReview = "/inspection/review"
	// TopicClose 关闭：复核通过，结论写回并闭环。
	TopicClose = "/inspection/close"
	// TopicOverdue 逾期：到期事实派生出的事件。
	TopicOverdue = "/inspection/overdue"
	// TopicWithdraw 撤回：专员撤回该单。
	TopicWithdraw = "/inspection/withdraw"
	// TopicUnknown 未知 topic：事件落入「不可处理事件」队列。
	TopicUnknown = "/inspection/?"
)

// topicTargets 是 topic 到目标状态的映射。
var topicTargets = map[string]model.State{
	TopicDispatch: model.StateDispatched,
	TopicReport:   model.StateExecuting,
	TopicReview:   model.StatePendingReview,
	TopicClose:    model.StateClosed,
	TopicOverdue:  model.StateOverdue,
	TopicWithdraw: model.StateWithdrawn,
}

// GetTopic 把事件映射到 topic。未知事件返回 TopicUnknown，
// 调用方须把它落进「不可处理事件」队列而不是丢弃。
func GetTopic(ev model.TaskEvent) string {
	if ev.Topic == "" {
		return TopicUnknown
	}
	if _, ok := topicTargets[ev.Topic]; !ok {
		return TopicUnknown
	}
	return ev.Topic
}

// topicLabel 是 topic 的中文说明，用于审计条目。
func topicLabel(topic string) string {
	switch topic {
	case TopicDispatch:
		return "派发"
	case TopicReport:
		return "回报"
	case TopicReview:
		return "复核"
	case TopicClose:
		return "关闭"
	case TopicOverdue:
		return "逾期"
	case TopicWithdraw:
		return "撤回"
	default:
		return "未知事件"
	}
}

// ErrTaskNotFound 表示批次内找不到该检查单。
type ErrTaskNotFound struct {
	BatchNo string
	TaskID  string
}

func (e *ErrTaskNotFound) Error() string {
	return fmt.Sprintf("本批次无此单：批次 %s · 检查单 %s（不跨批次猜）", e.BatchNo, e.TaskID)
}

// ErrDuplicateEvent 表示事件级幂等命中：同一次投递被重复提交。
//
// 命中时不推进状态、不产生第二条审计条目，调用方据此把它计为「重复」而不是「失败」。
var ErrDuplicateEvent = errors.New("事件幂等命中：本次投递与既有事件重复")
