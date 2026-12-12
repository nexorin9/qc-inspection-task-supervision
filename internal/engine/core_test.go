package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"qc-inspection-task-supervision/internal/model"
)

// ---------- NSMap ----------

func TestNSMapIsolationAndMiss(t *testing.T) {
	m := NewNSMap[string]()
	m.Add("批次甲", "ZD-01", "甲值")
	m.Add("批次乙", "ZD-01", "乙值")
	a, err := m.Get("批次甲", "ZD-01")
	if err != nil || a != "甲值" {
		t.Fatalf("批次甲取值失败：%s / %v", a, err)
	}
	b, err := m.Get("批次乙", "ZD-01")
	if err != nil || b != "乙值" {
		t.Fatalf("批次乙取值失败：%s / %v", b, err)
	}
	_, err = m.Get("批次丙", "ZD-01")
	var nf *ErrTaskNotFound
	if !errors.As(err, &nf) {
		t.Fatalf("未命中应返回 ErrTaskNotFound，实际 %v", err)
	}
	if got := m.Len("批次甲"); got != 1 {
		t.Fatalf("批次甲对象数期望 1，实际 %d", got)
	}
}

// ---------- Monitor ----------

func TestMonitorBroadcastStableAndFailureIsolated(t *testing.T) {
	var order []string
	mk := func(name string, fail bool) Monitor {
		return MonitorFunc(func(model.TaskEvent) error {
			order = append(order, name)
			if fail {
				return errors.New("boom")
			}
			return nil
		})
	}
	multi := NewMultiMonitor(
		mk("窗口列表", false),
		mk("到期清单", true),
		MonitorFunc(func(model.TaskEvent) error { panic("消费者崩溃") }),
		mk("催办草稿", false),
		mk("审计链", false),
		mk("指标", false),
	)
	ev := model.TaskEvent{BatchNo: "批次甲", TaskID: "ZD-01", Topic: TopicReport}
	if err := multi.Notify(ev); err != nil {
		t.Fatalf("单消费者失败不应影响事件推进：%v", err)
	}
	want := []string{"窗口列表", "到期清单", "催办草稿", "审计链", "指标"}
	if !reflect.DeepEqual(order, want) {
		t.Fatalf("消费者顺序不稳定：%+v", order)
	}
	if multi.Failures() != 2 {
		t.Fatalf("应记录 2 个失败（错误 + panic），实际 %d", multi.Failures())
	}
	if len(multi.Errors()) != 2 {
		t.Fatal("失败条目应可读取并计入指标")
	}

	// Noop 不报错。
	if err := NewNoopMonitor().Notify(ev); err != nil {
		t.Fatalf("NoopMonitor 不应报错：%v", err)
	}
}

// ---------- Bus ----------

