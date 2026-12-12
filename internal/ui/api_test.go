package ui

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"
)

func apiTestHandler(t *testing.T) http.Handler {
	t.Helper()
	h, err := HandlerWithProvider(nil)
	if err != nil {
		t.Fatalf("构造处理器失败：%v", err)
	}
	return h
}

func apiGet(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func apiPost(t *testing.T, h http.Handler, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(rec, req)
	return rec
}

func TestSnapshotEndpointIsReadOnlyAndFull(t *testing.T) {
	h := apiTestHandler(t)
	rec := apiGet(t, h, "/api/snapshot")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/snapshot 状态码 = %d", rec.Code)
	}
	var snap Snapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatalf("快照不是合法 JSON：%v", err)
	}
	if snap.BatchNo != "示例批次" || len(snap.Tasks) != 8 {
		t.Fatalf("快照内容不对：批次 %q，检查单 %d 张", snap.BatchNo, len(snap.Tasks))
	}
	if len(snap.Findings) == 0 {
		t.Fatal("快照没有待确认结论")
	}
	for _, f := range snap.Findings {
		if f.ReviewStatus != "待人工确认" {
			t.Errorf("结论 %s 的复核状态 = %q，期望待人工确认", f.FindingID, f.ReviewStatus)
		}
	}
	if len(snap.UrgeDrafts) != 2 {
		t.Errorf("催办草稿条数 = %d，期望 2", len(snap.UrgeDrafts))
	}

	// 只读接口不接受写方法。
	writeRec := httptest.NewRecorder()
	h.ServeHTTP(writeRec, httptest.NewRequest(http.MethodPost, "/api/snapshot", nil))
	if writeRec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /api/snapshot 状态码 = %d，期望 405", writeRec.Code)
	}
}

func TestConfirmGateRejectsUnconfirmedWithoutWritingBack(t *testing.T) {
	h := apiTestHandler(t)
	body := `{"finding_ids":["F-ZD-示例-02-CS18-07-1"],"confirmed":false,"confirmed_by":"E1024"}`
	rec := apiPost(t, h, "/api/confirm", body)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("未确认提交状态码 = %d，期望 422", rec.Code)
	}
	var result ConfirmResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.ErrorCode != ErrCodeNotConfirmed {
		t.Errorf("错误码 = %q，期望 %q", result.ErrorCode, ErrCodeNotConfirmed)
	}

	// 闸门未放行：快照里的结论不得出现回执号 / 确认人。
	snapRec := apiGet(t, h, "/api/snapshot")
	var snap Snapshot
	_ = json.Unmarshal(snapRec.Body.Bytes(), &snap)
	for _, f := range snap.Findings {
		if f.ConfirmedBy != "" || f.ReceiptID != "" {
			t.Fatalf("未确认却产生了写回痕迹：%+v", f)
		}
	}
}

func TestConfirmGateNeedsOperator(t *testing.T) {
	h := apiTestHandler(t)
	body := `{"finding_ids":["F-ZD-示例-02-CS18-07-1"],"confirmed":true,"confirmed_by":""}`
	rec := apiPost(t, h, "/api/confirm", body)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("缺工号提交状态码 = %d，期望 422", rec.Code)
	}
	var result ConfirmResult
	_ = json.Unmarshal(rec.Body.Bytes(), &result)
	if result.ErrorCode != ErrCodeNoOperator {
		t.Errorf("错误码 = %q，期望 %q", result.ErrorCode, ErrCodeNoOperator)
	}
}

func TestConfirmIsIdempotentAndWritesReceipt(t *testing.T) {
	h := apiTestHandler(t)
	body := `{"finding_ids":["F-ZD-示例-02-CS18-07-1"],"confirmed":true,"confirmed_by":"E1024","idempotency_key":"demo-key-1"}`
	first := apiPost(t, h, "/api/confirm", body)
	if first.Code != http.StatusOK {
		t.Fatalf("首次确认状态码 = %d，响应 %s", first.Code, first.Body.String())
	}
	var one ConfirmResult
	if err := json.Unmarshal(first.Body.Bytes(), &one); err != nil {
		t.Fatal(err)
	}
	if one.ReceiptID == "" || one.Duplicate {
		t.Fatalf("首次确认结果不对：%+v", one)
	}

	second := apiPost(t, h, "/api/confirm", body)
	var two ConfirmResult
	if err := json.Unmarshal(second.Body.Bytes(), &two); err != nil {
		t.Fatal(err)
	}
	if !two.Duplicate || two.ReceiptID != one.ReceiptID {
		t.Fatalf("重复提交应返回同一回执：%+v vs %+v", one, two)
	}

	snapRec := apiGet(t, h, "/api/snapshot")
	var snap Snapshot
	_ = json.Unmarshal(snapRec.Body.Bytes(), &snap)
	confirmed := 0
	for _, f := range snap.Findings {
		if f.FindingID == "F-ZD-示例-02-CS18-07-1" {
			confirmed++
			if f.ConfirmedBy != "E1024" || f.ReceiptID != one.ReceiptID {
				t.Errorf("确认后快照未落确认人与回执：%+v", f)
			}
		}
	}
	if confirmed != 1 {
		t.Errorf("确认结果写回条数 = %d，期望 1", confirmed)
	}
}

func TestExportEndpointReturnsOpenableXLSX(t *testing.T) {
	h := apiTestHandler(t)
	rec := apiGet(t, h, "/api/export")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/export 状态码 = %d", rec.Code)
	}
	if !bytes.HasPrefix(rec.Body.Bytes(), []byte("PK")) {
		t.Fatal("导出响应不是 xlsx（zip）文件")
	}
	f, err := excelize.OpenReader(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("导出的 xlsx 打不开：%v", err)
	}
	defer f.Close()
	rows, err := f.GetRows(SheetProgressForTest())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 9 { // 表头 + 8 张检查单
		t.Fatalf("导出行数 = %d，期望 9", len(rows))
	}
	if strings.Join(rows[0], ",") != strings.Join([]string{"批次号", "检查单号", "科室", "状态", "超期天数", "条款出处", "回执号"}, ",") {
		t.Errorf("进度表列头不对：%v", rows[0])
	}
}

// 避免测试包 import export 常量造成循环依赖，这里直接写字面量。
func SheetProgressForTest() string { return "本批督查进度表" }
