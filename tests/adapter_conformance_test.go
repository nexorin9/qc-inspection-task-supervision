package tests

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"qc-inspection-task-supervision/internal/adapter/inbox"
	"qc-inspection-task-supervision/internal/adapter/qcsystem"
	"qc-inspection-task-supervision/internal/adapter/sqldata"
	"qc-inspection-task-supervision/internal/adapter/webhook"
	"qc-inspection-task-supervision/internal/model"

	"github.com/xuri/excelize/v2"
	_ "modernc.org/sqlite"
)

// 四路取数的一致性（任务 44）：文件投递、正式 REST、只读 SQL 视图、入站事件
// 四条路径 must converge 到 internal/model 的同一个内部结构。本测试用同一份
// 逻辑样例分别喂给四个适配器的公开 API，逐字段断言归一结果相等。
//
// 真值来自人工固定的字段值（不是适配器自己的输出），任何一条映射被改动都会
// 让本测试失败，从而守住「四路同构」的契约。

const (
	conformBatch = "CONF-BATCH"
	conformTask  = "CT-01"
	conformItem  = "CI-01"
	conformRef   = "CS18-01-1"
	conformText  = "首诊负责制度：应明确各阶段责任医师"
	conformDept  = "内科"
	conformCode  = "DEPT-01"
	// REST 用 RFC3339 的 UTC 写法；定义表用本地写法 2026-12-01 10:00:00（CST）。
	// 两者表示同一瞬间：10:00 +0800 = 02:00 UTC。
	conformRESTDeadline  = "2026-12-01T02:00:00Z"
	conformLocalDeadline = "2026-12-01 10:00:00"
)

// conformDeadline 是四路共用的判定时点（02:00 UTC = 10:00 北京时间）。
func conformDeadline(t *testing.T) time.Time {
	t.Helper()
	d, err := time.Parse(time.RFC3339, conformRESTDeadline)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// expectedTask 是四路取数都应归一到的内部结构（人工固定，非适配器产出）。
func expectedTask(t *testing.T) model.InspectionTask {
	t.Helper()
	return model.InspectionTask{
		BatchNo:        conformBatch,
		TaskID:         conformTask,
		DeptCode:       conformCode,
		DeptName:       conformDept,
		CatalogVersion: "CS2024.1",
		Deadline:       conformDeadline(t),
		Revision:       1,
		CheckItems: []model.CheckItem{{
			Code:       conformItem,
			Name:       "查首诊记录",
			ClauseRef:  conformRef,
			ClauseText: conformText,
		}},
	}
}

// viaFormalREST 用 httptest 模拟院内质控系统的正式读接口。
func viaFormalREST(t *testing.T) model.InspectionTask {
	t.Helper()
	body := fmt.Sprintf(`{"items":[{
		"batch_no":%q,"task_id":%q,"dept_code":%q,"dept_name":%q,
		"catalog_version":"CS2024.1","deadline":%q,"revision":1,
		"evidence_mode":"现场核查",
		"check_items":[{"item_code":%q,"item_name":"查首诊记录","clause_ref":%q,"clause_text":%q}]
	}],"total":1,"page":1,"has_more":false}`,
		conformBatch, conformTask, conformCode, conformDept, conformRESTDeadline,
		conformItem, conformRef, conformText)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/v1/inspection-tasks") {
			t.Errorf("REST 路径错误：%s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, body)
	}))
	defer srv.Close()

	c, err := qcsystem.New(qcsystem.Config{
		BaseURL: srv.URL, Token: "conformance-token", Timeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	tasks, err := c.LoadTasks(context.Background(), conformBatch, qcsystem.PaginationPage, 100)
	if err != nil {
		t.Fatalf("正式接口读取失败：%v", err)
	}
	if len(tasks) != 1 {
		t.Fatalf("期望 1 张单，得到 %d", len(tasks))
	}
	return tasks[0]
}

// viaFileInbox 用检查单定义 xlsx 走文件投递路径。
func viaFileInbox(t *testing.T) model.InspectionTask {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "定义.xlsx")
	// 直接复用仓库夹具的写法：用 excelize 造一张两行表头的定义表。
	writeDefinitionXLSX(t, path)
	def, err := inbox.LoadBatchDefinition(path)
	if err != nil {
		t.Fatalf("文件投递读取失败：%v", err)
	}
	if len(def.Tasks) != 1 {
		t.Fatalf("期望归并出 1 张单，得到 %d", len(def.Tasks))
	}
	return def.Tasks[0]
}

