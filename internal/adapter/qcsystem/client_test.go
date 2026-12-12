package qcsystem

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"qc-inspection-task-supervision/internal/model"
)

func testClient(t *testing.T, base string) *Client {
	t.Helper()
	c, err := New(Config{BaseURL: base, Token: "test-token", Timeout: 2 * time.Second, MaxRetries: 2})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c.sleep = func(time.Duration) {}
	c.baseBackoff = time.Millisecond
	return c
}

func validFinding(id string) model.Finding {
	return model.Finding{
		FindingID:     id,
		BatchNo:       "B1",
		TaskID:        "T1",
		CheckItemCode: "C1",
		DefectType:    "记录缺失",
		Quote:         "某条记录",
		EvidenceRefs:  []string{"ev/1"},
		ClauseRef:     "6.2",
	}
}

// fakeReceiptSink 是内存回执仓储，记录保存次数以验证幂等。
type fakeReceiptSink struct {
	byKey map[string]model.Receipt
	saves int
}

func (s *fakeReceiptSink) SaveReceipt(_ context.Context, r model.Receipt) error {
	if s.byKey == nil {
		s.byKey = map[string]model.Receipt{}
	}
	s.byKey[r.IdempotencyKey] = r
	s.saves++
	return nil
}
func (s *fakeReceiptSink) ReceiptByIdempotencyKey(_ context.Context, key string) (*model.Receipt, bool) {
	r, ok := s.byKey[key]
	if !ok {
		return nil, false
	}
	return &r, true
}

type fakeTaskSink struct {
	calls int
	tasks []model.InspectionTask
}

func (s *fakeTaskSink) UpsertBatchTasks(_ context.Context, tasks []model.InspectionTask) error {
	s.calls++
	s.tasks = tasks
	return nil
}

func TestConfigFromEnv_NoDefaults(t *testing.T) {
	t.Setenv("QC_SYSTEM_BASE_URL", "")
	t.Setenv("QC_SYSTEM_TOKEN", "")
	if _, err := ConfigFromEnv(); CodeOf(err) != ErrorCodeConfig {
		t.Fatalf("缺 base_url 应报配置错误，得到 %v", err)
	}
	t.Setenv("QC_SYSTEM_BASE_URL", "https://qc.example.org")
	if _, err := ConfigFromEnv(); CodeOf(err) != ErrorCodeConfig {
		t.Fatalf("缺 token 应报配置错误，得到 %v", err)
	}
	t.Setenv("QC_SYSTEM_TOKEN", "secret")
	cfg, err := ConfigFromEnv()
	if err != nil || cfg.BaseURL != "https://qc.example.org" || cfg.Token != "secret" {
		t.Fatalf("配置读取失败：%+v %v", cfg, err)
	}
}

