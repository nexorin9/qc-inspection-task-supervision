package engine

import (
	"errors"
	"testing"
	"time"

	"qc-inspection-task-supervision/internal/model"
)

func cn() *time.Location { return time.FixedZone("CST", 8*3600) }

func ts(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.ParseInLocation("2006-01-02 15:04", s, cn())
	if err != nil {
		t.Fatalf("时间解析失败：%v", err)
	}
	return v
}

func newTask(batch, id string, deadline time.Time) model.InspectionTask {
	return model.InspectionTask{
		BatchNo:  batch,
		TaskID:   id,
		Deadline: deadline,
		Revision: 1,
	}
}

func dispatch(t *testing.T, e *Engine, batch, id string, at time.Time) {
	t.Helper()
	ev := model.TaskEvent{
		BatchNo: batch, TaskID: id, Seq: 1, Topic: TopicDispatch, OccurredAt: at,
		Actor:    model.Actor{OperatorID: "E1024", OperatorName: "督查专员", Role: "质控科"},
		Revision: 1,
		Payload:  map[string]string{"dept_code": "TEST"},
	}
	ev.IdempotencyKey = model.EventIdempotencyKey(ev)
	if err := e.Apply(ev); err != nil {
		t.Fatalf("派发事件应被接受：%v", err)
	}
}

func report(t *testing.T, e *Engine, batch, id, item string, at time.Time) error {
	t.Helper()
	ev := model.TaskEvent{
		BatchNo: batch, TaskID: id, Seq: 2, Topic: TopicReport, OccurredAt: at,
		Actor:    model.Actor{OperatorName: "回报人", Role: "责任科室"},
		Revision: 1,
		Payload:  map[string]string{"check_item_code": item, "quote": "问题描述"},
	}
	ev.Fingerprint = batch + "|" + id + "|" + item + "|" + at.Format(time.RFC3339)
	ev.IdempotencyKey = model.EventIdempotencyKey(ev)
	return e.Apply(ev)
}

func TestNormalPath(t *testing.T) {
	e := New()
	if err := e.LoadTask(newTask("示例批次", "ZD-01", ts(t, "2026-11-25 18:00"))); err != nil {
		t.Fatal(err)
	}
	dispatch(t, e, "示例批次", "ZD-01", ts(t, "2026-11-16 09:00"))
	if err := report(t, e, "示例批次", "ZD-01", "CS18-01-1", ts(t, "2026-11-19 09:20")); err != nil {
		t.Fatalf("回报事件应被接受：%v", err)
	}
	st, err := e.Task("示例批次", "ZD-01")
	if err != nil {
		t.Fatal(err)
	}
	if st.State != model.StateExecuting {
		t.Fatalf("期望状态 执行中，实际 %s", st.State)
	}
	if st.ReportCount != 1 {
		t.Fatalf("期望回报条数 1，实际 %d", st.ReportCount)
	}
}

func TestIllegalTransitionRejectedAndAudited(t *testing.T) {
	e := New()
	if err := e.LoadTask(newTask("示例批次", "ZD-02", ts(t, "2026-11-25 18:00"))); err != nil {
		t.Fatal(err)
	}
	dispatch(t, e, "示例批次", "ZD-02", ts(t, "2026-11-16 09:00"))

	// 撤回后退回已派发。
	ev := model.TaskEvent{
		BatchNo: "示例批次", TaskID: "ZD-02", Seq: 2, Topic: TopicWithdraw,
		OccurredAt: ts(t, "2026-11-16 11:30"), Revision: 1,
		Payload: map[string]string{"reason": "改期"},
	}
	ev.IdempotencyKey = model.EventIdempotencyKey(ev)
	if err := e.Apply(ev); err != nil {
		t.Fatalf("撤回事件应被接受：%v", err)
	}

	// 撤回后的回报必须被拒。
	err := report(t, e, "示例批次", "ZD-02", "CS18-01-1", ts(t, "2026-11-19 14:20"))
	var ile *model.IllegalTransitionError
	if !errors.As(err, &ile) {
		t.Fatalf("撤回后回报应返回非法跃迁错误，实际 %v", err)
	}
	st, _ := e.Task("示例批次", "ZD-02")
	if st.State != model.StateWithdrawn {
		t.Fatalf("被拒事件不得改变状态，期望 已撤回，实际 %s", st.State)
	}

	var rejected int
	for _, a := range e.Audits() {
		if a.Action == "非法跃迁被拒" {
			rejected++
		}
	}
	if rejected != 1 {
		t.Fatalf("期望 1 条「非法跃迁被拒」审计，实际 %d", rejected)
	}
}

func TestDuplicateReportIsIdempotent(t *testing.T) {
	e := New()
	if err := e.LoadTask(newTask("示例批次", "ZD-03", ts(t, "2026-11-25 18:00"))); err != nil {
		t.Fatal(err)
	}
	dispatch(t, e, "示例批次", "ZD-03", ts(t, "2026-11-16 09:00"))
	at := ts(t, "2026-11-19 09:20")
	if err := report(t, e, "示例批次", "ZD-03", "CS18-01-1", at); err != nil {
		t.Fatal(err)
	}
	err := report(t, e, "示例批次", "ZD-03", "CS18-01-1", at)
	if !errors.Is(err, ErrDuplicateEvent) {
		t.Fatalf("重复回报应命中事件幂等，实际 %v", err)
	}
	st, _ := e.Task("示例批次", "ZD-03")
	if st.ReportCount != 1 {
		t.Fatalf("重复回报不得二次推进，期望回报条数 1，实际 %d", st.ReportCount)
	}
	audits := e.Audits()
	count := 0
	for _, a := range audits {
		if a.Action == "状态推进" {
			count++
		}
	}
	if count != 2 { // 派发 + 一次回报
		t.Fatalf("重复回报不得产生第二条审计，实际状态推进审计 %d 条", count)
	}
}