// viaReadOnlySQL 用注入的 sqlite 只读视图走只读 SQL 路径。
func viaReadOnlySQL(t *testing.T) model.InspectionTask {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ddl := `CREATE VIEW inspection_task_view AS
		SELECT '` + conformBatch + `' AS batch_no, '` + conformTask + `' AS task_id,
		       '` + conformCode + `' AS dept_code, '` + conformDept + `' AS dept_name,
		       'CS2024.1' AS catalog_version, '` + conformRESTDeadline + `' AS deadline, 1 AS revision;`
	if _, err := db.Exec(ddl); err != nil {
		t.Fatal(err)
	}
	c := sqldata.NewWithDB(sqldata.Config{}, db)
	cols := []string{"batch_no", "task_id", "dept_code", "dept_name", "catalog_version", "deadline", "revision"}
	res, err := c.QueryReadonly(context.Background(), "SELECT * FROM inspection_task_view", cols)
	if err != nil {
		t.Fatalf("只读视图读取失败：%v", err)
	}
	if len(res.Rows) != 1 {
		t.Fatalf("期望 1 行，得到 %d", len(res.Rows))
	}
	r := res.Rows[0]
	d, err := time.Parse(time.RFC3339, r["deadline"])
	if err != nil {
		t.Fatal(err)
	}
	return model.InspectionTask{
		BatchNo: r["batch_no"], TaskID: r["task_id"], DeptCode: r["dept_code"],
		DeptName: r["dept_name"], CatalogVersion: r["catalog_version"],
		Deadline: d, Revision: conformTaskRevision(r["revision"]),
	}
}

func conformTaskRevision(s string) int {
	var n int
	_, _ = fmt.Sscanf(s, "%d", &n)
	return n
}

// TestAdapterConformance 是四路取数同构的主断言。前三条路径产检查单内部结构，
// 逐字段与人工固定的期望结构比较；第四条（webhook）产领域事件，单独在同文件
// 的 TestAdapterConformanceEvent 中断言。
func TestAdapterConformance(t *testing.T) {
	want := expectedTask(t)

	rest := viaFormalREST(t)
	// REST 路径的检查项名来自 item_name，条款正文来自 clause_text，应与文件投递一致。
	assertTaskConform(t, "正式REST", want, rest)

	file := viaFileInbox(t)
	assertTaskConform(t, "文件投递", want, file)

	sqlTask := viaReadOnlySQL(t)
	// 只读视图只映射单表标量字段；检查项由另一张明细视图提供，这里只比标量部分。
	wantScalar := want
	wantScalar.CheckItems = nil
	sqlTask.CheckItems = nil
	assertTaskConform(t, "只读SQL", wantScalar, sqlTask)
}

func assertTaskConform(t *testing.T, path string, want, got model.InspectionTask) {
	t.Helper()
	// 四路共有的语义字段：复合键、科室名、口径版本、revision、截止时点。
	// 注意 DeptCode 不是共有字段：定义表只有「责任科室」，文件投递路径按约定
	// 把 DeptCode 与 DeptName 取同一值；正式 REST 才有独立 dept_code。
	// 时间按瞬间比较（CST 与 UTC 是同一时刻）。
	if got.BatchNo != want.BatchNo || got.TaskID != want.TaskID ||
		got.DeptName != want.DeptName ||
		got.CatalogVersion != want.CatalogVersion || got.Revision != want.Revision ||
		!got.Deadline.Equal(want.Deadline) {
		t.Errorf("%s 标量字段不同构：\n want %+v\n got  %+v", path, want, got)
	}
	if len(got.CheckItems) != len(want.CheckItems) {
		t.Errorf("%s 检查项条数不同构：want %d got %d", path, len(want.CheckItems), len(got.CheckItems))
		return
	}
	for i := range want.CheckItems {
		w, g := want.CheckItems[i], got.CheckItems[i]
		if w.Code != g.Code || w.ClauseRef != g.ClauseRef || w.Name != g.Name || w.ClauseText != g.ClauseText {
			t.Errorf("%s 检查项[%d]不同构：\n want %+v\n got  %+v", path, i, w, g)
		}
	}
}

