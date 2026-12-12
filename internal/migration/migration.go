// Package migration 把检查项口径从旧版本迁到新版本，并留下告警与降级痕迹。
//
// 本包只用自己包内类型与 model 类型，不依赖 clause / engine，可独立测试与复用。
package migration

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"qc-inspection-task-supervision/internal/model"
)

// TrackedTask 把检查单与当前状态绑在一起；状态属于引擎视图，
// 本包只用 model 类型表达，不 import engine。
type TrackedTask struct {
	Task     model.InspectionTask
	State    model.State
	Findings []model.Finding
}

// Item 是迁移算子处理的检查项定义。
type Item struct {
	Code             string
	Name             string
	ClauseRef        string
	ClauseText       string
	EvidenceRequired []string
}

// Catalog 是一个版本的检查项口径表（按 code 索引）。
type Catalog struct {
	Version string
	Items   map[string]Item
}

// NewCatalog 构造口径表。
func NewCatalog(version string, items ...Item) Catalog {
	c := Catalog{Version: version, Items: map[string]Item{}}
	for _, it := range items {
		c.Items[it.Code] = it
	}
	return c
}

// Warning 是口径已变更告警（四项齐备）。
type Warning struct {
	OldVersion    string
	NewVersion    string
	AffectedDocs  int
	ChangedFields []string
	BatchNo       string
	OccurredAt    time.Time
}

// Line 输出结构化告警行，便于日志采集。
func (w Warning) Line() string {
	fields := strings.Join(w.ChangedFields, ",")
	return fmt.Sprintf(`qc_migration_warning{batch_no=%q,old_version=%q,new_version=%q} affected_docs=%d changed_fields=%q`,
		labelValue(w.BatchNo), labelValue(w.OldVersion), labelValue(w.NewVersion), w.AffectedDocs, labelValue(fields))
}

// ToAudit 把告警落进审计链（只增不改）。
func (w Warning) ToAudit() model.AuditEntry {
	return model.AuditEntry{
		BatchNo: w.BatchNo, OccurredAt: w.OccurredAt,
		Actor:  model.Actor{OperatorID: "system", OperatorName: "口径迁移", Role: "系统"},
		Action: "口径已变更", From: model.State(""), To: model.State(""),
		Detail: fmt.Sprintf("旧版本 %s → 新版本 %s，受影响单据 %d，变更字段 %s",
			w.OldVersion, w.NewVersion, w.AffectedDocs, strings.Join(w.ChangedFields, "、")),
		CatalogVersion: w.NewVersion,
	}
}

func labelValue(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return s
}

// MigrateTask 逐键搬移检查项定义：
//   - 新口径中已有且值相同的键视为「已迁移」，不覆盖；
//   - 新口径中已有但值不同的键逐字段搬移；
//   - 新口径已废弃的键从单据上删除（历史结论不动）。
//
// 迁移是幂等的：同一单据迁移两次结果一致。
func MigrateTask(t model.InspectionTask, oldCat, newCat Catalog) (model.InspectionTask, []string, error) {
	if strings.TrimSpace(newCat.Version) == "" {
		return t, nil, Failure{Code: FailureVersionParse, Reason: "新口径版本号为空",
			OldVersion: oldCat.Version, NewVersion: newCat.Version, BatchNo: t.BatchNo, TaskID: t.TaskID}
	}
	if t.CatalogVersion == newCat.Version {
		return t, nil, nil // 已迁移过的单据直接跳过，保留既有结论与人工修改。
	}

	out := t
	out.CheckItems = nil
	var changed []string
	for _, item := range t.CheckItems {
		newItem, ok := newCat.Items[item.Code]
		if !ok {
			// 废弃键：从单据移除，历史结论按版本保留（本函数不碰 findings）。
			changed = append(changed, "删除废弃键:"+item.Code)
			continue
		}
		converted := Item{Code: newItem.Code, Name: newItem.Name, ClauseRef: newItem.ClauseRef,
			ClauseText: newItem.ClauseText, EvidenceRequired: append([]string{}, newItem.EvidenceRequired...)}
		if sameItem(toItem(item), converted) {
			// 已迁移键不覆盖。
			out.CheckItems = append(out.CheckItems, item)
			continue
		}
		out.CheckItems = append(out.CheckItems, model.CheckItem{
			Code: converted.Code, Name: converted.Name, ClauseRef: converted.ClauseRef,
			ClauseText: converted.ClauseText, EvidenceRequired: converted.EvidenceRequired,
		})
		changed = append(changed, "搬移:"+item.Code)
	}
	// 新口径新增的键也搬进来。
	var existing = map[string]bool{}
	for _, it := range out.CheckItems {
		existing[it.Code] = true
	}
	var added []string
	for code := range newCat.Items {
		added = append(added, code)
	}
	sort.Strings(added)
	for _, code := range added {
		if existing[code] {
			continue
		}
		it := newCat.Items[code]
		out.CheckItems = append(out.CheckItems, model.CheckItem{
			Code: it.Code, Name: it.Name, ClauseRef: it.ClauseRef,
			ClauseText: it.ClauseText, EvidenceRequired: append([]string{}, it.EvidenceRequired...),
		})
		changed = append(changed, "新增:"+code)
	}
	out.CatalogVersion = newCat.Version
	sort.Slice(out.CheckItems, func(i, j int) bool { return out.CheckItems[i].Code < out.CheckItems[j].Code })
	sort.Strings(changed)
	return out, changed, nil
}

