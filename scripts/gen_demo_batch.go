// Command gen_demo_batch 离线生成演示批次与压力集。
//
//	go run ./scripts/gen_demo_batch.go
//	go run ./scripts/gen_demo_batch.go -out /tmp/qc-check
//
// 固定随机种子、固定元数据、固定 zip 时间戳：同一版本两次执行逐字节一致。
// 只写 examples/demo-batch/ 与 tests/stress/，绝不触碰 tests/gold/（真值由人工标注）。
// 不依赖 cmd/，也不访问网络。
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/xuri/excelize/v2"
	"golang.org/x/text/encoding/simplifiedchinese"

	"qc-inspection-task-supervision/internal/clause"
	"qc-inspection-task-supervision/internal/export"
)

const (
	seed               int64 = 20261121
	catalogVer               = "CS2021.1"
	issuer                   = "督查专员 E1024"
	demoBatch                = "演示批次"
	singleStressBatch        = "压力单批"
	baselineTime             = "2026-11-21 09:00"
	demoTaskCount            = 48 // 演示批：≥40 张
	singleTaskCount          = 60 // 压力集单批：60 张
	crossBatchCount          = 8  // 跨批次数
	crossTasksPerBatch       = 60 // 每批 60 张 → 跨 8 批共 480 张
)

// 含生僻字的科室名（GB18030 可编码；沿用本院条款库验收样例用字）。
var rareDepts = []string{
	"急诊医学科", "重症医学科", "手术室", "检验科", "信息科", "药剂科", "病案室",
	"中医科（龘）", "民族医学科（𬭶）",
}

var evidenceModes = []string{"材料上报", "台账抽查", "系统取数", "现场核查"}

var defectTypes = []string{
	"未明确责任主体", "记录可追溯性不足", "危重范围未成文", "抢救记录超时",
	"危急值传递无留痕", "授权台账缺项", "分级目录未更新", "病历修改留痕不全",
}

type item struct {
	code, name, clauseRef, clauseText, evidence string
}

type task struct {
	batch, id, dept, mode, deadline, issuedAt, state, issuer string
	items                                                    []item
}

type report struct {
	batch, taskID, itemCode, defect, evidenceFile, quote, reporter, occurred, dept string
	evidenceLine                                                                   int
}

type batchData struct {
	name    string
	tasks   []task
	reports []report
}

func main() {
	out := flag.String("out", ".", "输出根目录（默认当前目录）")
	flag.Parse()

	cat, err := clause.Load()
	if err != nil {
		fail(err)
	}
	rng := rand.New(rand.NewSource(seed))

	demo := makeBatch(rng, cat, demoBatch, demoTaskCount, false)
	single := makeBatch(rng, cat, singleStressBatch, singleTaskCount, true)
	cross := make([]batchData, 0, crossBatchCount)
	for i := 0; i < crossBatchCount; i++ {
		name := fmt.Sprintf("压力批次-%02d", i+1)
		// 跨批次复用同一批单号，验证复合键 batch_no + task_id 的隔离。
		b := makeBatch(rng, cat, name, crossTasksPerBatch, true)
		b = reuseTaskIDs(b)
		cross = append(cross, b)
	}

	manifest := map[string]string{}
	writeBatch := func(root, rel string, b batchData) {
		mustWrite(manifest, root, filepath.Join(rel, "检查单定义.xlsx"), definitionXLSX(b))
		mustWrite(manifest, root, filepath.Join(rel, "回报", "科室回报-v1.xlsx"), reportXLSX(b))
		mustWrite(manifest, root, filepath.Join(rel, "回报", "科室回报-GB18030-v1.csv"), reportCSV(b))
	}

	writeBatch("examples", "demo-batch", demo)
	writeBatch("tests", filepath.Join("stress", "single-batch"), single)
	for _, b := range cross {
		writeBatch("tests", filepath.Join("stress", "cross-batch", b.name), b)
	}

	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		fail(err)
	}
	writeJSON(filepath.Join(*out, "examples", "demo-batch", "manifest.json"), manifestBytes)
	writeJSON(filepath.Join(*out, "tests", "stress", "manifest.json"), manifestBytes)

	fmt.Printf("生成完成：演示批 %d 张；压力单批 %d 张；跨 %d 批共 %d 张（种子 %d，离线）\n",
		len(demo.tasks), len(single.tasks), crossBatchCount, crossBatchCount*crossTasksPerBatch, seed)
}

