package engine

import (
	"fmt"
	"sort"
	"sync"
	"time"

	"qc-inspection-task-supervision/internal/model"
)

// TaskState 是一张检查单在引擎里的当前状态。
type TaskState struct {
	Task         model.InspectionTask
	State        model.State
	Seq          int
	OverdueDays  int
	LastEventAt  time.Time
	ReportCount  int
	AuditCount   int
	RejectReason string
}

// OverdueProvider 把逾期天数计算委托给口径登记中心，避免 engine ↔ policy 循环依赖。
type OverdueProvider interface {
	OverdueDays(batchNo string, deadline, now time.Time) (int, error)
}

// ConflictError 表示事件被时序冲突检测拦截。
type ConflictError struct {
	ConflictType model.TimeConflictType
	BatchNo      string
	TaskID       string
	EventID      string
	Seq          int
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("时序冲突 %s：批次 %s 检查单 %s 事件 %s（seq=%d）",
		e.ConflictType, e.BatchNo, e.TaskID, e.EventID, e.Seq)
}

// Engine 是检查单状态机。
//
// 复合键 batch_no + task_id 天然完成批次隔离：同一检查单号在不同批次互不可见。
type Engine struct {
	mu        sync.Mutex
	tasks     map[string]*TaskState
	order     []string
	audits    []model.AuditEntry
	unhandled []model.TaskEvent
	seen      map[string]bool
	seqOwner  map[string]map[int]string
	auditSeq  int

	bus     *Bus
	index   *NSMap[string]
	monitor Monitor
	overdue OverdueProvider
}

// New 构造空引擎。
func New() *Engine {
	e := &Engine{
		tasks:    make(map[string]*TaskState),
		seen:     make(map[string]bool),
		seqOwner: map[string]map[int]string{},
		index:    NewNSMap[string](),
		monitor:  NewNoopMonitor(),
		bus:      NewBus(),
	}
	for _, topic := range KnownTopics() {
		t := topic
		_ = e.bus.Register(t, func(ev model.TaskEvent) error { return e.transition(ev, t) })
	}
	_ = e.bus.Register(TopicUnknown, e.handleUnhandled)
	return e
}

// SetMonitor 注入事件消费者（默认 Noop，订阅者缺席不报错）。
func (e *Engine) SetMonitor(m Monitor) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if m == nil {
		m = NewNoopMonitor()
	}
	e.monitor = m
}

// SetOverdueProvider 注入口径登记中心；未注入或未绑定批次时保持旧的自然日行为。
func (e *Engine) SetOverdueProvider(p OverdueProvider) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.overdue = p
}

// LoadTask 装载一张检查单。同键同 revision 重复装载是幂等的，不产生第二份实例。
func (e *Engine) LoadTask(t model.InspectionTask) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	key := t.Key()
	if st, ok := e.tasks[key]; ok {
		if st.Task.Revision == t.Revision {
			return nil
		}
		return fmt.Errorf("检查单 %s 已存在 revision %d，拒绝用 revision %d 覆盖", key, st.Task.Revision, t.Revision)
	}
	e.tasks[key] = &TaskState{Task: t, State: model.StateIssued}
	e.order = append(e.order, key)
	e.index.Add(t.BatchNo, t.TaskID, key)
	return nil
}

// Apply 推进一个事件。
//
// 事件级幂等键命中的重复投递直接忽略：不二次推进状态，也不产生第二条审计条目。
// 非法跃迁拒绝并记审计，状态保持原样。
func (e *Engine) Apply(ev model.TaskEvent) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.applyLocked(ev)
}

// applyLocked 是 Apply 的无锁版本，供引擎内部调用。
func (e *Engine) applyLocked(ev model.TaskEvent) error {
	if ev.IdempotencyKey != "" && e.seen[ev.IdempotencyKey] {
		return ErrDuplicateEvent
	}
	return e.bus.Dispatch(ev)
}

// handleUnhandled 把不可处理事件放进队列并写审计，返回繁式错误。
func (e *Engine) handleUnhandled(ev model.TaskEvent) error {
	e.unhandled = append(e.unhandled, ev)
	e.appendAudit(ev, "事件不可处理", model.State(""), model.State(""),
		fmt.Sprintf("topic %q 不在受支持的检查单事件集合内，已入「不可处理事件」队列", ev.Topic))
	return fmt.Errorf("未知事件 topic %q，已入不可处理事件队列", ev.Topic)
}

