package migration

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"qc-inspection-task-supervision/internal/model"
)

func oldCatalog() Catalog {
	return NewCatalog("v1",
		Item{Code: "A", Name: "旧A", ClauseRef: "CS18-01-1", ClauseText: "旧正文A"},
		Item{Code: "B", Name: "旧B", ClauseRef: "CS18-01-2", ClauseText: "旧正文B"},
		Item{Code: "C", Name: "废弃C", ClauseRef: "CS18-01-3", ClauseText: "旧正文C"},
	)
}

func newCatalog() Catalog {
	return NewCatalog("v2",
		Item{Code: "A", Name: "新A", ClauseRef: "CS18-01-1", ClauseText: "新正文A"},
		Item{Code: "B", Name: "新B", ClauseRef: "CS18-01-2", ClauseText: "新正文B"},
		Item{Code: "D", Name: "新增D", ClauseRef: "CS18-01-4", ClauseText: "新正文D"},
	)
}

func oldTask() model.InspectionTask {
	return model.InspectionTask{
		BatchNo: "批次甲", TaskID: "ZD-01", CatalogVersion: "v1",
		CheckItems: []model.CheckItem{
			{Code: "A", Name: "旧A", ClauseRef: "CS18-01-1", ClauseText: "旧正文A"},
			{Code: "B", Name: "旧B", ClauseRef: "CS18-01-2", ClauseText: "旧正文B"},
			{Code: "C", Name: "废弃C", ClauseRef: "CS18-01-3", ClauseText: "旧正文C"},
		},
	}
}

func TestMigrateTaskMovesKeys(t *testing.T) {
	got, changed, err := MigrateTask(oldTask(), oldCatalog(), newCatalog())
	if err != nil {
		t.Fatal(err)
	}
	if got.CatalogVersion != "v2" || len(got.CheckItems) != 3 {
		t.Fatalf("迁移后版本或检查项数错误：%+v", got)
	}
	byCode := map[string]model.CheckItem{}
	for _, it := range got.CheckItems {
		byCode[it.Code] = it
	}
	if byCode["A"].Name != "新A" || byCode["B"].Name != "新B" {
		t.Fatalf("逐键搬移失败：%+v", byCode)
	}
	if _, ok := byCode["C"]; ok {
		t.Fatal("废弃键 C 应从单据移除")
	}
	if byCode["D"].Name != "新增D" {
		t.Fatal("新口径新增键应搬入")
	}
	joined := strings.Join(changed, ",")
	if !strings.Contains(joined, "删除废弃键:C") || !strings.Contains(joined, "新增:D") {
		t.Fatalf("变更字段清单不完整：%v", changed)
	}
}

func TestMigrateTaskIdempotentAndNoOverwrite(t *testing.T) {
	first, _, err := MigrateTask(oldTask(), oldCatalog(), newCatalog())
	if err != nil {
		t.Fatal(err)
	}
	second, changed, err := MigrateTask(first, newCatalog(), newCatalog())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, second) || len(changed) != 0 {
		t.Fatalf("重复迁移应幂等且不覆盖已迁移键：%+v vs %+v / %v", first, second, changed)
	}
}

func TestMigrateBatchWarning(t *testing.T) {
	tasks := []model.InspectionTask{oldTask(), oldTask()}
	tasks[1].TaskID = "ZD-02"
	out, warning, failures := MigrateBatch(tasks, oldCatalog(), newCatalog())
	if len(failures) != 0 || len(out) != 2 {
		t.Fatalf("迁移批次不应失败：%v", failures)
	}
	if warning.OldVersion != "v1" || warning.NewVersion != "v2" ||
		warning.AffectedDocs != 2 || len(warning.ChangedFields) == 0 {
		t.Fatalf("告警四项不齐：%+v", warning)
	}
	if !strings.Contains(warning.Line(), "affected_docs=2") {
		t.Fatalf("告警行格式错误：%s", warning.Line())
	}
	a := warning.ToAudit()
	if a.Action != "口径已变更" || !strings.Contains(a.Detail, "v1") ||
		!strings.Contains(a.Detail, "v2") || a.CatalogVersion != "v2" {
		t.Fatalf("告警审计字段错误：%+v", a)
	}
}

