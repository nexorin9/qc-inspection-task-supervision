package engine

import (
	"fmt"
	"sort"
	"testing"
	"time"

	"qc-inspection-task-supervision/internal/model"
)

// 性能基准输入由脚本按固定种子生成，只用于鲁棒性与耗时，不用于声称准确率。
const (
	perfBatchNo       = "性能批次"
	perfSingleTasks   = 60
	perfCrossBatches  = 8
	perfCrossPerBatch = 60
)

type perfTask struct {
	Task   model.InspectionTask
	Events []model.TaskEvent
	Want   model.State
}

// buildPerfTasks 造一批事件序列：终态期望由脚本确定（关闭 / 逾期 / 撤回）。
func buildPerfTasks(batchNo string, count int) []perfTask {
	base := time.Date(2026, 11, 16, 9, 0, 0, 0, cnLocation)
	out := make([]perfTask, 0, count)
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("ZD-PERF-%03d", i)
		deadline := base.AddDate(0, 0, 9)
		t := model.InspectionTask{BatchNo: batchNo, TaskID: id, Deadline: deadline,
			Revision: 1, DeptCode: fmt.Sprintf("DEPT-%02d", i%6), CatalogVersion: "CS2024.1"}
		var events []model.TaskEvent
		mk := func(seq int, topic string, at time.Time, payload map[string]string) model.TaskEvent {
			ev := model.TaskEvent{EventID: fmt.Sprintf("%s-%d", id, seq), BatchNo: batchNo,
				TaskID: id, Seq: seq, Topic: topic, OccurredAt: at, Revision: 1,
				Actor:   model.Actor{OperatorID: "E9000", OperatorName: "督查专员", Role: "质控科"},
				Payload: payload}
			ev.IdempotencyKey = model.EventIdempotencyKey(ev)
			return ev
		}
		events = append(events, mk(1, TopicDispatch, base, map[string]string{"dept_code": t.DeptCode}))
		var want model.State
		switch i % 3 {
		case 0:
			events = append(events,
				mk(2, TopicReport, base.Add(1*time.Hour), map[string]string{"check_item_code": "CS18-01-1"}),
				mk(3, TopicReview, base.Add(2*time.Hour), map[string]string{}),
				mk(4, TopicClose, base.Add(3*time.Hour), map[string]string{}))
			want = model.StateClosed
		case 1:
			// 到期事件由 DeriveOverdue 在扫描时派生。
			want = model.StateOverdue
		case 2:
			events = append(events, mk(2, TopicWithdraw, base.Add(1*time.Hour), map[string]string{"reason": "改期"}))
			want = model.StateWithdrawn
		}
		out = append(out, perfTask{Task: t, Events: events, Want: want})
	}
	return out
}

func replayPerf(tasks []perfTask, e *Engine, now time.Time) ([]time.Duration, int) {
	latencies := make([]time.Duration, 0, len(tasks))
	for _, pt := range tasks {
		start := time.Now()
		if err := e.LoadTask(pt.Task); err != nil {
			panic(err)
		}
		for _, ev := range pt.Events {
			if err := e.Apply(ev); err != nil {
				panic(err)
			}
		}
		latencies = append(latencies, time.Since(start))
	}
	// 到期派生按批扫描一次，与常驻调度器行为一致。
	e.DeriveOverdue(now)
	consistent := 0
	for _, pt := range tasks {
		st, err := e.Task(pt.Task.BatchNo, pt.Task.TaskID)
		if err == nil && st.State == pt.Want {
			consistent++
		}
	}
	return latencies, consistent
}

func percentile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(float64(len(sorted)-1) * p)
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

func stats(latencies []time.Duration) (p50, p95, max time.Duration) {
	sorted := append([]time.Duration{}, latencies...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	return percentile(sorted, 0.50), percentile(sorted, 0.95), percentile(sorted, 1.0)
}

// TestPerfSnapshot 真实跑一次单批 60 张与跨 8 批 480 张，输出 p50/p95/max 与终态一致率。
func TestPerfSnapshot(t *testing.T) {
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, cnLocation)

	single := buildPerfTasks(perfBatchNo, perfSingleTasks)
	singleEngine := New()
	singleLatency, singleOK := replayPerf(single, singleEngine, now)

	var cross []perfTask
	for b := 0; b < perfCrossBatches; b++ {
		cross = append(cross, buildPerfTasks(fmt.Sprintf("性能批次-%d", b), perfCrossPerBatch)...)
	}
	crossEngine := New()
	totalStart := time.Now()
	crossLatency, crossOK := replayPerf(cross, crossEngine, now)
	crossTotal := time.Since(totalStart)

	s50, s95, sMax := stats(singleLatency)
	c50, c95, cMax := stats(crossLatency)

	// 幂等重放开销：同一事件重投 100 次，只产生 1 次状态推进。
	idemEngine := New()
	pt := cross[0]
	_ = idemEngine.LoadTask(pt.Task)
	before := countAdvanced(idemEngine)
	idempotentStart := time.Now()
	for i := 0; i < 100; i++ {
		_ = idemEngine.Apply(pt.Events[0])
	}
	idemElapsed := time.Since(idempotentStart)
	after := countAdvanced(idemEngine)
	if after-before != 1 {
		t.Fatalf("幂等重放 100 次应只产 1 份结果，实际 %d", after-before)
	}

	// 终态一致率：抽样 120 条（跨 8 批中前 120 条），期望终态由事件脚本确定。
	sampleSize := 120
	sampleOK := 0
	for _, pt := range cross[:sampleSize] {
		st, err := crossEngine.Task(pt.Task.BatchNo, pt.Task.TaskID)
		if err == nil && st.State == pt.Want {
			sampleOK++
		}
	}
	rate := float64(sampleOK) / float64(sampleSize)

	t.Logf("PERF_SNAPSHOT single_tasks=%d single_p50=%s single_p95=%s single_max=%s single_consistency=%d/%d",
		len(single), s50, s95, sMax, singleOK, len(single))
	t.Logf("PERF_SNAPSHOT cross_tasks=%d cross_p50=%s cross_p95=%s cross_max=%s cross_total=%s cross_consistency=%d/%d sample=%d sample_rate=%.4f",
		len(cross), c50, c95, cMax, crossTotal, crossOK, len(cross), sampleSize, rate)
	t.Logf("PERF_SNAPSHOT idempotent_replays=100 advanced=%d elapsed=%s", after-before, idemElapsed)
}

func countAdvanced(e *Engine) int {
	n := 0
	for _, a := range e.Audits() {
		if a.Action == "状态推进" {
			n++
		}
	}
	return n
}

func BenchmarkReplaySingleBatch60(b *testing.B) {
	tasks := buildPerfTasks(perfBatchNo, perfSingleTasks)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		replayPerf(tasks, New(), time.Date(2026, 11, 26, 9, 0, 0, 0, cnLocation))
	}
}

func BenchmarkReplayCrossBatch480(b *testing.B) {
	var tasks []perfTask
	for k := 0; k < perfCrossBatches; k++ {
		tasks = append(tasks, buildPerfTasks(fmt.Sprintf("性能批次-%d", k), perfCrossPerBatch)...)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		replayPerf(tasks, New(), time.Date(2026, 11, 26, 9, 0, 0, 0, cnLocation))
	}
}