// transition 执行一次受支持的 topic 跃迁。
func (e *Engine) transition(ev model.TaskEvent, topic string) error {
	key := ev.BatchNo + "|" + ev.TaskID
	st, ok := e.tasks[key]
	if !ok {
		e.unhandled = append(e.unhandled, ev)
		e.appendAudit(ev, "事件不可处理", model.State(""), model.State(""), "本批次无此单")
		return &ErrTaskNotFound{BatchNo: ev.BatchNo, TaskID: ev.TaskID}
	}
	target := topicTargets[topic]
	if !model.CanTransition(st.State, target) {
		reason := fmt.Sprintf("%s 事件被拒：当前状态 %s 不允许跃迁到 %s", topicLabel(topic), st.State, target)
		st.RejectReason = reason
		e.appendAudit(ev, "非法跃迁被拒", st.State, target, reason)
		return &model.IllegalTransitionError{From: st.State, To: target, Topic: topic}
	}

	// 时序冲突在后置检查：合法跃迁才做冲突判定，既有非法时序语义不变。
	if conflict := e.detectConflict(ev, st, key); conflict != model.ConflictNone {
		ev.ConflictType = conflict
		e.unhandled = append(e.unhandled, ev)
		e.appendAudit(ev, "时序冲突拒绝", st.State, st.State,
			fmt.Sprintf("事件 %s 命中时序冲突 %s，已入不可处理事件队列，状态保持 %s", ev.EventID, conflict, st.State))
		return &ConflictError{ConflictType: conflict, BatchNo: ev.BatchNo,
			TaskID: ev.TaskID, EventID: ev.EventID, Seq: ev.Seq}
	}

	from := st.State
	st.State = target
	if ev.Seq > st.Seq {
		st.Seq = ev.Seq
	}
	if ev.Seq > 0 {
		if e.seqOwner[key] == nil {
			e.seqOwner[key] = map[int]string{}
		}
		e.seqOwner[key][ev.Seq] = ev.IdempotencyKey
	}
	if ev.OccurredAt.After(st.LastEventAt) {
		st.LastEventAt = ev.OccurredAt
	}
	if topic == TopicReport {
		st.ReportCount++
	}
	if ev.IdempotencyKey != "" {
		e.seen[ev.IdempotencyKey] = true
	}
	e.appendAudit(ev, "状态推进", from, target, fmt.Sprintf("%s 事件推进状态 %s → %s", topicLabel(topic), from, target))
	e.notify(ev)
	return nil
}

// detectConflict 检测三种时序冲突之一。
func (e *Engine) detectConflict(ev model.TaskEvent, st *TaskState, key string) model.TimeConflictType {
	if st.Seq > 0 {
		if ev.Seq < st.Seq {
			return model.ConflictSeqRegression
		}
		if ev.Seq == st.Seq {
			owner, tracked := e.seqOwner[key][ev.Seq]
			if !tracked || owner != ev.IdempotencyKey {
				return model.ConflictSeqDuplicate
			}
		}
	}
	if !st.LastEventAt.IsZero() && ev.OccurredAt.Before(st.LastEventAt) {
		return model.ConflictTimeInversion
	}
	return model.ConflictNone
}

// notify 把成功推进的事件推给所有监视器（Noop 默认不报错）。
func (e *Engine) notify(ev model.TaskEvent) {
	_ = e.monitor.Notify(ev)
}

// DeriveOverdue 按 now > deadline 派生逾期事件，并推进状态。
//
// 到期是派生态，不靠人工记：已关闭的单不翻转，已是逾期的单不重复产事件。
func (e *Engine) DeriveOverdue(now time.Time) []model.TaskEvent {
	e.mu.Lock()
	defer e.mu.Unlock()

	var produced []model.TaskEvent
	for _, key := range e.order {
		st := e.tasks[key]
		if st.Task.Deadline.IsZero() || !now.After(st.Task.Deadline) {
			continue
		}
		if st.State == model.StateClosed || st.State == model.StateOverdue {
			continue
		}
		ev := model.TaskEvent{
			BatchNo:    st.Task.BatchNo,
			TaskID:     st.Task.TaskID,
			Seq:        st.Seq + 1,
			Topic:      TopicOverdue,
			OccurredAt: now,
			Actor:      model.Actor{OperatorID: "system", OperatorName: "到期扫描", Role: "系统"},
			Revision:   st.Task.Revision,
			Payload: map[string]string{
				"deadline":   st.Task.Deadline.Format(time.RFC3339),
				"overdue_by": now.Sub(st.Task.Deadline).String(),
			},
		}
		ev.IdempotencyKey = model.EventIdempotencyKey(ev)
		if err := e.applyLocked(ev); err != nil {
			continue
		}
		st.OverdueDays = e.overdueDaysLocked(st, now)
		produced = append(produced, ev)
	}
	return produced
}