func TestFourFailureCategoriesDegradeWithoutBlocking(t *testing.T) {
	base := newCatalog()
	missing := NewCatalog("v2", Item{Code: "A", Name: "缺依据", ClauseRef: "", ClauseText: "正文"})
	badVersion := NewCatalog("v..2", Item{Code: "A", Name: "A", ClauseRef: "R", ClauseText: "T"})
	typeConflict := Catalog{Version: "v2", Items: map[string]Item{
		"A": {Code: "OTHER", Name: "A", ClauseRef: "R", ClauseText: "T"},
	}}

	cases := []struct {
		name string
		cat  Catalog
		load error
		code string
	}{
		{"新口径缺必填字段", missing, nil, FailureMissingRequired},
		{"条款库加载失败", base, errors.New("catalog file missing"), FailureCatalogLoad},
		{"版本号不可解析", badVersion, nil, FailureVersionParse},
		{"字段类型冲突", typeConflict, nil, FailureTypeConflict},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := MigrateWithFallback(oldTask(), oldCatalog(), tc.cat, tc.load)
			if !r.Fallback || r.Code != tc.code {
				t.Fatalf("期望降级 %s，实际 fallback=%v code=%s reason=%s", tc.code, r.Fallback, r.Code, r.Reason)
			}
			if r.Task.PolicyVersion != FallbackMark || r.Task.CatalogVersion != "v1" {
				t.Fatalf("降级应保留旧口径与版本：%+v", r.Task)
			}
			if r.Audit.ErrorCode != tc.code || !strings.Contains(r.Audit.Detail, "批次继续") {
				t.Fatalf("失败原因应落审计且不阻断批次：%+v", r.Audit)
			}
		})
	}
}

type basicValidator struct{}

func (basicValidator) Validate(item model.CheckItem) error {
	if item.Code == "" || item.ClauseRef == "" || item.ClauseText == "" {
		return errors.New("检查项必填字段缺失")
	}
	return nil
}

func TestRecalculateOnlyOpenTasks(t *testing.T) {
	tasks := []TrackedTask{}
	for i, state := range []model.State{
		model.StateIssued, model.StateDispatched, model.StateExecuting,
		model.StatePendingReview, model.StateOverdue, model.StateClosed, model.StateWithdrawn,
	} {
		tk := oldTask()
		tk.TaskID = string(rune('A' + i))
		tasks = append(tasks, TrackedTask{Task: tk, State: state})
	}
	when := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	res := Recalculate(tasks, oldCatalog(), newCatalog(), basicValidator{}, when)
	if len(res.Recalculated) != 5 || len(res.Untouched) != 2 || len(res.Unprocessable) != 0 {
		t.Fatalf("重算范围错误：重算 %d / 不动 %d / 不可处理 %d",
			len(res.Recalculated), len(res.Untouched), len(res.Unprocessable))
	}
	for _, tk := range res.Untouched {
		if IsOpen(tk.State) {
			t.Fatalf("已闭环单不应被重算：%+v", tk)
		}
	}
	if res.Event.AffectedDocs != 5 || res.Event.OldVersion != "v1" || res.Event.NewVersion != "v2" {
		t.Fatalf("变更事件字段错误：%+v", res.Event)
	}
	a := res.Event.ToAudit()
	if !strings.Contains(a.Detail, "v1") || !strings.Contains(a.Detail, "v2") {
		t.Fatalf("变更事件审计应含前后版本：%+v", a)
	}
}

func TestRecalculateFailedValidationGoesUnprocessable(t *testing.T) {
	bad := NewCatalog("v2", Item{Code: "A", Name: "A", ClauseRef: "", ClauseText: ""})
	when := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	res := Recalculate([]TrackedTask{{Task: oldTask(), State: model.StateExecuting}}, oldCatalog(), bad, basicValidator{}, when)
	if len(res.Unprocessable) != 1 || len(res.Recalculated) != 0 {
		t.Fatalf("重算校验失败应入不可处理集合：%+v", res)
	}
}

func TestKeepHistoryByCatalogVersion(t *testing.T) {
	old := model.Finding{FindingID: "F-1", CatalogVersion: "v1", DefectType: "旧结论"}
	conflict := model.Finding{FindingID: "F-1", CatalogVersion: "v1", DefectType: "不应覆盖"}
	newer := model.Finding{FindingID: "F-1", CatalogVersion: "v2", DefectType: "新结论"}
	out := KeepHistory([]model.Finding{old}, []model.Finding{conflict, newer})
	if len(out) != 2 {
		t.Fatalf("新旧口径结论应并存，实际 %d 条", len(out))
	}
	if out[0].DefectType != "旧结论" || out[0].CatalogVersion != "v1" {
		t.Fatalf("旧结论被覆盖：%+v", out[0])
	}
	if out[1].DefectType != "新结论" || out[1].CatalogVersion != "v2" {
		t.Fatalf("新结论不可按版本取回：%+v", out[1])
	}
}
