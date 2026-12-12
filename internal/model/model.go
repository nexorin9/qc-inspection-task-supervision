// Package model 定义质控检查任务的领域结构、状态枚举与跃迁白名单。
//
// 状态只能经事件推进（见 internal/engine），任何绕过事件直接改写状态的路径都视为违规。
package model

import "fmt"

// State 是检查单的生命周期状态。
type State string

const (
	// StateIssued 已下发：专员把检查单写进批次，尚未指派到责任科室。
	StateIssued State = "已下发"
	// StateDispatched 已派发：已指派到责任科室，等待科室回报。
	StateDispatched State = "已派发"
	// StateExecuting 执行中：科室已回报，材料在办。
	StateExecuting State = "执行中"
	// StatePendingReview 待复核：材料已交，专员待复核。
	StatePendingReview State = "待复核"
	// StateClosed 已关闭：复核通过，结论已写回。
	StateClosed State = "已关闭"
	// StateOverdue 已逾期：已过截止时间仍未闭环。
	StateOverdue State = "已逾期"
	// StateWithdrawn 已撤回：专员撤回该单，等待重新派发。
	StateWithdrawn State = "已撤回"
)

// stateOrder 是状态在界面与导出表里的展示顺序。
var stateOrder = []State{
	StateIssued,
	StateDispatched,
	StateExecuting,
	StatePendingReview,
	StateOverdue,
	StateWithdrawn,
	StateClosed,
}

// AllStates 返回全部状态（按展示顺序）。
func AllStates() []State {
	out := make([]State, len(stateOrder))
	copy(out, stateOrder)
	return out
}

// allowedTransitions 是跃迁白名单：只有列在表内的组合允许发生。
//
// 口径说明（spec.md G6）：院内流程逐院不同，本表为「经验推断」的默认登记，
// 须按院内细则登记版本后调整；越界跃迁一律拒绝并记审计，不静默改数据。
//
// 自跃迁（执行中→执行中、待复核→待复核）表示「同一张单的追加回报 / 复核补充意见」：
// 状态不变，回报条数增加——一张单往往有多个检查项，材料分批交回是常态。
var allowedTransitions = map[State][]State{
	StateIssued:        {StateDispatched, StateOverdue, StateWithdrawn},
	StateDispatched:    {StateExecuting, StateOverdue, StateWithdrawn},
	StateExecuting:     {StateExecuting, StatePendingReview, StateOverdue, StateWithdrawn},
	StatePendingReview: {StatePendingReview, StateClosed, StateExecuting, StateOverdue, StateWithdrawn},
	StateClosed:        {},
	StateOverdue:       {StatePendingReview, StateClosed, StateWithdrawn},
	StateWithdrawn:     {StateDispatched},
}

// CanTransition 判断一次跃迁是否在白名单内。
func CanTransition(from, to State) bool {
	for _, s := range allowedTransitions[from] {
		if s == to {
			return true
		}
	}
	return false
}

// NextStates 返回某状态允许跃迁到的目标状态。
func NextStates(from State) []State {
	out := make([]State, len(allowedTransitions[from]))
	copy(out, allowedTransitions[from])
	return out
}

// String 便于日志输出。
func (s State) String() string { return string(s) }

// IllegalTransitionError 表示一次不被白名单允许的状态跃迁。
type IllegalTransitionError struct {
	From  State
	To    State
	Topic string
}

func (e *IllegalTransitionError) Error() string {
	return fmt.Sprintf("状态跃迁不被允许：%s → %s（事件 %s）", e.From, e.To, e.Topic)
}