func toItem(c model.CheckItem) Item {
	return Item{Code: c.Code, Name: c.Name, ClauseRef: c.ClauseRef,
		ClauseText: c.ClauseText, EvidenceRequired: c.EvidenceRequired}
}

func sameItem(a, b Item) bool {
	return a.Code == b.Code && a.Name == b.Name && a.ClauseRef == b.ClauseRef &&
		a.ClauseText == b.ClauseText && strings.Join(a.EvidenceRequired, "|") == strings.Join(b.EvidenceRequired, "|")
}

// MigrateBatch 迁移一批单据并汇总一条告警。
func MigrateBatch(tasks []model.InspectionTask, oldCat, newCat Catalog) ([]model.InspectionTask, Warning, []Failure) {
	var out []model.InspectionTask
	var changed []string
	var failures []Failure
	affected := 0
	for _, t := range tasks {
		migrated, fields, err := MigrateTask(t, oldCat, newCat)
		if err != nil {
			failures = append(failures, asFailure(err))
			out = append(out, t) // 降级：沿用旧口径，不阻断批次。
			continue
		}
		out = append(out, migrated)
		if len(fields) > 0 {
			affected++
		}
		changed = append(changed, fields...)
	}
	sort.Strings(changed)
	changed = dedupe(changed)
	w := Warning{OldVersion: oldCat.Version, NewVersion: newCat.Version,
		AffectedDocs: affected, ChangedFields: changed, OccurredAt: time.Now()}
	if len(tasks) > 0 {
		w.BatchNo = tasks[0].BatchNo
	}
	return out, w, failures
}