func TestOverdueIsDerivedAndClosedNotFlipped(t *testing.T) {
	e := New()
	deadline := ts(t, "2026-11-20 18:00")
	if err := e.LoadTask(newTask("示例批次", "ZD-04", deadline)); err != nil {
		t.Fatal(err)
	}
	dispatch(t, e, "示例批次", "ZD-04", ts(t, "2026-11-16 09:00"))

	now := ts(t, "2026-11-21 09:00")
	produced := e.DeriveOverdue(now)
	if len(produced) != 1 {
		t.Fatalf("应派生 1 条到期事件，实际 %d", len(produced))
	}
	st, _ := e.Task("示例批次", "ZD-04")
	if st.State != model.StateOverdue {
		t.Fatalf("期望状态 已逾期，实际 %s", st.State)
	}
	if st.OverdueDays != 1 {
		t.Fatalf("按自然日跨天计，期望超期 1 天，实际 %d", st.OverdueDays)
	}

	// 重复扫描不再重复产事件。
	if again := e.DeriveOverdue(now); len(again) != 0 {
		t.Fatalf("重复扫描不得重复产到期事件，实际 %d", len(again))
	}

	// 已关闭的单不再因到期翻转。
	e2 := New()
	if err := e2.LoadTask(newTask("示例批次", "ZD-05", deadline)); err != nil {
		t.Fatal(err)
	}
	dispatch(t, e2, "示例批次", "ZD-05", ts(t, "2026-11-16 09:00"))
	for _, ev := range []model.TaskEvent{
		{BatchNo: "示例批次", TaskID: "ZD-05", Seq: 2, Topic: TopicReport, OccurredAt: ts(t, "2026-11-18 09:00"), Revision: 1, Payload: map[string]string{"check_item_code": "CS18-01-1"}},
		{BatchNo: "示例批次", TaskID: "ZD-05", Seq: 3, Topic: TopicReview, OccurredAt: ts(t, "2026-11-19 09:00"), Revision: 1, Payload: map[string]string{}},
		{BatchNo: "示例批次", TaskID: "ZD-05", Seq: 4, Topic: TopicClose, OccurredAt: ts(t, "2026-11-19 10:00"), Revision: 1, Payload: map[string]string{}},
	} {
		ev.IdempotencyKey = model.EventIdempotencyKey(ev)
		if err := e2.Apply(ev); err != nil {
			t.Fatalf("事件 %s 应被接受：%v", ev.Topic, err)
		}
	}
	e2.DeriveOverdue(now)
	st2, _ := e2.Task("示例批次", "ZD-05")
	if st2.State != model.StateClosed {
		t.Fatalf("已关闭的单不得因到期翻转，期望 已关闭，实际 %s", st2.State)
	}
}

func TestCrossBatchIsolation(t *testing.T) {
	e := New()
	if err := e.LoadTask(newTask("批次甲", "ZD-06", ts(t, "2026-11-25 18:00"))); err != nil {
		t.Fatal(err)
	}
	if err := e.LoadTask(newTask("批次乙", "ZD-06", ts(t, "2026-11-25 18:00"))); err != nil {
		t.Fatal(err)
	}
	dispatch(t, e, "批次甲", "ZD-06", ts(t, "2026-11-16 09:00"))

	a, _ := e.Task("批次甲", "ZD-06")
	b, _ := e.Task("批次乙", "ZD-06")
	if a.State != model.StateDispatched {
		t.Fatalf("批次甲期望 已派发，实际 %s", a.State)
	}
	if b.State != model.StateIssued {
		t.Fatalf("同编号跨批次应互不影响，批次乙期望仍为 已下发，实际 %s", b.State)
	}

	// 批次内取不到时返回显式错误，不跨批次兜底。
	if _, err := e.Task("批次丙", "ZD-06"); err == nil {
		t.Fatal("不存在的批次应返回显式错误")
	}
}

func TestUnknownEventGoesToUnhandledQueue(t *testing.T) {
	e := New()
	if err := e.LoadTask(newTask("示例批次", "ZD-07", ts(t, "2026-11-25 18:00"))); err != nil {
		t.Fatal(err)
	}
	ev := model.TaskEvent{
		BatchNo: "示例批次", TaskID: "ZD-07", Seq: 1, Topic: "/inspection/unknown",
		OccurredAt: ts(t, "2026-11-16 09:00"), Revision: 1, Payload: map[string]string{},
	}
	ev.IdempotencyKey = model.EventIdempotencyKey(ev)
	if err := e.Apply(ev); err == nil {
		t.Fatal("未知事件应被拒绝")
	}
	if len(e.Unhandled()) != 1 {
		t.Fatalf("未知事件应入不可处理事件队列，实际 %d 条", len(e.Unhandled()))
	}
}