func TestLoadTasks_FieldCompatAndNormalization(t *testing.T) {
	// 同时验证 snake_case/camelCase 混用、null/空串/缺字段归一。
	page1 := `{"items":[
		{"batch_no":"B1","taskId":"T1","dept_name":"  内科  ","evidenceMode":"现场核查",
		 "deadline":"2026-12-01T10:00:00Z","revision":2,"issued_at":null,
		 "check_items":[{"item_code":"C1","itemName":"查记录","clause_ref":"6.2","evidenceRequired":["台账","系统"]}]},
		{"batch_no":null,"task_id":"T2","deptName":"","evidence_mode":"","deadline":null,"revision":null}
	],"total":2,"page":1,"has_more":false}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/inspection-tasks" {
			t.Errorf("路径错误 %s", r.URL.Path)
		}
		if r.URL.Query().Get("batch_no") != "B1" {
			t.Errorf("batch_no 参数错误")
		}
		if r.Header.Get("Authorization") != "Bearer test-token" {
			t.Errorf("鉴权头错误：%s", r.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, page1)
	}))
	defer srv.Close()

	c := testClient(t, srv.URL)
	sink := &fakeTaskSink{}
	c.SetTaskSink(sink)
	tasks, err := c.LoadTasks(context.Background(), "B1", PaginationPage, 100)
	if err != nil {
		t.Fatalf("LoadTasks: %v", err)
	}
	if len(tasks) != 2 {
		t.Fatalf("期望 2 张单，得到 %d", len(tasks))
	}
	if tasks[0].TaskID != "T1" || tasks[0].DeptName != "内科" || tasks[0].EvidenceMode != model.EvidenceOnSite || tasks[0].Revision != 2 {
		t.Fatalf("第一张单归一失败：%+v", tasks[0])
	}
	if !tasks[0].IssuedAt.IsZero() {
		t.Fatalf("issued_at=null 应归一为零值")
	}
	if len(tasks[0].CheckItems) != 1 || tasks[0].CheckItems[0].Code != "C1" || len(tasks[0].CheckItems[0].EvidenceRequired) != 2 {
		t.Fatalf("检查项归一失败：%+v", tasks[0].CheckItems)
	}
	if tasks[1].BatchNo != "" || tasks[1].DeptName != "" || tasks[1].Revision != 0 || !tasks[1].Deadline.IsZero() {
		t.Fatalf("缺字段/null/空串归一失败：%+v", tasks[1])
	}
	if sink.calls != 1 || len(sink.tasks) != 2 {
		t.Fatalf("本地仓储应被 Upsert 一次，得到 calls=%d", sink.calls)
	}
}

func TestLoadTasks_PageAndCursorAndAuto(t *testing.T) {
	// 页码分页：两页。
	pageSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page := r.URL.Query().Get("page")
		if page == "1" {
			fmt.Fprint(w, `{"items":[{"task_id":"T1","batch_no":"B1"}],"total":2,"has_more":true}`)
		} else {
			fmt.Fprint(w, `{"items":[{"task_id":"T2","batch_no":"B1"}],"total":2,"has_more":false}`)
		}
	}))
	defer pageSrv.Close()
	c := testClient(t, pageSrv.URL)
	tasks, err := c.LoadTasks(context.Background(), "B1", PaginationPage, 1)
	if err != nil || len(tasks) != 2 || tasks[0].TaskID != "T1" || tasks[1].TaskID != "T2" {
		t.Fatalf("页码分页失败：%+v %v", tasks, err)
	}

	// 游标分页：第一页带 next_cursor。
	cursorSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("cursor") == "next1" {
			fmt.Fprint(w, `{"tasks":[{"task_id":"T2","batch_no":"B1"}],"has_more":false}`)
		} else {
			fmt.Fprint(w, `{"tasks":[{"task_id":"T1","batch_no":"B1"}],"next_cursor":"next1","has_more":true}`)
		}
	}))
	defer cursorSrv.Close()
	c = testClient(t, cursorSrv.URL)
	tasks, err = c.LoadTasks(context.Background(), "B1", PaginationCursor, 1)
	if err != nil || len(tasks) != 2 || tasks[1].TaskID != "T2" {
		t.Fatalf("游标分页失败：%+v %v", tasks, err)
	}

	// auto：第一页 only has_more（页码）。
	autoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "2" {
			fmt.Fprint(w, `{"items":[{"task_id":"T2","batch_no":"B1"}],"has_more":false}`)
		} else {
			fmt.Fprint(w, `{"items":[{"task_id":"T1","batch_no":"B1"}],"has_more":true}`)
		}
	}))
	defer autoSrv.Close()
	c = testClient(t, autoSrv.URL)
	tasks, err = c.LoadTasks(context.Background(), "B1", PaginationAuto, 1)
	if err != nil || len(tasks) != 2 {
		t.Fatalf("auto 分页失败：%+v %v", tasks, err)
	}
}

func TestLoadTasks_Errors(t *testing.T) {
	cases := []struct {
		name string
		code int
		want string
		body string
	}{
		{"批次不存在", 404, ErrorCodeBatchNotFound, ""},
		{"未授权", 401, ErrorCodeUnauthorized, `{"err":"no token"}`},
		{"服务错误", 503, ErrorCodeServer, `{"err":"down"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.code)
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			c := testClient(t, srv.URL)
			_, err := c.LoadTasks(context.Background(), "B1", PaginationPage, 10)
			if CodeOf(err) != tc.want {
				t.Fatalf("期望 %s，得到 %v", tc.want, err)
			}
			if tc.code == 404 && !strings.Contains(err.Error(), "该批次在本系统不存在") {
				t.Fatalf("404 文案应含「该批次在本系统不存在」，得到 %v", err)
			}
			if tc.code == 401 && !IsReadOnly(err) {
				t.Fatalf("401 应标记为只读")
			}
		})
	}
}

func TestLoadTasks_OfflineDoesNotClearLocalData(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 直接断开连接模拟不可达。
		hj, ok := w.(http.Hijacker)
		if ok {
			conn, _, _ := hj.Hijack()
			conn.Close()
			return
		}
		w.WriteHeader(500)
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	sink := &fakeTaskSink{}
	c.SetTaskSink(sink)
	_, err := c.LoadTasks(context.Background(), "B1", PaginationPage, 10)
	if CodeOf(err) != ErrorCodeUnreachable {
		t.Fatalf("期望不可达错误，得到 %v", err)
	}
	if sink.calls != 0 {
		t.Fatalf("离线态不得触碰本地仓储（尤其不能清空），calls=%d", sink.calls)
	}
}

