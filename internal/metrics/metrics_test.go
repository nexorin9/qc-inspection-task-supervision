package metrics

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func sample() Record {
	return Record{
		BatchNo: "批次甲", DeptCode: "急诊医学科",
		BatchDuration: 1234 * time.Millisecond, ReportDelayMS: 560,
		TotalTasks: 4, OverdueTasks: 1,
		IdempotencyHits: 2, IdempotencyTotal: 20, RetryCount: 3,
	}
}

func TestLineFormatAndLabelValues(t *testing.T) {
	line := sample().Line()
	for _, want := range []string{
		`qc_supervision_batch{`, `batch_no="批次甲"`, `dept_code="急诊医学科"`,
		"duration_ms=1234", "report_delay_ms=560", "overdue_rate=0.250000",
		"idem_hit_rate=0.100000", "retries=3", "total_tasks=4", "overdue_tasks=1",
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("指标行缺少 %q：%s", want, line)
		}
	}
	// 标签值来自字段而非常量：换一批一科室，输出应随之变化。
	other := sample()
	other.BatchNo = "批次乙"
	other.DeptCode = "病案室"
	otherLine := other.Line()
	if otherLine == line || !strings.Contains(otherLine, `batch_no="批次乙"`) ||
		!strings.Contains(otherLine, `dept_code="病案室"`) {
		t.Fatalf("标签值未取自字段：%s", otherLine)
	}
}

func TestRates(t *testing.T) {
	r := sample()
	if got := r.OverdueRate(); got != 0.25 {
		t.Fatalf("逾期率期望 0.25，实际 %v", got)
	}
	if got := r.IdempotentHitRate(); got != 0.1 {
		t.Fatalf("幂等命中率期望 0.1，实际 %v", got)
	}
	empty := Record{}
	if empty.OverdueRate() != 0 || empty.IdempotentHitRate() != 0 {
		t.Fatal("零分母应返回 0 而不是 NaN")
	}
}

func TestCrossCheckOverdueRateWithExportedRows(t *testing.T) {
	r := sample()
	// 导出表 4 行，其中 1 行超期，与指标一致。
	if !CrossCheckOverdueRate(r, 1, 4) {
		t.Fatal("逾期率与导出行数应交叉校验一致")
	}
	if CrossCheckOverdueRate(r, 2, 4) {
		t.Fatal("导出行超期数与指标不符时应校验失败")
	}
}

func TestCollectorMergeAndExport(t *testing.T) {
	c := New()
	c.Add(sample())
	more := sample()
	more.TotalTasks = 2
	more.OverdueTasks = 1
	more.IdempotencyHits = 1
	more.IdempotencyTotal = 2
	c.Add(more)
	records := c.Records()
	if len(records) != 1 {
		t.Fatalf("同标签应合并为 1 行，实际 %d", len(records))
	}
	if records[0].TotalTasks != 6 || records[0].OverdueTasks != 2 {
		t.Fatalf("合并计数错误：%+v", records[0])
	}
	var buf bytes.Buffer
	if err := c.Export(&buf); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("应导出 1 行，实际 %d", len(lines))
	}
}
