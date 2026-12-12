package audit

import (
	"testing"
	"time"

	"qc-inspection-task-supervision/internal/model"
)

func complete() model.AuditEntry {
	return model.AuditEntry{
		AuditID:        "A000001",
		BatchNo:        "批次甲",
		TaskID:         "ZD-01",
		OccurredAt:     time.Date(2026, 11, 16, 9, 0, 0, 0, time.FixedZone("CST", 8*3600)),
		Actor:          model.Actor{OperatorID: "E1024", OperatorName: "督查专员", Role: "质控科"},
		Action:         "状态推进",
		From:           model.StateIssued,
		To:             model.StateDispatched,
		Detail:         "派发事件推进状态",
		IdempotencyKey: "idem-key",
		ReceiptID:      "R-001",
		CatalogVersion: "v2",
	}
}

func TestValidateComplete(t *testing.T) {
	if err := Validate(complete()); err != nil {
		t.Fatalf("完整审计条目应通过校验：%v", err)
	}
}

func TestValidateMissingFourElements(t *testing.T) {
	tests := []struct {
		name string
		mut  func(*model.AuditEntry)
		code string
	}{
		{"缺人员", func(a *model.AuditEntry) { a.Actor = model.Actor{} }, CodeMissingActor},
		{"缺时间", func(a *model.AuditEntry) { a.OccurredAt = time.Time{} }, CodeMissingTime},
		{"缺内容", func(a *model.AuditEntry) { a.Detail = "" }, CodeMissingContent},
		{"缺前后状态", func(a *model.AuditEntry) { a.To = "" }, CodeMissingTransition},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := complete()
			tc.mut(&a)
			err := Validate(a)
			if err == nil {
				t.Fatal("缺要素应被拒绝")
			}
			if got := ErrorCode(err); got != tc.code {
				t.Fatalf("错误码期望 %s，实际 %s", tc.code, got)
			}
		})
	}
}

func TestCanLinkSixItems(t *testing.T) {
	a := complete()
	if !CanLink(a) {
		t.Fatalf("六项齐全应可回指，缺失项：%v", MissingLinks(a))
	}
	// 逐项缺失都应使回指检查失败。
	for _, mut := range []func(*model.AuditEntry){
		func(a *model.AuditEntry) { a.Actor = model.Actor{} },
		func(a *model.AuditEntry) { a.OccurredAt = time.Time{} },
		func(a *model.AuditEntry) { a.To = "" },
		func(a *model.AuditEntry) { a.IdempotencyKey = "" },
		func(a *model.AuditEntry) { a.ReceiptID = "" },
		func(a *model.AuditEntry) { a.CatalogVersion = "" },
	} {
		b := complete()
		mut(&b)
		if CanLink(b) {
			t.Fatalf("六项之一缺失仍判定可回指：%v", MissingLinks(b))
		}
	}
}

func TestDescribe(t *testing.T) {
	a := complete()
	if got := Describe(a); got != "AUDIT_OK" {
		t.Fatalf("完整条目期望 AUDIT_OK，实际 %s", got)
	}
	a.Actor = model.Actor{}
	if got := Describe(a); got[:len(CodeMissingActor)] != CodeMissingActor {
		t.Fatalf("缺人员期望以错误码开头，实际 %s", got)
	}
}