func TestBusDispatchAndUnhandled(t *testing.T) {
	b := NewBus()
	got := ""
	for _, topic := range KnownTopics() {
		tp := topic
		if err := b.Register(tp, func(ev model.TaskEvent) error {
			got = tp
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.Dispatch(model.TaskEvent{Topic: TopicReport}); err != nil || got != TopicReport {
		t.Fatalf("分派失败：%v / %s", err, got)
	}
	unknown := model.TaskEvent{EventID: "E-UNKNOWN", Topic: "/inspection/unknown"}
	if err := b.Dispatch(unknown); !errors.Is(err, ErrUnhandledTopic) {
		t.Fatalf("未知 topic 应返回 ErrUnhandledTopic，实际 %v", err)
	}
	if len(b.Unhandled()) != 1 || b.Unhandled()[0].EventID != "E-UNKNOWN" {
		t.Fatal("未知事件应进入不可处理队列且可查")
	}
}

// ---------- Assemble ----------

func testSpec() TaskSpec {
	return TaskSpec{
		BatchNo: "批次甲", TaskID: "ZD-A", CatalogVersion: "CS2024.1", DeptCode: "DEPT-A",
		Revision: 1, Deadline: time.Date(2026, 11, 25, 18, 0, 0, 0, cnLocation),
		CheckItems: []model.CheckItem{{Code: "CS18-01-1", Name: "首诊记录"}},
	}
}

func strictAssembler() *Assembler {
	return NewAssembler(NewCatalogSet("CS2021.1", "CS2024.1"), NewDeptSet("DEPT-A"))
}

func TestAssembleNormalAndFailures(t *testing.T) {
	a := strictAssembler()
	task, err := a.Assemble(testSpec())
	if err != nil || task.TaskID != "ZD-A" || task.EvidenceMode != model.EvidenceReport {
		t.Fatalf("正常装配失败：%+v / %v", task, err)
	}

	missing := testSpec()
	missing.Deadline = time.Time{}
	_, err = a.Assemble(missing)
	if SpecErrorCode(err) != SpecCodeMissingField {
		t.Fatalf("缺时效应报 SPEC_MISSING_FIELD，实际 %v", err)
	}

	absent := testSpec()
	absent.CatalogVersion = "NOT-REGISTERED"
	_, err = a.Assemble(absent)
	if SpecErrorCode(err) != SpecCodeCatalogAbsent {
		t.Fatalf("口径未登记应报 CATALOG_NOT_REGISTERED，实际 %v", err)
	}

	dept := testSpec()
	dept.DeptCode = "DEPT-UNKNOWN"
	_, err = a.Assemble(dept)
	if SpecErrorCode(err) != SpecCodeDeptAbsent {
		t.Fatalf("科室字典缺失应报 DEPT_NOT_FOUND，实际 %v", err)
	}
}

func TestAssembleIdempotentAndNewRevision(t *testing.T) {
	a := strictAssembler()
	e := New()
	spec := testSpec()
	first, err := a.AssembleAndLoad(e, spec)
	if err != nil {
		t.Fatal(err)
	}
	again, err := a.AssembleAndLoad(e, spec)
	if err != nil || again.TaskID != first.TaskID {
		t.Fatalf("同规格重复装配应返回既有实例：%v", err)
	}
	if len(e.TaskStates()) != 1 {
		t.Fatalf("同规格重复装配不得产生第二份实例，实际 %d", len(e.TaskStates()))
	}
	spec.Revision = 2
	if _, err := a.AssembleAndLoad(e, spec); err == nil {
		t.Fatal("同键不同 revision 不应覆盖既有实例，应显式拒绝")
	}
}

func TestDefaultAssemblerUsesRealCatalogVersion(t *testing.T) {
	a := DefaultAssembler()
	if a.Catalog == nil || !a.Catalog.HasVersion("CS2024.1") {
		t.Fatal("默认装配器应登记真实条款库版本")
	}
	spec := testSpec()
	if _, err := a.Assemble(spec); err != nil {
		t.Fatalf("默认装配器应能装配：%v", err)
	}
}

// ---------- Evidence ----------

func TestSelectEvidenceDeterministic(t *testing.T) {
	reasons := map[model.EvidenceMode]string{
		model.EvidenceOnSite: "现场核查记录未提交",
		model.EvidenceLedger: "台账文件不可读",
		model.EvidenceReport: "回报文件缺失",
		model.EvidenceSystem: "系统取数适配器未启用",
	}
	// 默认方式可用。
	got, attempts, ok := SelectEvidence(model.EvidenceOnSite,
		EvidenceAvailability{OnSite: true}, reasons)
	if !ok || got != model.EvidenceOnSite || attempts[0].Mode != model.EvidenceOnSite {
		t.Fatalf("默认方式应优先胜出：%s / %v", got, ok)
	}
	// 默认不可用、次选可用，尝试序确定。
	got, attempts, ok = SelectEvidence(model.EvidenceOnSite,
		EvidenceAvailability{Ledger: true}, reasons)
	if !ok || got != model.EvidenceLedger {
		t.Fatalf("应回落到次选台账抽查：%s / %v", got, ok)
	}
	wantFirst := model.EvidenceOnSite
	if attempts[0].Mode != wantFirst {
		t.Fatalf("尝试轨迹首项应为默认方式，实际 %s", attempts[0].Mode)
	}
	// 全部不可用：显式标记，不兜底。
	got, attempts, ok = SelectEvidence(model.EvidenceOnSite, EvidenceAvailability{}, reasons)
	if ok || got != "" || len(attempts) != len(model.AllEvidenceModes()) {
		t.Fatalf("全不可用应返回不可取证且轨迹含全部候选：%s / %d", got, len(attempts))
	}
	if detail := UnavailableDetail(attempts); detail[:len(EvidenceUnavailable)] != EvidenceUnavailable {
		t.Fatalf("不可取证状态应显式标记：%s", detail)
	}
}

// ---------- Derive ----------

func TestDeriveSixBlockers(t *testing.T) {
	cases := []struct {
		state   model.State
		blocker Blocker
		owner   string
	}{
		{model.StateIssued, BlockerUnassigned, "质控科"},
		{model.StateDispatched, BlockerAwaitReport, "责任科室"},
		{model.StateExecuting, BlockerAwaitReview, "责任科室"},
		{model.StatePendingReview, BlockerAwaitWriteback, "质控科"},
		{model.StateOverdue, BlockerOverdueUnhandled, "质控科"},
		{model.StateClosed, BlockerClosed, "无"},
	}
	for _, tc := range cases {
		st := TaskState{Task: model.InspectionTask{TaskID: "ZD-D", BatchNo: "批次甲"}, State: tc.state}
		d := Derive(st)
		if d.Blocker != tc.blocker || d.Owner != tc.owner {
			t.Fatalf("状态 %s 期望 %s/%s，实际 %s/%s", tc.state, tc.blocker, tc.owner, d.Blocker, d.Owner)
		}
		if again := Derive(st); !reflect.DeepEqual(d, again) {
			t.Fatalf("同一输入派生结果应逐字段相等：%+v vs %+v", d, again)
		}
	}
}

// ---------- Conflict ----------

func conflictEvent(batch, id, topic string, seq int, at time.Time) model.TaskEvent {
	ev := model.TaskEvent{
		EventID: fmt.Sprintf("%s-%d-%d", id, seq, at.Unix()), BatchNo: batch, TaskID: id,
		Seq: seq, Topic: topic, OccurredAt: at, Revision: 1,
		Actor:   model.Actor{OperatorID: "E1024", OperatorName: "督查专员", Role: "质控科"},
		Payload: map[string]string{"check_item_code": "CS18-01-1"},
	}
	ev.IdempotencyKey = model.EventIdempotencyKey(ev)
	return ev
}

func TestThreeConflictTypesKeptInUnhandled(t *testing.T) {
	base := time.Date(2026, 11, 16, 9, 0, 0, 0, cnLocation)
	cases := []struct {
		name string
		evs  []model.TaskEvent
		want model.TimeConflictType
	}{
		{
			name: "seq 回退",
			evs: []model.TaskEvent{
				conflictEvent("批次甲", "ZD-C1", TopicDispatch, 5, base),
				conflictEvent("批次甲", "ZD-C1", TopicReport, 3, base.Add(time.Hour)),
			},
			want: model.ConflictSeqRegression,
		},
		{
			name: "时间倒置",
			evs: []model.TaskEvent{
				conflictEvent("批次甲", "ZD-C2", TopicDispatch, 1, base.Add(2*time.Hour)),
				conflictEvent("批次甲", "ZD-C2", TopicReport, 2, base),
			},
			want: model.ConflictTimeInversion,
		},
		{
			name: "seq 重复",
			evs: []model.TaskEvent{
				conflictEvent("批次甲", "ZD-C3", TopicDispatch, 1, base),
				conflictEvent("批次甲", "ZD-C3", TopicReport, 1, base.Add(time.Hour)),
			},
			want: model.ConflictSeqDuplicate,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := New()
			id := tc.evs[0].TaskID
			if err := e.LoadTask(newTask("批次甲", id, base.AddDate(0, 0, 9))); err != nil {
				t.Fatal(err)
			}
			if err := e.Apply(tc.evs[0]); err != nil {
				t.Fatalf("首个事件应被接受：%v", err)
			}
			err := e.Apply(tc.evs[1])
			var ce *ConflictError
			if !errors.As(err, &ce) || ce.ConflictType != tc.want {
				t.Fatalf("期望冲突类型 %s，实际 %v", tc.want, err)
			}
			unhandled := e.Unhandled()
			if len(unhandled) != 1 || unhandled[0].ConflictType != tc.want {
				t.Fatalf("冲突事件应带类型留在 Unhandled 队列且可查：%+v", unhandled)
			}
			st, _ := e.Task("批次甲", id)
			if st.State != model.StateDispatched {
				t.Fatalf("冲突事件不得推进状态，实际 %s", st.State)
			}
		})
	}
}

// ---------- Policy provider ----------

type fakeOverdue struct{ days int }

func (f *fakeOverdue) OverdueDays(string, time.Time, time.Time) (int, error) { return f.days, nil }

func TestOverdueUsesInjectedProvider(t *testing.T) {
	e := New()
	e.SetOverdueProvider(&fakeOverdue{days: 7})
	deadline := time.Date(2026, 11, 20, 18, 0, 0, 0, cnLocation)
	if err := e.LoadTask(newTask("口径批次", "ZD-P", deadline)); err != nil {
		t.Fatal(err)
	}
	if len(e.DeriveOverdue(deadline.Add(24*time.Hour))) != 1 {
		t.Fatal("应派生 1 条到期事件")
	}
	st, _ := e.Task("口径批次", "ZD-P")
	if st.OverdueDays != 7 {
		t.Fatalf("到期天数应委托口径提供者，期望 7，实际 %d", st.OverdueDays)
	}
}

// ---------- Replay ----------

func TestReplayIntegrityIssuesHaveLineAndEventID(t *testing.T) {
	base := time.Date(2026, 11, 16, 9, 0, 0, 0, cnLocation)
	mk := func(id, topic string, seq int, at time.Time) model.TaskEvent {
		ev := model.TaskEvent{EventID: id, BatchNo: "批次甲", TaskID: "ZD-R", Seq: seq,
			Topic: topic, OccurredAt: at, Revision: 1,
			Actor: model.Actor{OperatorName: "督查专员"}}
		ev.IdempotencyKey = model.EventIdempotencyKey(ev)
		return ev
	}
	e1 := mk("E1", TopicDispatch, 1, base)
	e2 := mk("E2", TopicReport, 3, base.Add(time.Hour))             // seq 跳号
	e2.IdempotencyKey = e1.IdempotencyKey                           // 幂等键重复
	e3 := mk("E3", TopicReview, 4, base)                            // 时间倒置
	e4 := mk("E4", "/inspection/unknown", 5, base.Add(5*time.Hour)) // topic 非法
	entries := []LogEntry{{Line: 1, Event: e1}, {Line: 2, Event: e2},
		{Line: 3, Event: e3}, {Line: 4, Event: e4}}

	issues := ValidateLog(entries)
	byCode := map[string]IntegrityIssue{}
	for _, i := range issues {
		byCode[i.Code] = i
	}
	for _, code := range []string{IssueSeqNotContinuous, IssueTimeInversion, IssueDuplicateIdemKey, IssueInvalidTopic} {
		i, ok := byCode[code]
		if !ok {
			t.Fatalf("缺少完整性问题 %s：%+v", code, issues)
		}
		if i.Line == 0 || i.EventID == "" {
			t.Fatalf("问题 %s 应带行号与事件 id：%+v", code, i)
		}
	}
	if byCode[IssueSeqNotContinuous].Line != 2 || byCode[IssueSeqNotContinuous].EventID != "E2" {
		t.Fatalf("seq 跳号应指出第 2 行 E2：%+v", byCode[IssueSeqNotContinuous])
	}
}

func TestReplayUsesSameEnginePath(t *testing.T) {
	base := time.Date(2026, 11, 16, 9, 0, 0, 0, cnLocation)
	e := New()
	if err := e.LoadTask(newTask("批次甲", "ZD-OK", base.AddDate(0, 0, 9))); err != nil {
		t.Fatal(err)
	}
	ev := conflictEvent("批次甲", "ZD-OK", TopicDispatch, 1, base)
	entries := []LogEntry{{Line: 1, Event: ev}}
	states, issues := Replay(e, entries)
	if len(issues) != 0 {
		t.Fatalf("完整日志不应有问题：%+v", issues)
	}
	if len(states) != 1 || states[0].State != model.StateDispatched {
		t.Fatalf("重放应得到已派发终态：%+v", states)
	}
}

func TestParseLogPreservesLineNumbers(t *testing.T) {
	base := time.Date(2026, 11, 16, 9, 0, 0, 0, cnLocation)
	ev := conflictEvent("批次甲", "ZD-L", TopicDispatch, 1, base)
	// 用 JSON 序列化保证可解析；首行留空以验证行号保留。
	b, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	data := append([]byte("\n"), b...)
	data = append(data, '\n')
	entries, err := ParseLog(data)
	if err != nil || len(entries) != 1 || entries[0].Line != 2 {
		t.Fatalf("应保留原始行号 2：%+v / %v", entries, err)
	}
}
