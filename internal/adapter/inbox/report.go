package inbox

import (
	"encoding/csv"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// reportColumns 是科室回报表的必需列。
var reportColumns = []string{
	"批次号", "检查单号", "检查项编码", "缺陷类型", "证据文件", "证据行号", "问题描述", "回报人", "回报时间",
}

// ReportRow 是一条科室回报。
type ReportRow struct {
	BatchNo       string
	TaskID        string
	CheckItemCode string
	DefectType    string
	EvidenceFile  string
	EvidenceLine  int
	Quote         string
	Reporter      string
	OccurredAt    time.Time
	SourceFile    string
	SourceLine    int
	Encoding      string
	// Version 是从文件名解析出的回报版本号（v1/v2...），用于多版本取最大。
	Version string `json:"version,omitempty"`
}

// LoadedReports 是读到的全部回报与脏行。
type LoadedReports struct {
	Rows  []ReportRow
	Dirty []DirtyRow
	// ManualQueue 是读取失败、需人工处理的文件清单；其余文件不受影响继续处理。
	ManualQueue []QuarantinedFile `json:"manual_queue,omitempty"`
	// Warnings 是解析过程中的告警（多版本号、生僻字往返等）。
	Warnings []string `json:"warnings,omitempty"`
}

// LoadReports 读投递目录下的全部科室回报（xlsx 与 csv 两种形态）。
func LoadReports(dir string) (*LoadedReports, error) {
	return LoadReportsWithOptions(dir, 0)
}

// LoadReportsWithOptions 是 LoadReports 的可配置版本。
// batchSize>0 时 CSV 走流式分批解析（结果与整次解析完全一致，见 batch.go）；
// 单个文件失败不中断整批，而是进入「待人工处理」队列。
func LoadReportsWithOptions(dir string, batchSize int) (*LoadedReports, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("读取回报目录失败：%w", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		switch strings.ToLower(filepath.Ext(e.Name())) {
		case ".xlsx", ".csv":
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)

	out := &LoadedReports{}
	versions := map[string]bool{}
	for _, name := range names {
		path := filepath.Join(dir, name)
		// 版本号从文件名解析，失败文件也纳入多版本检测（用于告警取最大）。
		version := fileVersion(name)
		if version != "" {
			versions[version] = true
		}
		var (
			rows  []ReportRow
			dirty []DirtyRow
			err   error
		)
		switch strings.ToLower(filepath.Ext(name)) {
		case ".xlsx":
			rows, dirty, err = loadReportXLSX(path)
		case ".csv":
			if batchSize > 0 {
				rows, dirty, err = loadReportCSVInBatches(path, batchSize)
			} else {
				rows, dirty, err = loadReportCSV(path)
			}
		}
		if err != nil {
			out.ManualQueue = append(out.ManualQueue, QuarantinedFile{
				File: name, Reason: err.Error(),
			})
			continue
		}
		for i := range rows {
			rows[i].Version = version
		}
		out.Rows = append(out.Rows, rows...)
		out.Dirty = append(out.Dirty, dirty...)
	}
	if w := WarnOnMultipleVersions(versions); w != "" {
		out.Warnings = append(out.Warnings, w)
	}
	// 整批全部失败时仍返回错误，兼容既有「失败即整体失败」的调用方；
	// 部分失败则正常返回并带待人工处理队列。
	if len(out.Rows) == 0 && len(out.ManualQueue) > 0 && len(names) == len(out.ManualQueue) {
		return out, fmt.Errorf("回报目录下全部 %d 个文件均解析失败，已进入待人工处理队列：%s",
			len(out.ManualQueue), out.ManualQueue[0].Reason)
	}
	return out, nil
}

// loadReportXLSX 读 xlsx 形态的科室回报。
func loadReportXLSX(path string) ([]ReportRow, []DirtyRow, error) {
	t, err := parseTable(path, "检查单号")
	if err != nil {
		return nil, nil, err
	}
	if missing := t.missingColumns(reportColumns); len(missing) > 0 {
		return nil, nil, fmt.Errorf("%s 缺少列：%s", filepath.Base(path), strings.Join(missing, "、"))
	}

	var rows []ReportRow
	var dirty []DirtyRow
	for i, row := range t.Rows {
		line := t.lineOf(i)
		if isBlankRow(row) {
			continue
		}
		taskID := t.cell(row, t.Header["检查单号"])
		if taskID == "" {
			dirty = append(dirty, DirtyRow{
				File: t.File, Line: line, Reason: "缺检查单号，无法定位到具体检查单",
				Raw: strings.Join(row, " | "),
			})
			continue
		}
		occurred, err := parseTime(t.cell(row, t.Header["回报时间"]))
		if err != nil {
			dirty = append(dirty, DirtyRow{
				File: t.File, Line: line, Reason: "回报时间缺失或无法解析：" + err.Error(),
				Raw: strings.Join(row, " | "),
			})
			continue
		}
		evidenceLine, err := strconv.Atoi(t.cell(row, t.Header["证据行号"]))
		if err != nil {
			evidenceLine = 0
		}
		rows = append(rows, ReportRow{
			BatchNo:       t.cell(row, t.Header["批次号"]),
			TaskID:        taskID,
			CheckItemCode: t.cell(row, t.Header["检查项编码"]),
			DefectType:    t.cell(row, t.Header["缺陷类型"]),
			EvidenceFile:  t.cell(row, t.Header["证据文件"]),
			EvidenceLine:  evidenceLine,
			Quote:         t.cell(row, t.Header["问题描述"]),
			Reporter:      t.cell(row, t.Header["回报人"]),
			OccurredAt:    occurred,
			SourceFile:    t.File,
			SourceLine:    line,
			Encoding:      "UTF-8（xlsx 单元格）",
		})
	}
	return rows, dirty, nil
}

// loadReportCSV 读 csv 形态的科室回报（编码可能是 UTF-8 或 GB18030）。
func loadReportCSV(path string) ([]ReportRow, []DirtyRow, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("读取 %s 失败：%w", filepath.Base(path), err)
	}
	text, encoding, err := decodeText(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("%s：%w", filepath.Base(path), err)
	}
	recs, err := csv.NewReader(strings.NewReader(text)).ReadAll()
	if err != nil {
		return nil, nil, fmt.Errorf("%s 解析失败：%w", filepath.Base(path), err)
	}
	if len(recs) == 0 {
		return nil, nil, fmt.Errorf("%s 没有数据行", filepath.Base(path))
	}

	return buildReportRows(recs, filepath.Base(path), encoding, 2)
}

// buildReportRows 把「表头行 + 数据行」解析成回报与脏行。
// startLine 是第一条数据行在原文件里的行号（含表头），分批解析时传入全局
// 偏移以保持行号与整次解析一致。
// 整次解析与分批解析共用这一个函数，因此两种路径的结果严格一致。
func buildReportRows(recs [][]string, name, encoding string, startLine int) ([]ReportRow, []DirtyRow, error) {
	if len(recs) == 0 {
		return nil, nil, fmt.Errorf("%s 没有数据行", name)
	}
	header := map[string]int{}
	for c, col := range recs[0] {
		header[strings.TrimSpace(col)] = c
	}
	var missing []string
	for _, c := range reportColumns {
		if _, ok := header[c]; !ok {
			missing = append(missing, c)
		}
	}
	if len(missing) > 0 {
		return nil, nil, fmt.Errorf("%s 缺少列：%s（实际可用列：%s）", name, strings.Join(missing, "、"), availableColumns(header))
	}

	var rows []ReportRow
	var dirty []DirtyRow
	for i, rec := range recs[1:] {
		line := startLine + i // csv 行号（含表头；分批时用全局偏移）
		blank := true
		for _, c := range rec {
			if strings.TrimSpace(c) != "" {
				blank = false
				break
			}
		}
		if blank {
			continue
		}
		get := func(col string) string {
			idx, ok := header[col]
			if !ok || idx >= len(rec) {
				return ""
			}
			return strings.TrimSpace(rec[idx])
		}
		taskID := get("检查单号")
		if taskID == "" {
			dirty = append(dirty, DirtyRow{
				File: name, Line: line, Reason: "缺检查单号，无法定位到具体检查单",
				Raw: strings.Join(rec, " | "),
			})
			continue
		}
		occurred, err := parseTime(get("回报时间"))
		if err != nil {
			dirty = append(dirty, DirtyRow{
				File: name, Line: line, Reason: "回报时间缺失或无法解析：" + err.Error(),
				Raw: strings.Join(rec, " | "),
			})
			continue
		}
		evidenceLine, err := strconv.Atoi(get("证据行号"))
		if err != nil {
			evidenceLine = 0
		}
		rows = append(rows, ReportRow{
			BatchNo:       get("批次号"),
			TaskID:        taskID,
			CheckItemCode: get("检查项编码"),
			DefectType:    get("缺陷类型"),
			EvidenceFile:  get("证据文件"),
			EvidenceLine:  evidenceLine,
			Quote:         get("问题描述"),
			Reporter:      get("回报人"),
			OccurredAt:    occurred,
			SourceFile:    name,
			SourceLine:    line,
			Encoding:      encoding,
		})
	}
	return rows, dirty, nil
}

// availableColumns 返回实际可用的列名（用于缺列报错）。
func availableColumns(header map[string]int) string {
	names := make([]string, 0, len(header))
	for n := range header {
		names = append(names, n)
	}
	sort.Strings(names)
	return strings.Join(names, "、")
}