// overdueDaysLocked 优先委托口径登记中心；未注入或未绑定时保持旧的自然日行为。
func (e *Engine) overdueDaysLocked(st *TaskState, now time.Time) int {
	if e.overdue != nil {
		if days, err := e.overdue.OverdueDays(st.Task.BatchNo, st.Task.Deadline, now); err == nil {
			return days
		}
	}
	return overdueDays(st.Task.Deadline, now)
}

// overdueDays 计算逾期天数：按自然日跨天计（截止日 00:00 到判定日 00:00 的天数）。
//
// 口径说明（spec.md G5）：与院内台账一致——截止日当天不算逾期，
// 跨过一个自然日记 1 天，因此「昨天 18:00 到期、今天 09:00 才发现」记 1 天，
// 而不是按时长折算出的 0 天。
func overdueDays(deadline, now time.Time) int {
	dl := deadline.In(cnLocation)
	nl := now.In(cnLocation)
	d := time.Date(nl.Year(), nl.Month(), nl.Day(), 0, 0, 0, 0, cnLocation).
		Sub(time.Date(dl.Year(), dl.Month(), dl.Day(), 0, 0, 0, 0, cnLocation))
	if d <= 0 {
		return 0
	}
	return int(d.Hours() / 24)
}

// cnLocation 是院内业务时间的统一时区。
var cnLocation = time.FixedZone("CST", 8*3600)

// appendAudit 追加一条审计条目。审计链只增不改。
func (e *Engine) appendAudit(ev model.TaskEvent, action string, from, to model.State, detail string) {
	e.auditSeq++
	e.audits = append(e.audits, model.AuditEntry{
		AuditID:        fmt.Sprintf("A%06d", e.auditSeq),
		BatchNo:        ev.BatchNo,
		TaskID:         ev.TaskID,
		OccurredAt:     ev.OccurredAt,
		Actor:          ev.Actor,
		Action:         action,
		From:           from,
		To:             to,
		Detail:         detail,
		IdempotencyKey: ev.IdempotencyKey,
	})
	if ev.ConflictType != "" {
		e.audits[len(e.audits)-1].ErrorCode = string(ev.ConflictType)
	}
	if key := ev.BatchNo + "|" + ev.TaskID; key != "|" {
		if st, ok := e.tasks[key]; ok {
			st.AuditCount++
		}
	}
}

// AppendAudit 追加一条外部观测到的审计条目（如依据校验不通过）。
//
// 审计链只增不改：只提供追加路径，不提供 update / delete。
func (e *Engine) AppendAudit(a model.AuditEntry) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.auditSeq++
	a.AuditID = fmt.Sprintf("A%06d", e.auditSeq)
	e.audits = append(e.audits, a)
}

// TaskStates 返回全部检查单当前状态（按检查单号排序）。
func (e *Engine) TaskStates() []TaskState {
	e.mu.Lock()
	defer e.mu.Unlock()

	out := make([]TaskState, 0, len(e.tasks))
	for _, key := range e.order {
		out = append(out, *e.tasks[key])
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Task.TaskID < out[j].Task.TaskID })
	return out
}

// Task 按复合键取检查单状态；批次内取不到即返回显式错误，不跨批次兜底。
func (e *Engine) Task(batchNo, taskID string) (TaskState, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	st, ok := e.tasks[batchNo+"|"+taskID]
	if !ok {
		return TaskState{}, &ErrTaskNotFound{BatchNo: batchNo, TaskID: taskID}
	}
	return *st, nil
}

// Audits 返回审计链（只增不改，按发生时间升序；同一时刻保持写入顺序）。
func (e *Engine) Audits() []model.AuditEntry {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]model.AuditEntry, len(e.audits))
	copy(out, e.audits)
	sort.SliceStable(out, func(i, j int) bool { return out[i].OccurredAt.Before(out[j].OccurredAt) })
	return out
}

// Unhandled 返回「不可处理事件」队列。
func (e *Engine) Unhandled() []model.TaskEvent {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]model.TaskEvent, len(e.unhandled))
	copy(out, e.unhandled)
	return out
}

// NamespaceIndex 返回批次命名空间索引的只读视图（供诊断与一致性核对）。
func (e *Engine) NamespaceIndex() *NSMap[string] { return e.index }
