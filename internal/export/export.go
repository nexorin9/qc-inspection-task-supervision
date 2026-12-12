// Package export 把本批督查进度落成 xlsx《本批督查进度表》。
//
// 两张工作表：
//   - 本批督查进度表：一行一张检查单，至少含批次号 / 检查单号 / 科室 / 状态 /
//     超期天数 / 条款出处 / 回执号七列；
//   - 催办话术草稿：按 batch + dept 聚合超期项，给督查专员可直接复制的催办文案。
//
// 产物用于留痕与交付，不是分析稿：固定元数据、固定排序、固定 zip 时间戳，
// 同一份输入两次导出的字节完全一致（便于对拍与哈希校验）。
package export

import (
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/xuri/excelize/v2"
)

// 工作表名与列头是交付契约，改动须同步 examples/README.md 与前端导出按钮。
const (
	SheetProgress = "本批督查进度表"
	SheetUrge     = "催办话术草稿"
)

// ProgressColumns 是进度表列头（顺序即工作表列顺序）。
var ProgressColumns = []string{
	"批次号", "检查单号", "科室", "状态", "超期天数", "条款出处", "回执号",
}

// UrgeColumns 是催办草稿列头。
var UrgeColumns = []string{
	"批次号", "科室", "超期张数", "最久超期天数", "涉及检查单", "催办话术草稿",
}

// fixedTime 是 xlsx 元数据与 zip 条目的固定时间：同一输入永远得到同一字节。
var fixedTime = time.Date(2026, 11, 21, 8, 40, 0, 0, time.UTC)

// ProgressRow 是进度表里的一张检查单。
type ProgressRow struct {
	BatchNo     string
	TaskID      string
	DeptName    string
	State       string
	OverdueDays int
	ClauseRef   string
	ReceiptID   string
}

// UrgeDraft 是按 batch + dept 聚合后的催办话术草稿。
type UrgeDraft struct {
	BatchNo         string
	DeptName        string
	TaskIDs         []string
	MaxOverdueDays  int
	TotalOverdueDay int
}

// Input 是一份导出输入。GeneratedAt 只在有值时覆盖默认固定元数据。
type Input struct {
	BatchNo        string
	CatalogVersion string
	GeneratedAt    string
	Rows           []ProgressRow
}

// AggregateUrges 按 batch + dept 聚合超期项。
//
// 只聚合 overdue > 0 的单；同一科室的多张单合成一条话术；
// 顺序按 batch、dept 字典序，科室内单号排序，保证同一输入同一输出。
func AggregateUrges(rows []ProgressRow) []UrgeDraft {
	type key struct{ batch, dept string }
	groups := map[key]*UrgeDraft{}
	for _, r := range rows {
		if r.OverdueDays <= 0 {
			continue
		}
		k := key{r.BatchNo, r.DeptName}
		g, ok := groups[k]
		if !ok {
			g = &UrgeDraft{BatchNo: r.BatchNo, DeptName: r.DeptName}
			groups[k] = g
		}
		g.TaskIDs = append(g.TaskIDs, r.TaskID)
		if r.OverdueDays > g.MaxOverdueDays {
			g.MaxOverdueDays = r.OverdueDays
		}
		g.TotalOverdueDay += r.OverdueDays
	}
	out := make([]UrgeDraft, 0, len(groups))
	for _, g := range groups {
		sort.Strings(g.TaskIDs)
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].BatchNo != out[j].BatchNo {
			return out[i].BatchNo < out[j].BatchNo
		}
		return out[i].DeptName < out[j].DeptName
	})
	return out
}

// UrgeText 生成一条可直接复制的催办话术草稿（颜色不承载含义，纯文字）。
func UrgeText(d UrgeDraft) string {
	ids := strings.Join(d.TaskIDs, "、")
	return fmt.Sprintf("【催办】%s：批次 %s 有 %d 张检查单已超期（最久 %d 天，涉及单号 %s）。请核对本科室整改进展并于今日 17:00 前回报，逾期项将记入督查台账。",
		d.DeptName, d.BatchNo, len(d.TaskIDs), d.MaxOverdueDays, ids)
}

