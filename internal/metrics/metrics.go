// Package metrics 输出按 batch_no + dept_code 打标签的结构化指标行。
//
// 标签值一律来自权威字段，不把批次号或科室名硬编码进指标名；导出行可直接
// 算出逾期率并与导出台账中的超期天数交叉核对。
package metrics

import (
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"
)

// Record 是一个批次 × 科室的指标样本。
type Record struct {
	BatchNo          string
	DeptCode         string
	BatchDuration    time.Duration
	ReportDelayMS    int64
	TotalTasks       int
	OverdueTasks     int
	IdempotencyHits  int
	IdempotencyTotal int
	RetryCount       int
}

// Rate 返回逾期率（逾期单数 / 总单数）；无单据时返回 0。
func (r Record) OverdueRate() float64 {
	if r.TotalTasks == 0 {
		return 0
	}
	return float64(r.OverdueDays()) / float64(r.TotalTasks)
}

// OverdueDays 是导出表中的超期单数；与 OverdueRate 的分子同源，便于交叉校验。
func (r Record) OverdueDays() int { return r.OverdueTasks }

// IdempotentHitRate 返回幂等命中率。
func (r Record) IdempotentHitRate() float64 {
	if r.IdempotencyTotal == 0 {
		return 0
	}
	return float64(r.IdempotencyHits) / float64(r.IdempotencyTotal)
}

// Line 把指标输出成可直接被日志采集的结构化行。
//
// 形如：
//
//	qc_supervision_batch{batch_no="批次甲",dept_code="DEPT-A"} duration_ms=1234 report_delay_ms=560 overdue_rate=0.25 idem_hit_rate=0.10 retries=2 total_tasks=4 overdue_tasks=1
func (r Record) Line() string {
	batch := labelValue(r.BatchNo)
	dept := labelValue(r.DeptCode)
	return fmt.Sprintf(
		`qc_supervision_batch{batch_no=%q,dept_code=%q} duration_ms=%d report_delay_ms=%d overdue_rate=%.6f idem_hit_rate=%.6f retries=%d total_tasks=%d overdue_tasks=%d`,
		batch, dept, r.BatchDuration.Milliseconds(), r.ReportDelayMS,
		r.OverdueRate(), r.IdempotentHitRate(), r.RetryCount, r.TotalTasks, r.OverdueDays())
}

// labelValue 对标签值做最小转义，避免破坏结构化行的可解析性。
func labelValue(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	s = strings.ReplaceAll(s, "\n", `\n`)
	return s
}

// Collector 并发安全地收集指标样本。
type Collector struct {
	mu      sync.Mutex
	records map[string]Record
	order   []string
}

// New 构造空收集器。
func New() *Collector {
	return &Collector{records: map[string]Record{}}
}

// Add 追加/合并一条样本；同 batch_no + dept_code 合并并累加计数。
func (c *Collector) Add(r Record) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := r.BatchNo + "\x00" + r.DeptCode
	if old, ok := c.records[key]; ok {
		old.BatchDuration += r.BatchDuration
		old.ReportDelayMS += r.ReportDelayMS
		old.TotalTasks += r.TotalTasks
		old.OverdueTasks += r.OverdueTasks
		old.IdempotencyHits += r.IdempotencyHits
		old.IdempotencyTotal += r.IdempotencyTotal
		old.RetryCount += r.RetryCount
		c.records[key] = old
		return
	}
	c.records[key] = r
	c.order = append(c.order, key)
}

// Records 返回全部样本（按 batch_no、dept_code 稳定排序）。
func (c *Collector) Records() []Record {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]Record, 0, len(c.records))
	for _, key := range c.order {
		out = append(out, c.records[key])
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].BatchNo == out[j].BatchNo {
			return out[i].DeptCode < out[j].DeptCode
		}
		return out[i].BatchNo < out[j].BatchNo
	})
	return out
}

// Lines 输出全部结构化指标行。
func (c *Collector) Lines() []string {
	records := c.Records()
	out := make([]string, 0, len(records))
	for _, r := range records {
		out = append(out, r.Line())
	}
	return out
}

// Export 把指标行写入任意输出（日志、文件、HTTP 响应）。
func (c *Collector) Export(w io.Writer) error {
	for _, line := range c.Lines() {
		if _, err := io.WriteString(w, line+"\n"); err != nil {
			return err
		}
	}
	return nil
}

// CrossCheckOverdueRate 校验指标逾期率与导出行中的超期单数一致。
//
// exportedOverdueRows 是导出表中 OverdueDays > 0 的行数，exportedTotalRows 是导出行总数。
func CrossCheckOverdueRate(r Record, exportedOverdueRows, exportedTotalRows int) bool {
	if exportedTotalRows != r.TotalTasks || exportedOverdueRows != r.OverdueDays() {
		return false
	}
	const eps = 1e-9
	want := 0.0
	if exportedTotalRows > 0 {
		want = float64(exportedOverdueRows) / float64(exportedTotalRows)
	}
	diff := r.OverdueRate() - want
	if diff < 0 {
		diff = -diff
	}
	return diff < eps
}