// makeBatch 生成一批检查单与回报。stress=true 时加入扰动。
func makeBatch(rng *rand.Rand, cat *clause.Catalog, batch string, n int, stress bool) batchData {
	base, err := time.ParseInLocation("2006-01-02 15:04", baselineTime, time.FixedZone("CST", 8*3600))
	if err != nil {
		fail(err)
	}
	clauses := cat.Clauses
	b := batchData{name: batch}
	for i := 0; i < n; i++ {
		dept := rareDepts[rng.Intn(len(rareDepts))]
		mode := evidenceModes[rng.Intn(len(evidenceModes))]
		issued := base.Add(-time.Duration(72+i%5) * time.Hour)
		deadline := base.Add(time.Duration((i%9)-2) * 24 * time.Hour)
		state := "已派发"
		switch i % 7 {
		case 0:
			state = "执行中"
		case 1:
			state = "已逾期"
		case 2:
			state = "待复核"
		case 3:
			state = "已撤回"
		}
		t := task{
			batch: batch, id: fmt.Sprintf("ZD-ST-%03d", i+1), dept: dept, mode: mode,
			deadline: deadline.Format("2006-01-02 15:04"),
			issuedAt: issued.Format("2006-01-02 15:04"), state: state, issuer: issuer,
		}
		itemCount := 1 + i%2
		for j := 0; j < itemCount; j++ {
			c := clauses[(i*3+j*7)%len(clauses)]
			t.items = append(t.items, item{
				code: fmt.Sprintf("CI-%03d", j+1), name: c.SystemName + "落实",
				clauseRef: c.ClauseRef, clauseText: c.ClauseText,
				evidence: c.SystemName + "台账、抽查记录",
			})
		}
		b.tasks = append(b.tasks, t)

		// 回报：状态非「已派发」的单给 1–2 条；已撤回的单仍给回报（撤回后回报扰动）。
		if state != "已派发" {
			for j, it := range t.items {
				r := report{
					batch: batch, taskID: t.id, itemCode: it.code,
					defect:       defectTypes[(i+j)%len(defectTypes)],
					evidenceFile: fmt.Sprintf("%s-证据-%d.xlsx", dept, j+1),
					quote:        fmt.Sprintf("抽查 %d 条记录，发现 %s（批次 %s）", 3+i%7, defectTypes[(i+j)%len(defectTypes)], batch),
					reporter:     fmt.Sprintf("%s 回报人", dept),
					occurred:     issued.Add(time.Duration(24+j) * time.Hour).Format("2006-01-02 15:04"),
					evidenceLine: 3 + i + j,
					dept:         dept,
				}
				b.reports = append(b.reports, r)
			}
		}
	}

	if stress {
		// 扰动一：重复回报（语义完全相同，指纹不变，须被去重）。
		if len(b.reports) > 0 {
			b.reports = append(b.reports, b.reports[0])
		}
		// 扰动二：乱序回报（交换两条的时间，制造时序冲突）。
		if len(b.reports) > 3 {
			b.reports[1].occurred, b.reports[2].occurred = b.reports[2].occurred, b.reports[1].occurred
		}
		// 扰动三：撤回后回报（显式补一条指向已撤回单的回报）。
		for _, t := range b.tasks {
			if t.state == "已撤回" {
				b.reports = append(b.reports, report{
					batch: batch, taskID: t.id, itemCode: t.items[0].code,
					defect: "撤回后仍回报", evidenceFile: "撤回后回报.xlsx",
					quote:    "科室在单子撤回后仍提交回报，须被状态机拒绝并留痕",
					reporter: t.dept + " 回报人", occurred: base.Format("2006-01-02 15:04"),
					evidenceLine: 9, dept: t.dept,
				})
				break
			}
		}
	}
	return b
}

// reuseTaskIDs 把单号固定成全批次同一组编号，制造跨批次同编号扰动。
func reuseTaskIDs(b batchData) batchData {
	for i := range b.tasks {
		b.tasks[i].id = fmt.Sprintf("ZD-XB-%03d", i+1)
	}
	for i := range b.reports {
		b.reports[i].taskID = fmt.Sprintf("ZD-XB-%03d", (i%len(b.tasks))+1)
	}
	return b
}

/* ------------------------------------------------------------------------- *
 * xlsx / csv 写出
 * ------------------------------------------------------------------------- */

var definitionHeader = []string{
	"批次号", "检查单号", "检查项编码", "检查项名称", "制度条款出处", "条款要求原文",
	"取证方式", "所需证据", "截止时间", "口径版本", "责任科室", "状态", "下发人", "下发时间",
}

