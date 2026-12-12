package engine

import (
	"strings"

	"qc-inspection-task-supervision/internal/clause"
	"qc-inspection-task-supervision/internal/model"
)

// Assembler 把 TaskSpec 装配成检查任务实例。
type Assembler struct {
	Catalog CatalogRegistry
	Depts   DeptDictionary
}

// Assemble 用默认装配器校验并装配一个检查任务实例。
func Assemble(spec TaskSpec) (model.InspectionTask, error) {
	return DefaultAssembler().Assemble(spec)
}

// NewAssembler 用给定的口径登记视图与科室字典构造装配器。
func NewAssembler(c CatalogRegistry, d DeptDictionary) *Assembler {
	return &Assembler{Catalog: c, Depts: d}
}

// DefaultAssembler 使用真实条款库版本登记构造装配器；
// 未接入 HIS 字典时只校验科室编码非空，接入后由 DeptSet 严格校验。
func DefaultAssembler() *Assembler {
	cat, err := clause.Load()
	catalog := NewCatalogSet("CS2021.1", "CS2022.1", "CS2024.1")
	if err == nil && cat.CatalogVersion() != "" {
		catalog.Add(cat.CatalogVersion())
	}
	return NewAssembler(catalog, &DeptSet{AllowAnyNonEmpty: true})
}

// Assemble 校验并装配一个检查任务实例。
//
// 不产出半成品：缺字段、口径未登记、科室字典缺失分别返回稳定错误码。
func (a *Assembler) Assemble(spec TaskSpec) (model.InspectionTask, error) {
	var missing []string
	if strings.TrimSpace(spec.BatchNo) == "" {
		missing = append(missing, "batch_no")
	}
	if strings.TrimSpace(spec.TaskID) == "" {
		missing = append(missing, "task_id")
	}
	if len(spec.CheckItems) == 0 {
		missing = append(missing, "check_items")
	}
	if spec.Deadline.IsZero() {
		missing = append(missing, "deadline")
	}
	if strings.TrimSpace(spec.DeptCode) == "" {
		missing = append(missing, "dept_code")
	}
	if strings.TrimSpace(spec.CatalogVersion) == "" {
		missing = append(missing, "catalog_version")
	}
	if spec.Revision <= 0 {
		missing = append(missing, "revision")
	}
	if len(missing) > 0 {
		return model.InspectionTask{}, &SpecError{
			Code:    SpecCodeMissingField,
			Message: "缺少：" + strings.Join(missing, ", "),
		}
	}

	if a == nil || a.Catalog == nil || !a.Catalog.HasVersion(spec.CatalogVersion) {
		return model.InspectionTask{}, &SpecError{
			Code:    SpecCodeCatalogAbsent,
			Message: "口径版本 " + spec.CatalogVersion + " 未登记",
		}
	}
	if a.Depts == nil || !a.Depts.HasDept(spec.DeptCode) {
		return model.InspectionTask{}, &SpecError{
			Code:    SpecCodeDeptAbsent,
			Message: "科室字典中无 " + spec.DeptCode,
		}
	}

	mode := spec.EvidenceMode
	if mode == "" {
		mode = model.EvidenceReport
	}
	issuedAt := spec.IssuedAt
	if issuedAt.IsZero() {
		issuedAt = spec.Deadline.AddDate(0, 0, -7)
	}
	return model.InspectionTask{
		BatchNo:        spec.BatchNo,
		TaskID:         spec.TaskID,
		CheckItems:     append([]model.CheckItem{}, spec.CheckItems...),
		EvidenceMode:   mode,
		Deadline:       spec.Deadline,
		DeptCode:       spec.DeptCode,
		DeptName:       spec.DeptName,
		CatalogVersion: spec.CatalogVersion,
		PolicyVersion:  spec.PolicyVersion,
		IssuedAt:       issuedAt,
		Revision:       spec.Revision,
	}, nil
}

// AssembleAndLoad 装配后装载进引擎；同 TaskSpec 重复调用因 LoadTask 的
// 同键同 revision 幂等语义不会产生第二份实例。
func (a *Assembler) AssembleAndLoad(e *Engine, spec TaskSpec) (model.InspectionTask, error) {
	t, err := a.Assemble(spec)
	if err != nil {
		return model.InspectionTask{}, err
	}
	if e == nil {
		return model.InspectionTask{}, ErrSpecMissingField
	}
	if err := e.LoadTask(t); err != nil {
		return model.InspectionTask{}, err
	}
	return t, nil
}