func TestRequest_ExponentialBackoffOn5xx(t *testing.T) {
	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attempts, 1)
		w.WriteHeader(500)
	}))
	defer srv.Close()
	c, _ := New(Config{BaseURL: srv.URL, Token: "t", MaxRetries: 3})
	c.sleep = func(time.Duration) {}
	c.baseBackoff = time.Millisecond
	_, err := c.LoadTasks(context.Background(), "B1", PaginationPage, 10)
	if CodeOf(err) != ErrorCodeServer {
		t.Fatalf("期望服务错误，得到 %v", err)
	}
	if got := atomic.LoadInt32(&attempts); got != 4 {
		t.Fatalf("应重试到 4 次（1+3），得到 %d", got)
	}
}

func TestWriteResults_ValidationAndIdempotency(t *testing.T) {
	var posts int32
	var gotHeaders []string
	var gotBody resultRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&posts, 1)
		gotHeaders = append(gotHeaders, r.Header.Get("Idempotency-Key"))
		json.NewDecoder(r.Body).Decode(&gotBody)
		fmt.Fprint(w, `{"receipt_id":"RC-100"}`)
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	sink := &fakeReceiptSink{}
	c.SetReceiptSink(sink)

	bad := validFinding("F1")
	bad.DefectType = ""
	if _, err := c.WriteResults(context.Background(), "B1", "T1", 3, []model.Finding{bad}); CodeOf(err) != ErrorCodeValidation || !strings.Contains(err.Error(), "defect_type") {
		t.Fatalf("缺 defect_type 应报校验错误并指出字段，得到 %v", err)
	}
	noRef := validFinding("F1")
	noRef.EvidenceRefs = nil
	if _, err := c.WriteResults(context.Background(), "B1", "T1", 3, []model.Finding{noRef}); CodeOf(err) != ErrorCodeValidation || !strings.Contains(err.Error(), "evidence_refs") {
		t.Fatalf("空 evidence_refs 应报校验错误，得到 %v", err)
	}

	wantKey := model.IdempotencyKey("B1", "T1", 3)
	r1, err := c.WriteResults(context.Background(), "B1", "T1", 3, []model.Finding{validFinding("F1")})
	if err != nil || r1.ReceiptID != "RC-100" || r1.IdempotencyKey != wantKey {
		t.Fatalf("首次写回失败：%+v %v", r1, err)
	}
	// 重放：同幂等键命中既有回执，不再发 HTTP。
	r2, err := c.WriteResults(context.Background(), "B1", "T1", 3, []model.Finding{validFinding("F1")})
	if err != nil || r2.ReceiptID != "RC-100" {
		t.Fatalf("重放应返回原回执：%+v %v", r2, err)
	}
	if got := atomic.LoadInt32(&posts); got != 1 {
		t.Fatalf("重放不应产生第二次 HTTP，posts=%d", got)
	}
	if len(gotHeaders) != 1 || gotHeaders[0] != wantKey {
		t.Fatalf("Idempotency-Key 头错误：%v", gotHeaders)
	}
	if sink.saves != 1 {
		t.Fatalf("回执应只保存一次，saves=%d", sink.saves)
	}
	// 白名单：确认人字段不应出现在请求体。
	raw, _ := json.Marshal(gotBody)
	if strings.Contains(string(raw), "confirmed_by") || strings.Contains(string(raw), "model_meta") {
		t.Fatalf("请求体含非白名单字段：%s", raw)
	}
}

func TestUpdateStatus_ReceiptBinding(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch {
			t.Errorf("应为 PATCH，得到 %s", r.Method)
		}
		if !strings.Contains(r.URL.Path, "/api/v1/inspection-tasks/T1/status") {
			t.Errorf("状态端点路径错误：%s", r.URL.Path)
		}
		var b statusRequest
		json.NewDecoder(r.Body).Decode(&b)
		if b.Status != model.StateClosed.String() || b.IdempotencyKey != model.IdempotencyKey("B1", "T1", 1) {
			t.Errorf("状态请求体错误：%+v", b)
		}
		fmt.Fprint(w, `{"receipt_id":"RC-200"}`)
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	sink := &fakeReceiptSink{}
	c.SetReceiptSink(sink)
	r, err := c.UpdateStatus(context.Background(), "B1", "T1", 1, model.StateClosed)
	if err != nil || r.ReceiptID != "RC-200" || r.Revision != 1 {
		t.Fatalf("状态写回失败：%+v %v", r, err)
	}
	if existing, ok := sink.ReceiptByIdempotencyKey(context.Background(), model.IdempotencyKey("B1", "T1", 1)); !ok || existing.ReceiptID != "RC-200" {
		t.Fatalf("回执与幂等键未绑定")
	}
}