var reportHeader = []string{
	"批次号", "检查单号", "检查项编码", "缺陷类型", "证据文件", "证据行号", "问题描述", "回报人", "回报时间",
}

func definitionXLSX(b batchData) []byte {
	return buildXLSX("检查单定义", func(f *excelize.File, sheet string) {
		f.SetColWidth(sheet, "A", "N", 18)
		f.SetColWidth(sheet, "F", "F", 46)
		rows := [][]string{}
		for _, t := range b.tasks {
			for _, it := range t.items {
				rows = append(rows, []string{
					t.batch, t.id, it.code, it.name, it.clauseRef, it.clauseText,
					t.mode, it.evidence, t.deadline, catalogVer, t.dept, t.state, t.issuer, t.issuedAt,
				})
			}
		}
		putRows(f, sheet, rows, "检查单定义 · "+b.name+" · 口径 "+catalogVer)
	})
}

func reportXLSX(b batchData) []byte {
	return buildXLSX("科室回报", func(f *excelize.File, sheet string) {
		f.SetColWidth(sheet, "A", "I", 18)
		f.SetColWidth(sheet, "G", "G", 44)
		rows := make([][]string, 0, len(b.reports))
		for _, r := range b.reports {
			rows = append(rows, reportRow(r))
		}
		putRows(f, sheet, rows, "科室回报 · "+b.name)
	})
}

func buildXLSX(sheet string, build func(*excelize.File, string)) []byte {
	f := excelize.NewFile()
	defer f.Close()
	f.SetSheetName(f.GetSheetName(0), sheet)
	_ = f.SetDocProps(&excelize.DocProperties{
		Title: "质控检查任务督办 · 演示数据", Creator: "gen_demo_batch",
		LastModifiedBy: "gen_demo_batch", Created: "2026-11-21T08:40:00Z",
		Modified: "2026-11-21T08:40:00Z",
	})
	build(f, sheet)
	var buf strings.Builder
	if err := export.StableXLSX(f, &buf); err != nil {
		fail(err)
	}
	return []byte(buf.String())
}

func putRows(f *excelize.File, sheet string, rows [][]string, banner string) {
	_ = f.SetCellStr(sheet, "A1", banner)
	for c, h := range definitionOrReportHeader(rows) {
		cell, _ := excelize.CoordinatesToCellName(c+1, 2)
		_ = f.SetCellStr(sheet, cell, h)
	}
	for r, row := range rows {
		for c, v := range row {
			cell, _ := excelize.CoordinatesToCellName(c+1, r+3)
			_ = f.SetCellStr(sheet, cell, v)
		}
	}
}

func definitionOrReportHeader(rows [][]string) []string {
	if len(rows) > 0 && len(rows[0]) == len(definitionHeader) {
		return definitionHeader
	}
	return reportHeader
}

func reportRow(r report) []string {
	return []string{
		r.batch, r.taskID, r.itemCode, r.defect, r.evidenceFile,
		strconv.Itoa(r.evidenceLine), r.quote, r.reporter, r.occurred,
	}
}

// reportCSV 写 GB18030 编码回报：科室名含生僻字，以真实字节验证编码探测。
func reportCSV(b batchData) []byte {
	header := append(append([]string{}, reportHeader...), "责任科室")
	lines := [][]string{header}
	for _, r := range b.reports {
		lines = append(lines, append(reportRow(r), r.dept))
	}
	var sb strings.Builder
	for _, row := range lines {
		sb.WriteString(strings.Join(row, ","))
		sb.WriteString("\r\n")
	}
	encoded, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte(sb.String()))
	if err != nil {
		fail(err)
	}
	return encoded
}

/* ------------------------------------------------------------------------- *
 * 文件写出与清单（拒绝写入 tests/gold）
 * ------------------------------------------------------------------------- */

func mustWrite(manifest map[string]string, root, rel string, data []byte) {
	if strings.Contains(filepath.ToSlash(rel), "gold") || strings.Contains(filepath.ToSlash(root), "gold") {
		fail(fmt.Errorf("拒绝写入 tests/gold：%s/%s", root, rel))
	}
	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		fail(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		fail(err)
	}
	sum := sha256.Sum256(data)
	manifest[filepath.ToSlash(filepath.Join(root, rel))] = hex.EncodeToString(sum[:])
}

func writeJSON(path string, data []byte) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		fail(err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "错误：", err)
	os.Exit(1)
}