func dedupe(in []string) []string {
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, s := range in {
		if seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// 四类迁移失败稳定错误码。
const (
	FailureMissingRequired = "MIGRATION_MISSING_REQUIRED"
	FailureCatalogLoad     = "MIGRATION_CATALOG_LOAD"
	FailureVersionParse    = "MIGRATION_VERSION_PARSE"
	FailureTypeConflict    = "MIGRATION_TYPE_CONFLICT"
)

const FallbackMark = "迁移失败 · 沿用旧口径"

// Failure 是带稳定错误码的迁移失败。
type Failure struct {
	Code       string
	Reason     string
	BatchNo    string
	TaskID     string
	OldVersion string
	NewVersion string
}

func (f Failure) Error() string { return f.Code + ": " + f.Reason }

func asFailure(err error) Failure {
	if f, ok := err.(Failure); ok {
		return f
	}
	return Failure{Code: FailureCatalogLoad, Reason: err.Error()}
}

// Result 是降级迁移的结果：无论成功失败都返回可继续运行的单据。
type Result struct {
	Task     model.InspectionTask
	Fallback bool
	Reason   string
	Code     string
	Audit    model.AuditEntry
	Changed  []string
}

// ValidateCatalog 校验新口径的四类失败：缺必填字段、条款库加载失败、版本不可解析、字段类型冲突。
func ValidateCatalog(newCat Catalog, loadErr error) []Failure {
	var failures []Failure
	if loadErr != nil {
		failures = append(failures, Failure{Code: FailureCatalogLoad, Reason: loadErr.Error(), NewVersion: newCat.Version})
	}
	if strings.TrimSpace(newCat.Version) == "" {
		failures = append(failures, Failure{Code: FailureVersionParse, Reason: "版本号为空", NewVersion: newCat.Version})
	} else {
		parts := strings.Split(newCat.Version, ".")
		for _, p := range parts {
			if p == "" {
				failures = append(failures, Failure{Code: FailureVersionParse,
					Reason: "版本号含空段：" + newCat.Version, NewVersion: newCat.Version})
				break
			}
		}
	}
	var codes []string
	for code := range newCat.Items {
		codes = append(codes, code)
	}
	sort.Strings(codes)
	for _, code := range codes {
		item := newCat.Items[code]
		if item.Code == "" || item.ClauseRef == "" || item.ClauseText == "" {
			failures = append(failures, Failure{Code: FailureMissingRequired,
				Reason: "检查项 " + code + " 缺必填字段", NewVersion: newCat.Version, TaskID: item.Code})
		}
		// 字段类型冲突：code 与键不一致（模拟对端字段错位）。
		if item.Code != code {
			failures = append(failures, Failure{Code: FailureTypeConflict,
				Reason:     fmt.Sprintf("检查项键 %q 与内部 code %q 不一致", code, item.Code),
				NewVersion: newCat.Version, TaskID: code})
		}
	}
	return failures
}

// MigrateWithFallback 迁移失败时沿用旧口径继续运行，并产出可落审计的失败条目。
func MigrateWithFallback(t model.InspectionTask, oldCat, newCat Catalog, loadErr error) Result {
	if failures := ValidateCatalog(newCat, loadErr); len(failures) > 0 {
		f := failures[0]
		f.BatchNo, f.TaskID = t.BatchNo, t.TaskID
		f.OldVersion = oldCat.Version
		return Result{Task: markFallback(t), Fallback: true, Reason: f.Reason, Code: f.Code,
			Audit: failureAudit(f)}
	}
	migrated, changed, err := MigrateTask(t, oldCat, newCat)
	if err != nil {
		f := asFailure(err)
		f.BatchNo, f.TaskID = t.BatchNo, t.TaskID
		f.OldVersion = oldCat.Version
		return Result{Task: markFallback(t), Fallback: true, Reason: f.Reason, Code: f.Code,
			Audit: failureAudit(f)}
	}
	return Result{Task: migrated, Changed: changed}
}

// markFallback 在单据上记降级标记，不改动状态与结论。
func markFallback(t model.InspectionTask) model.InspectionTask {
	t.PolicyVersion = FallbackMark
	return t
}

func failureAudit(f Failure) model.AuditEntry {
	return model.AuditEntry{
		BatchNo: f.BatchNo, TaskID: f.TaskID, OccurredAt: time.Now(),
		Actor:  model.Actor{OperatorID: "system", OperatorName: "口径迁移", Role: "系统"},
		Action: "迁移失败降级", From: model.State(""), To: model.State(""),
		Detail: fmt.Sprintf("%s（%s）：%s，沿用旧口径 %s，批次继续", f.Code, f.Reason,
			f.NewVersion, f.OldVersion),
		ErrorCode: f.Code, CatalogVersion: f.OldVersion,
	}
}

// ItemValidator 是重算后校验接口，由上层注入（与 clause 解耦）。
type ItemValidator interface {
	Validate(item model.CheckItem) error
}

// ChangeEvent 是口径变更事件（含变更前后版本与受影响单据数）。
type ChangeEvent struct {
	BatchNo      string
	OldVersion   string
	NewVersion   string
	AffectedDocs int
	OccurredAt   time.Time
}

// ToAudit 把变更事件落审计。
func (e ChangeEvent) ToAudit() model.AuditEntry {
	return model.AuditEntry{
		BatchNo: e.BatchNo, OccurredAt: e.OccurredAt,
		Actor:  model.Actor{OperatorID: "system", OperatorName: "口径变更", Role: "系统"},
		Action: "口径变更重算", From: model.State(""), To: model.State(""),
		Detail:         fmt.Sprintf("口径 %s → %s，重算未闭环单据 %d 张", e.OldVersion, e.NewVersion, e.AffectedDocs),
		CatalogVersion: e.NewVersion,
	}
}

// RecalculateResult 是运行中口径变更的重算结果。
type RecalculateResult struct {
	Recalculated  []TrackedTask
	Untouched     []TrackedTask
	Unprocessable []TrackedTask
	Event         ChangeEvent
}

// IsOpen 判断是否未闭环（已关闭 / 已撤回不动）。
func IsOpen(s model.State) bool {
	return s != model.StateClosed && s != model.StateWithdrawn
}

// Recalculate 运行中变更只重算未闭环单；重算后校验不通过的单进入「不可处理」集合。
func Recalculate(tasks []TrackedTask, oldCat, newCat Catalog, v ItemValidator, when time.Time) RecalculateResult {
	res := RecalculateResult{Event: ChangeEvent{
		OldVersion: oldCat.Version, NewVersion: newCat.Version, OccurredAt: when,
	}}
	for _, t := range tasks {
		if len(tasks) > 0 && res.Event.BatchNo == "" {
			res.Event.BatchNo = t.Task.BatchNo
		}
		if !IsOpen(t.State) {
			res.Untouched = append(res.Untouched, t)
			continue
		}
		migrated, _, err := MigrateTask(t.Task, oldCat, newCat)
		if err != nil {
			res.Unprocessable = append(res.Unprocessable, t)
			continue
		}
		bad := false
		if v != nil {
			for _, item := range migrated.CheckItems {
				if err := v.Validate(item); err != nil {
					bad = true
					break
				}
			}
		}
		if bad {
			t.Task = migrated
			res.Unprocessable = append(res.Unprocessable, t)
			continue
		}
		t.Task = migrated
		res.Recalculated = append(res.Recalculated, t)
	}
	res.Event.AffectedDocs = len(res.Recalculated)
	return res
}

// KeepHistory 合并新旧口径下的结论：按 finding_id + catalog_version 区分，
// 旧结论不被新结论覆盖，两者可按版本分别取回。
func KeepHistory(oldFindings, newFindings []model.Finding) []model.Finding {
	index := map[string]model.Finding{}
	var order []string
	add := func(f model.Finding) {
		key := f.FindingID + "\x00" + f.CatalogVersion
		if _, exists := index[key]; exists {
			return
		}
		index[key] = f
		order = append(order, key)
	}
	for _, f := range oldFindings {
		add(f)
	}
	for _, f := range newFindings {
		add(f)
	}
	sort.Strings(order)
	out := make([]model.Finding, 0, len(order))
	for _, key := range order {
		out = append(out, index[key])
	}
	return out
}
