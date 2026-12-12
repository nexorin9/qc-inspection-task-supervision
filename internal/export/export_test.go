package export

import (
	"bytes"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"
)

func sampleInput() Input {
	return Input{
		BatchNo:        "演示批次",
		CatalogVersion: "CS2021.1",
		Rows: []ProgressRow{
			{BatchNo: "演示批次", TaskID: "ZD-01", DeptName: "急诊医学科", State: "执行中", OverdueDays: 0, ClauseRef: "CS18-01-1", ReceiptID: ""},
			{BatchNo: "演示批次", TaskID: "ZD-02", DeptName: "重症医学科", State: "已逾期", OverdueDays: 3, ClauseRef: "CS18-07-1 / CS18-07-4", ReceiptID: "R-0002"},
			{BatchNo: "演示批次", TaskID: "ZD-03", DeptName: "重症医学科", State: "已逾期", OverdueDays: 1, ClauseRef: "CS18-07-4", ReceiptID: "R-0003"},
			{BatchNo: "演示批次", TaskID: "ZD-04", DeptName: "检验科", State: "已逾期", OverdueDays: 2, ClauseRef: "CS18-14-1", ReceiptID: "R-0004"},
		},
	}
}

func render(t *testing.T, in Input) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := WriteProgressXLSX(&buf, in); err != nil {
		t.Fatalf("导出 xlsx 失败：%v", err)
	}
	return buf.Bytes()
}

// 断言 xlsx 能被 excelize 打开、两列存在、行数正确。
func TestWriteProgressXLSXOpensWithRequiredColumns(t *testing.T) {
	data := render(t, sampleInput())
	f, err := excelize.OpenReader(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("导出的 xlsx 无法打开：%v", err)
	}
	defer f.Close()

	sheets := f.GetSheetList()
	if len(sheets) != 2 || sheets[0] != SheetProgress || sheets[1] != SheetUrge {
		t.Fatalf("工作表 = %v，期望 [%s %s]", sheets, SheetProgress, SheetUrge)
	}

	allRows, err := f.GetRows(SheetProgress)
	if err != nil {
		t.Fatal(err)
	}
	if len(allRows) == 0 {
		t.Fatal("进度表没有表头行")
	}
	head := allRows[0]
	for _, want := range []string{"批次号", "检查单号", "科室", "状态", "超期天数", "条款出处", "回执号"} {
		found := false
		for _, h := range head {
			if h == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("进度表缺少列 %q，实际表头 %v", want, head)
		}
	}

	rows, err := f.GetRows(SheetProgress)
	if err != nil {
		t.Fatal(err)
	}
	// 表头 1 行 + 4 张检查单
	if len(rows) != 5 {
		t.Fatalf("进度表行数 = %d，期望 5（表头 + 4 张单）", len(rows))
	}
	if rows[2][6] != "R-0002" {
		t.Errorf("回执号列 = %q，期望 R-0002", rows[2][6])
	}
	if rows[2][4] != "3" {
		t.Errorf("超期天数列 = %q，期望 3", rows[2][4])
	}
	if !strings.Contains(rows[2][5], "CS18-07-1") {
		t.Errorf("条款出处列 = %q，期望含 CS18-07-1", rows[2][5])
	}
}

// 催办草稿按 batch + dept 聚合：重症医学科两张超期单合成一条。
func TestAggregateUrgesByBatchAndDept(t *testing.T) {
	urges := AggregateUrges(sampleInput().Rows)
	if len(urges) != 2 {
		t.Fatalf("催办草稿条数 = %d，期望 2（重症医学科 + 检验科）", len(urges))
	}
	var icu *UrgeDraft
	for i := range urges {
		if urges[i].DeptName == "重症医学科" {
			icu = &urges[i]
		}
	}
	if icu == nil || len(icu.TaskIDs) != 2 {
		t.Fatalf("未找到重症医学科 2 张的聚合草稿：%+v", urges)
	}
	if icu.MaxOverdueDays != 3 || icu.TaskIDs[0] != "ZD-02" || icu.TaskIDs[1] != "ZD-03" {
		t.Errorf("重症医学科草稿明细不对：%+v", *icu)
	}
	text := UrgeText(*icu)
	for _, want := range []string{"重症医学科", "演示批次", "2 张", "最久 3 天", "ZD-02、ZD-03"} {
		if !strings.Contains(text, want) {
			t.Errorf("催办话术缺少 %q：%s", want, text)
		}
	}
}

// 同一输入两次导出字节完全一致（zip 时间戳已固定）。
func TestWriteProgressXLSXIsDeterministic(t *testing.T) {
	in := sampleInput()
	a := render(t, in)
	b := render(t, in)
	if !bytes.Equal(a, b) {
		t.Fatalf("两次导出字节不一致：%d vs %d", len(a), len(b))
	}
}

// 空超期时不产催办草稿，但进度表仍有表头 + 数据行。
func TestNoUrgesWhenNothingOverdue(t *testing.T) {
	in := sampleInput()
	for i := range in.Rows {
		in.Rows[i].OverdueDays = 0
	}
	f, err := excelize.OpenReader(bytes.NewReader(render(t, in)))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows, err := f.GetRows(SheetUrge)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("无超期时催办表行数 = %d，期望 1（仅表头）", len(rows))
	}
}
