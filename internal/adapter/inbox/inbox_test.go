package inbox

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/xuri/excelize/v2"
	"golang.org/x/text/encoding/simplifiedchinese"
)

var reportHeader = "批次号,检查单号,检查项编码,缺陷类型,证据文件,证据行号,问题描述,回报人,回报时间\n"

func writeCSV(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDetectEncoding(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		want string
	}{
		{"UTF-8 BOM", append([]byte{0xEF, 0xBB, 0xBF}, []byte("中文")...), EncodingUTF8},
		{"UTF-8", []byte("中文abc"), EncodingUTF8},
		{"UTF-16LE", append([]byte{0xFF, 0xFE}, encodeUTF16(true, '中', '文')...), EncodingUTF16LE},
		{"UTF-16BE", append([]byte{0xFE, 0xFF}, encodeUTF16(false, '中', '文')...), EncodingUTF16BE},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DetectEncoding(tc.data)
			if err != nil || got != tc.want {
				t.Fatalf("期望 %s，得到 %s, %v", tc.want, got, err)
			}
			text, enc, err := DecodeText(tc.data)
			if err != nil || enc != tc.want || !strings.Contains(text, "中文") {
				t.Fatalf("解码失败：%q %s %v", text, enc, err)
			}
		})
	}

	// GB18030（含 GBK）与生僻字：用编码器生成，再探测/解码。
	raw := []byte("批次号,生僻字,㙇𠮷\n")
	gbk, err := simplifiedchinese.GB18030.NewEncoder().Bytes(raw)
	if err != nil {
		t.Fatal(err)
	}
	enc, err := DetectEncoding(gbk)
	if err != nil || enc != EncodingGB18030 {
		t.Fatalf("GB18030 探测失败：%s %v", enc, err)
	}
	text, enc, err := DecodeText(gbk)
	if err != nil || enc != EncodingGB18030 || !strings.Contains(text, "㙇𠮷") {
		t.Fatalf("GB18030 生僻字解码失败：%q %s %v", text, enc, err)
	}
	if utf8.ValidString(text) == false {
		t.Fatalf("解码结果应为 UTF-8")
	}
}

func encodeUTF16(little bool, rs ...rune) []byte {
	u := utf16.Encode(rs)
	out := make([]byte, 0, len(u)*2)
	for _, v := range u {
		if little {
			out = append(out, byte(v), byte(v>>8))
		} else {
			out = append(out, byte(v>>8), byte(v))
		}
	}
	return out
}

func TestVerifyRoundTrip_RareChars(t *testing.T) {
	// 生僻字逐字符往返：GB18030 可无损表示。
	rare := "㙇𠮷龘靐"
	if err := VerifyRoundTrip(rare, EncodingGB18030); err != nil {
		t.Fatalf("生僻字应能往返：%v", err)
	}
	if err := VerifyRoundTrip(rare, EncodingUTF8); err != nil {
		t.Fatalf("UTF-8 应能往返：%v", err)
	}
	// 单字符失败时要指出具体位置：UTF-8 路径遇到非法字节应报错。
	if err := VerifyRoundTrip(string([]byte{0xFF, 0xFE}), EncodingUTF8); err == nil {
		t.Fatalf("非法 UTF-8 字节应往返失败")
	}
}

func TestLoadReports_MissingColumnsAndDirtyRows(t *testing.T) {
	dir := t.TempDir()
	// 缺列：应列出缺哪几列 + 实际可用列。
	writeCSV(t, dir, "bad-cols.csv", "批次号,检查单号\nB1,T1\n")
	_, err := LoadReports(dir)
	if err == nil || !strings.Contains(err.Error(), "缺少列") || !strings.Contains(err.Error(), "实际可用列") {
		t.Fatalf("缺列应报清单，得到 %v", err)
	}
	_ = os.Remove(filepath.Join(dir, "bad-cols.csv"))

	// 脏行：缺检查单号、回报时间坏。
	writeCSV(t, dir, "dirty.csv", reportHeader+
		"B1,T1,C1,缺失,ev/1,3,问题,张三,2026-01-01 10:00:00\n"+
		"B1,,C1,缺失,ev/2,4,问题,李四,2026-01-01 10:00:00\n"+
		"B1,T2,C2,缺失,ev/3,5,问题,王五,不是时间\n")
	got, err := LoadReports(dir)
	if err != nil {
		t.Fatalf("脏行不应导致整体失败：%v", err)
	}
	if len(got.Rows) != 1 || len(got.Dirty) != 2 {
		t.Fatalf("期望 1 正常行 + 2 脏行，得到 %d/%d", len(got.Rows), len(got.Dirty))
	}
	if got.Dirty[0].Line != 3 || got.Dirty[1].Line != 4 {
		t.Fatalf("脏行行号错误：%+v", got.Dirty)
	}
}