// WriteProgressXLSX 写《本批督查进度表》到 w。
func WriteProgressXLSX(w io.Writer, in Input) error {
	f := excelize.NewFile()
	defer f.Close()

	progress := f.GetSheetName(0)
	if err := f.SetSheetName(progress, SheetProgress); err != nil {
		return err
	}
	if _, err := f.NewSheet(SheetUrge); err != nil {
		return err
	}

	created := fixedTime.Format(time.RFC3339)
	if in.GeneratedAt != "" {
		created = in.GeneratedAt
	}
	_ = f.SetDocProps(&excelize.DocProperties{
		Title:          "本批督查进度表",
		Subject:        "质控检查任务督办 · 批次 " + in.BatchNo,
		Creator:        "院质控办 · 质控检查任务督办系统",
		LastModifiedBy: "院质控办 · 质控检查任务督办系统",
		Created:        created,
		Modified:       created,
		Description:    "状态只经事件推进；结论一律待人工确认后写回。",
	})

	if err := writeHeader(f, SheetProgress, ProgressColumns); err != nil {
		return err
	}
	for i, r := range in.Rows {
		line := i + 2
		values := []string{
			r.BatchNo, r.TaskID, r.DeptName, r.State,
			strconv.Itoa(r.OverdueDays), r.ClauseRef, r.ReceiptID,
		}
		for c, v := range values {
			cell, err := excelize.CoordinatesToCellName(c+1, line)
			if err != nil {
				return err
			}
			if err := f.SetCellStr(SheetProgress, cell, v); err != nil {
				return err
			}
		}
	}
	if err := setWidths(f, SheetProgress, in.Rows); err != nil {
		return err
	}

	urges := AggregateUrges(in.Rows)
	if err := writeHeader(f, SheetUrge, UrgeColumns); err != nil {
		return err
	}
	for i, d := range urges {
		line := i + 2
		values := []string{
			d.BatchNo, d.DeptName, strconv.Itoa(len(d.TaskIDs)),
			strconv.Itoa(d.MaxOverdueDays), strings.Join(d.TaskIDs, "、"), UrgeText(d),
		}
		for c, v := range values {
			cell, err := excelize.CoordinatesToCellName(c+1, line)
			if err != nil {
				return err
			}
			if err := f.SetCellStr(SheetUrge, cell, v); err != nil {
				return err
			}
		}
	}
	if err := f.SetColWidth(SheetUrge, "A", "E", 18); err != nil {
		return err
	}
	if err := f.SetColWidth(SheetUrge, "F", "F", 72); err != nil {
		return err
	}

	return StableXLSX(f, w)
}

// StableXLSX 把工作簿写成字节稳定的 xlsx。
//
// excelize 在 zip.Create 时写入当前时间，直接 Write 两次字节不同；
// 这里重排条目并统一改固定时间，令产物哈希可复现。
func StableXLSX(f *excelize.File, w io.Writer) error {
	buf, err := f.WriteToBuffer()
	if err != nil {
		return err
	}
	return stabilizeZip(buf.Bytes(), w)
}

func writeHeader(f *excelize.File, sheet string, cols []string) error {
	for i, name := range cols {
		cell, err := excelize.CoordinatesToCellName(i+1, 1)
		if err != nil {
			return err
		}
		if err := f.SetCellStr(sheet, cell, name); err != nil {
			return err
		}
	}
	return f.SetRowHeight(sheet, 1, 28)
}

func setWidths(f *excelize.File, sheet string, rows []ProgressRow) error {
	if err := f.SetColWidth(sheet, "A", "D", 18); err != nil {
		return err
	}
	if err := f.SetColWidth(sheet, "E", "E", 12); err != nil {
		return err
	}
	if err := f.SetColWidth(sheet, "F", "F", 24); err != nil {
		return err
	}
	return f.SetColWidth(sheet, "G", "G", 24)
}
