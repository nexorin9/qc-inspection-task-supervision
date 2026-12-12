// Package report 把判定结果落成可核对的台账文件（CSV / 后续 xlsx）。
//
// 落盘走「临时文件 + rename」：强杀进程不会留下半截台账。
// 该形状的来源与改写说明见 spec.md §10「开源对照」的「原子落盘」一行。
package report

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"qc-inspection-task-supervision/internal/model"
)

// 导出文件名。
const (
	FileVerdicts = "verdicts.csv"
	FileTasks    = "tasks.csv"
	FileAudit    = "audit.csv"
	FileDirty    = "dirty-rows.csv"
)

// utf8BOM 让 Windows 上的 Excel 直接双击打开不乱码（院内实际交付习惯）。
var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// WriteCSV 原子写一个 CSV 文件。
func WriteCSV(path string, header []string, rows [][]string) error {
	var buf bytes.Buffer
	buf.Write(utf8BOM)

	w := csv.NewWriter(&buf)
	if err := w.Write(header); err != nil {
		return fmt.Errorf("写表头失败：%w", err)
	}
	for _, row := range rows {
		if err := w.Write(row); err != nil {
			return fmt.Errorf("写数据行失败：%w", err)
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return fmt.Errorf("CSV 写入失败：%w", err)
	}
	return WriteFileAtomic(path, buf.Bytes())
}

// WriteFileAtomic 原子写文件：先写同目录临时文件，成功后 rename 覆盖目标。
//
// 强杀进程时要么是旧文件、要么是新文件，不会出现半截台账。
func WriteFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("创建目录失败：%w", err)
	}
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return fmt.Errorf("创建临时文件失败：%w", err)
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return fmt.Errorf("写临时文件失败：%w", err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return fmt.Errorf("刷新临时文件失败：%w", err)
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("关闭临时文件失败：%w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("替换目标文件失败：%w", err)
	}
	return nil
}

// VerdictHeader 是判定表（verdicts.csv）的列。
var VerdictHeader = []string{
	"批次号", "检查单号", "责任科室", "检查项编码", "检查项名称", "缺陷类型",
	"制度条款出处", "条款依据", "条款要求原文", "问题描述", "证据引用", "证据行号",
	"回报文件", "回报行号", "回报人", "回报时间", "检查单状态", "超期天数", "复核状态",
}

// VerdictRows 把结论落成判定表的数据行。
//
// 每行都带条款出处、条款依据与证据行号：专员点开任意一行都能回到制度原文与原始回报行。
func VerdictRows(findings []model.Finding, states map[string]string) [][]string {
	rows := make([][]string, 0, len(findings))
	for _, f := range findings {
		lines := make([]string, 0, len(f.EvidenceLines))
		for _, l := range f.EvidenceLines {
			lines = append(lines, strconv.Itoa(l))
		}
		rows = append(rows, []string{
			f.BatchNo,
			f.TaskID,
			f.DeptName,
			f.CheckItemCode,
			f.CheckItemName,
			f.DefectType,
			f.ClauseRef,
			f.ClauseBasis,
			f.ClauseText,
			f.Quote,
			strings.Join(f.EvidenceRefs, " / "),
			strings.Join(lines, " / "),
			f.SourceFile,
			strconv.Itoa(f.SourceLine),
			f.Reporter,
			f.OccurredAt.Format("2006-01-02 15:04"),
			states[f.BatchNo+"|"+f.TaskID],
			strconv.Itoa(f.OverdueDays),
			f.ReviewStatus,
		})
	}
	return rows
}

// TaskHeader 是检查单状态表（tasks.csv）的列。
var TaskHeader = []string{
	"批次号", "检查单号", "责任科室", "取证方式", "截止时间", "口径版本",
	"当前状态", "超期天数", "已收回报条数", "条款依据", "备注",
}

// TaskRows 把检查单当前状态落成状态表的数据行。
func TaskRows(states []TaskStateRow) [][]string {
	rows := make([][]string, 0, len(states))
	for _, s := range states {
		rows = append(rows, []string{
			s.BatchNo, s.TaskID, s.DeptName, s.EvidenceMode,
			s.Deadline.Format("2006-01-02 15:04"), s.CatalogVersion,
			s.State, strconv.Itoa(s.OverdueDays), strconv.Itoa(s.ReportCount),
			s.ClauseRefs, s.Note,
		})
	}
	return rows
}

// TaskStateRow 是状态表的一行。
type TaskStateRow struct {
	BatchNo        string
	TaskID         string
	DeptName       string
	EvidenceMode   string
	Deadline       time.Time
	CatalogVersion string
	State          string
	OverdueDays    int
	ReportCount    int
	ClauseRefs     string
	Note           string
}

// AuditHeader 是审计表（audit.csv）的列。
var AuditHeader = []string{
	"审计编号", "发生时间", "批次号", "检查单号", "操作人工号", "操作人", "角色",
	"动作", "前状态", "后状态", "详情", "幂等键", "回执号", "口径版本",
}

// AuditRows 把审计链落成数据行。审计链只增不改。
func AuditRows(entries []model.AuditEntry) [][]string {
	rows := make([][]string, 0, len(entries))
	for _, a := range entries {
		rows = append(rows, []string{
			a.AuditID,
			a.OccurredAt.Format("2006-01-02 15:04:05"),
			a.BatchNo,
			a.TaskID,
			a.Actor.OperatorID,
			a.Actor.OperatorName,
			a.Actor.Role,
			a.Action,
			string(a.From),
			string(a.To),
			a.Detail,
			a.IdempotencyKey,
			a.ReceiptID,
			a.CatalogVersion,
		})
	}
	return rows
}

// DirtyHeader 是脏行表（dirty-rows.csv）的列。
var DirtyHeader = []string{"文件", "行号", "原因", "原始内容"}

// DirtyRows 把被跳过的脏行落成数据行。
func DirtyRows(dirty []model.DirtyRow) [][]string {
	rows := make([][]string, 0, len(dirty))
	for _, d := range dirty {
		rows = append(rows, []string{d.File, strconv.Itoa(d.Line), d.Reason, d.Raw})
	}
	return rows
}
