package engine

import (
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"
	"time"

	"qc-inspection-task-supervision/internal/model"
)

// 固定种子与轮数写在 reports/property-test.md，失败可重放。
const (
	propertySeed   = int64(20261121)
	propertyRounds = 2000
	propertyEvents = 6
)

// TestProperty 在固定种子的 2000 条随机事件序列上断言五个不变量。
func TestProperty(t *testing.T) {
	rng := rand.New(rand.NewSource(propertySeed))
	topics := []string{TopicDispatch, TopicReport, TopicReport, TopicReview, TopicClose, TopicWithdraw, TopicOverdue}

	for round := 0; round < propertyRounds; round++ {
		batchA := fmt.Sprintf("属性批次甲-%d", round)
		batchB := fmt.Sprintf("属性批次乙-%d", round)
		taskID := "ZD-PROP"

		e1 := New()
		e2 := New()
		deadline := time.Date(2026, 11, 20, 18, 0, 0, 0, cnLocation)
		for _, e := range []*Engine{e1, e2} {
			for _, b := range []string{batchA, batchB} {
				if err := e.LoadTask(model.InspectionTask{
					BatchNo: b, TaskID: taskID, Deadline: deadline, Revision: 1,
					DeptCode: "DEPT-PROP", CatalogVersion: "CS2024.1",
				}); err != nil {
					t.Fatalf("装载失败：%v", err)
				}
			}
		}

		base := time.Date(2026, 11, 16, 9, 0, 0, 0, cnLocation)
		events := make([]model.TaskEvent, 0, propertyEvents+2)
		seq := 0
		for i := 0; i < propertyEvents; i++ {
			seq++
			topic := topics[rng.Intn(len(topics))]
			ev := model.TaskEvent{
				EventID:    fmt.Sprintf("E-%d-%d", round, i),
				BatchNo:    batchA,
				TaskID:     taskID,
				Seq:        seq,
				Topic:      topic,
				OccurredAt: base.Add(time.Duration(i) * time.Hour),
				Actor:      model.Actor{OperatorID: "E9000", OperatorName: "督查专员", Role: "质控科"},
				Revision:   1,
				Payload:    map[string]string{"check_item_code": "CS18-01-1", "round": fmt.Sprint(round)},
			}
			ev.IdempotencyKey = model.EventIdempotencyKey(ev)
			events = append(events, ev)
			// 约 1/4 概率插入一次完全相同的重投，验证幂等只产一份结果。
			if rng.Intn(4) == 0 {
				events = append(events, ev)
			}
		}
		// 跨批次同编号：只给乙批次一条派发事件。
		batchBEvent := model.TaskEvent{
			EventID: fmt.Sprintf("E-%d-B", round), BatchNo: batchB, TaskID: taskID,
			Seq: 1, Topic: TopicDispatch, OccurredAt: base,
			Actor:    model.Actor{OperatorID: "E9000", OperatorName: "督查专员", Role: "质控科"},
			Revision: 1, Payload: map[string]string{"dept_code": "DEPT-PROP"},
		}
		batchBEvent.IdempotencyKey = model.EventIdempotencyKey(batchBEvent)
		events = append(events, batchBEvent)

		successes := 0
		prevAudits := 0
		for _, e := range []*Engine{e1, e2} {
			succeeded := 0
			for _, ev := range events {
				err := e.Apply(ev)
				if err == nil {
					succeeded++
				}
				// 不变量五（前半）：审计条数只增不减。
				if got := len(e.Audits()); got < prevAudits && e == e1 {
					t.Fatalf("审计条数减少：%d → %d", prevAudits, got)
				}
				if e == e1 {
					prevAudits = len(e.Audits())
				}
			}
			if e == e1 {
				successes = succeeded
			} else if succeeded != successes {
				t.Fatalf("不变量二：同一序列重放成功数不同（%d vs %d）", successes, succeeded)
			}
		}

		s1 := e1.TaskStates()
		s2 := e2.TaskStates()
		if !reflect.DeepEqual(s1, s2) {
			t.Fatalf("不变量二：同一事件序列重放两次终态不一致，第 %d 轮", round)
		}

		// 不变量一：终态互斥，且不存在 已关闭 → 已逾期 的跃迁。
		for _, a := range e1.Audits() {
			if a.Action == "状态推进" && a.From == model.StateClosed && a.To == model.StateOverdue {
				t.Fatalf("不变量一：出现 已关闭→已逾期 互斥跃迁，第 %d 轮", round)
			}
		}
		for _, st := range s1 {
			terminalCount := 0
			if st.State == model.StateClosed {
				terminalCount++
			}
			if st.State == model.StateOverdue {
				terminalCount++
			}
			if terminalCount > 1 {
				t.Fatalf("不变量一：终态不互斥，第 %d 轮", round)
			}
		}

		// 不变量三：成功推进次数 == 状态推进审计条数（同幂等键只产一份结果）。
		var advanced int
		for _, a := range e1.Audits() {
			if a.Action == "状态推进" {
				advanced++
			}
		}
		if advanced != successes {
			t.Fatalf("不变量三：成功 %d 次但状态推进审计 %d 条，第 %d 轮", successes, advanced, round)
		}

		// 不变量四：跨批次同编号互不影响——乙批次只收到自己那条派发事件。
		b, err := e1.Task(batchB, taskID)
		if err != nil {
			t.Fatal(err)
		}
		if b.State != model.StateDispatched || b.ReportCount != 0 {
			t.Fatalf("不变量四：乙批次被甲批次事件污染，第 %d 轮：%+v", round, b)
		}

		// 不变量五（后半）：每条审计含人员/时间/内容/前后状态四要素。
		for _, a := range e1.Audits() {
			actor := a.Actor.OperatorName
			if actor == "" {
				actor = a.Actor.OperatorID
			}
			if strings.TrimSpace(actor) == "" || a.OccurredAt.IsZero() ||
				strings.TrimSpace(a.Detail) == "" || a.From == "" || a.To == "" {
				t.Fatalf("不变量五：审计四要素不齐，第 %d 轮：%+v", round, a)
			}
		}
	}
}

// TestPropertyFixedClock 固定判定时点下逾期天数可复现。
func TestPropertyFixedClock(t *testing.T) {
	deadline := time.Date(2026, 11, 20, 18, 0, 0, 0, cnLocation)
	now := time.Date(2026, 11, 21, 9, 0, 0, 0, cnLocation)
	for i := 0; i < 100; i++ {
		e := New()
		_ = e.LoadTask(model.InspectionTask{BatchNo: "固定时钟", TaskID: "ZD-FIX", Deadline: deadline, Revision: 1})
		dispatch(t, e, "固定时钟", "ZD-FIX", deadline.AddDate(0, 0, -4))
		produced := e.DeriveOverdue(now)
		if len(produced) != 1 {
			t.Fatalf("应派生 1 条到期事件，实际 %d", len(produced))
		}
		st, _ := e.Task("固定时钟", "ZD-FIX")
		if st.OverdueDays != 1 {
			t.Fatalf("固定时钟下超期天数应恒为 1，实际 %d", st.OverdueDays)
		}
	}
}