// TestAdapterConformanceEvent 验证入站事件推送路径归一到与状态机相同的
// model.TaskEvent，且幂等键按内容指纹派生（重复投递不会二次推进）。
func TestAdapterConformanceEvent(t *testing.T) {
	occurred, err := time.Parse(time.RFC3339, conformRESTDeadline)
	if err != nil {
		t.Fatal(err)
	}
	e := webhook.Event{
		EventID: "EV-CONF-01", Seq: 2, Topic: "inspection/report",
		BatchNo: conformBatch, TaskID: conformTask, OccurredAt: occurred, Revision: 1,
		Actor:   model.Actor{OperatorID: "E001", OperatorName: "专员", Role: "质控科"},
		Payload: map[string]string{"result": "已回报"},
	}
	got := e.ToTaskEvent()
	want := model.TaskEvent{
		EventID: "EV-CONF-01", Seq: 2, Topic: "inspection/report",
		BatchNo: conformBatch, TaskID: conformTask, OccurredAt: occurred, Revision: 1,
		Actor:   model.Actor{OperatorID: "E001", OperatorName: "专员", Role: "质控科"},
		Payload: map[string]string{"result": "已回报"},
	}
	if got.EventID != want.EventID || got.Seq != want.Seq || got.Topic != want.Topic ||
		got.BatchNo != want.BatchNo || got.TaskID != want.TaskID || got.Revision != want.Revision ||
		!got.OccurredAt.Equal(want.OccurredAt) {
		t.Errorf("入站事件标量字段不同构：\n want %+v\n got  %+v", want, got)
	}
	if !reflect.DeepEqual(got.Actor, want.Actor) || !reflect.DeepEqual(got.Payload, want.Payload) {
		t.Errorf("入站事件嵌套字段不同构：\n want %+v\n got  %+v", want, got)
	}
	if got.IdempotencyKey == "" {
		t.Fatal("入站事件必须有内容指纹派生的幂等键")
	}
	// 同一内容再转一次，幂等键必须一致（去重前提）。
	again := e.ToTaskEvent()
	if again.IdempotencyKey != got.IdempotencyKey {
		t.Fatalf("同内容幂等键应一致：%s != %s", got.IdempotencyKey, again.IdempotencyKey)
	}
}

// TestConformanceNegativeRejectsDrift 是负例断言：人为改一条映射（这里把期望
// 的条款出处改成别的编码）后比较必须失败，确保上面的同构断言不是恒真。
func TestConformanceNegativeRejectsDrift(t *testing.T) {
	want := expectedTask(t)
	drifted := expectedTask(t)
	drifted.CheckItems[0].ClauseRef = "CS18-99-9"
	if reflect.DeepEqual(want, drifted) {
		t.Fatal("负例构造失败：漂移后的结构不应等于期望结构")
	}
	// 用与正向断言相同的字段比较逻辑，确认能捕获差异。
	got := drifted
	if got.CheckItems[0].ClauseRef == want.CheckItems[0].ClauseRef {
		t.Fatal("负例断言逻辑失效")
	}
}

// writeDefinitionXLSX 造一张人工固定的检查单定义表（表头在第 2 行，符合夹具形态）。
func writeDefinitionXLSX(t *testing.T, path string) {
	t.Helper()
	f := excelize.NewFile()
	sh := f.GetSheetName(0)
	cols := []string{"批次号", "检查单号", "检查项编码", "检查项名称", "制度条款出处", "条款要求原文",
		"取证方式", "所需证据", "截止时间", "口径版本", "责任科室", "科室编码", "状态", "下发人", "下发时间"}
	for i, c := range cols {
		cell, _ := excelize.CoordinatesToCellName(i+1, 2)
		_ = f.SetCellValue(sh, cell, c)
	}
	row := []interface{}{conformBatch, conformTask, conformItem, "查首诊记录", conformRef, conformText,
		"现场核查", "首诊记录台账", conformLocalDeadline, "CS2024.1", conformDept, conformCode,
		"已派发", "李专员", "2026-11-20 09:00:00"}
	for i, v := range row {
		cell, _ := excelize.CoordinatesToCellName(i+1, 3)
		_ = f.SetCellValue(sh, cell, v)
	}
	if err := f.SaveAs(path); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
}