func TestLoadReportsWithOptions_ManualQueueAndContinue(t *testing.T) {
	dir := t.TempDir()
	good := reportHeader + "B1,T1,C1,缺失,ev/1,3,问题,张三,2026-01-01 10:00:00\n"
	writeCSV(t, dir, "good-v1.csv", good)
	// 一个失败文件（缺列）不应中断其它文件。
	writeCSV(t, dir, "broken-v2.csv", "批次号,检查单号\nB1,T1\n")
	// 一个编码不可识别的文件也应隔离，不影响其它文件。
	if err := os.WriteFile(filepath.Join(dir, "garbage-v3.csv"), []byte{0x81, 0x30, 0xFF, 0xFE, 0x00}, 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := LoadReports(dir)
	if err != nil {
		t.Fatalf("部分失败不应整体报错：%v", err)
	}
	if len(got.Rows) != 1 || got.Rows[0].TaskID != "T1" {
		t.Fatalf("好文件应继续处理：%+v", got.Rows)
	}
	if len(got.ManualQueue) != 2 {
		t.Fatalf("应有 2 个待人工处理文件，得到 %+v", got.ManualQueue)
	}
	// 多版本号：取最大 v3，并告警。
	if len(got.Warnings) == 0 || !strings.Contains(got.Warnings[0], "v3") {
		t.Fatalf("应取最大版本并告警：%v", got.Warnings)
	}
}

func TestLoadReportsBatched_EqualsFull(t *testing.T) {
	dir := t.TempDir()
	var sb strings.Builder
	sb.WriteString(reportHeader)
	// 25 行，其中 2 行脏（缺单号、坏时间），跨多个批次。
	for i := 1; i <= 25; i++ {
		task := "T" + string(rune('A'+i%26))
		time := "2026-01-01 10:00:00"
		if i == 7 {
			task = ""
		}
		if i == 15 {
			time = "坏时间"
		}
		sb.WriteString("B1," + task + ",C1,缺失,ev/" + string(rune('0'+i%10)) + "," + string(rune('0'+i%10)) + ",问题,张三," + time + "\n")
	}
	writeCSV(t, dir, "big-v1.csv", sb.String())

	full, err := LoadReports(dir)
	if err != nil {
		t.Fatalf("整次解析失败：%v", err)
	}
	for _, size := range []int{1, 3, 7, 100} {
		batched, err := LoadReportsBatched(dir, size)
		if err != nil {
			t.Fatalf("分批(%d)解析失败：%v", size, err)
		}
		if !reflect.DeepEqual(full.Rows, batched.Rows) || !reflect.DeepEqual(full.Dirty, batched.Dirty) {
			t.Fatalf("分批(%d)结果与整次解析不一致：rows %d/%d dirty %d/%d",
				size, len(full.Rows), len(batched.Rows), len(full.Dirty), len(batched.Dirty))
		}
	}
	if len(full.Rows) != 23 || len(full.Dirty) != 2 {
		t.Fatalf("期望 23 正常 + 2 脏，得到 %d/%d", len(full.Rows), len(full.Dirty))
	}
}

func TestMaxVersionAndWarning(t *testing.T) {
	if got := MaxVersion([]string{"v1", "v10", "v2"}); got != "v10" {
		t.Fatalf("应按数值取最大，得到 %s", got)
	}
	w := WarnOnMultipleVersions(map[string]bool{"v1": true, "v2": true})
	if !strings.Contains(w, "v2") || !strings.Contains(w, "人工复核") {
		t.Fatalf("多版本告警文案不符：%s", w)
	}
	if w := WarnOnMultipleVersions(map[string]bool{"v1": true}); w != "" {
		t.Fatalf("单版本不应告警：%s", w)
	}
}

func TestLoadBatchDefinition_MultiVersionWarning(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "def.xlsx")
	f := excelize.NewFile()
	sh := f.GetSheetName(0)
	cols := []string{"批次号", "检查单号", "检查项编码", "检查项名称", "制度条款出处", "条款要求原文", "取证方式", "所需证据", "截止时间", "口径版本", "责任科室", "状态", "下发人", "下发时间"}
	for i, c := range cols {
		cell, _ := excelize.CoordinatesToCellName(i+1, 2)
		f.SetCellValue(sh, cell, c)
	}
	row1 := []interface{}{"B1", "T1", "C1", "查记录", "6.2", "应记录", "现场核查", "台账", "2026-12-01 10:00:00", "v1", "内科", "已下发", "李", "2026-11-01 10:00:00"}
	row2 := []interface{}{"B1", "T1", "C2", "查台账", "6.3", "应完整", "台账抽查", "台账", "2026-12-01 10:00:00", "v2", "内科", "已下发", "李", "2026-11-01 10:00:00"}
	for i, v := range row1 {
		cell, _ := excelize.CoordinatesToCellName(i+1, 3)
		f.SetCellValue(sh, cell, v)
	}
	for i, v := range row2 {
		cell, _ := excelize.CoordinatesToCellName(i+1, 4)
		f.SetCellValue(sh, cell, v)
	}
	if err := f.SaveAs(p); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	def, err := LoadBatchDefinition(p)
	if err != nil {
		t.Fatalf("LoadBatchDefinition: %v", err)
	}
	if len(def.Tasks) != 1 || len(def.Tasks[0].CheckItems) != 2 {
		t.Fatalf("同一检查单应归并：%+v", def.Tasks)
	}
	if def.Tasks[0].CatalogVersion != "v2" {
		t.Fatalf("多版本应取最大 v2，得到 %s", def.Tasks[0].CatalogVersion)
	}
	if len(def.Warnings) == 0 || !strings.Contains(def.Warnings[0], "v2") {
		t.Fatalf("应告警：%v", def.Warnings)
	}
	states, err := LoadDefinitionStates(p)
	if err != nil || states["T1"].State != "已下发" {
		t.Fatalf("LoadDefinitionStates 应保持可用：%+v %v", states, err)
	}
}

func TestExistingFixturesStillLoad(t *testing.T) {
	// 既有竖切行为：仓库自带夹具必须继续可读。
	def, err := LoadBatchDefinition("../../../tests/fixtures/batch/示例批次/检查单定义.xlsx")
	if err != nil || len(def.Tasks) == 0 {
		t.Fatalf("既有定义夹具读取失败：%v", err)
	}
	reports, err := LoadReports("../../../tests/fixtures/batch/示例批次/回报")
	if err != nil || len(reports.Rows) == 0 {
		t.Fatalf("既有回报夹具读取失败：%v", err)
	}
}
