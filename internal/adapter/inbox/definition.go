package inbox

import (
	"fmt"
	"path/filepath"
	"strings"

	"qc-inspection-task-supervision/internal/model"
)

// definitionColumns 是检查单定义表的必需列。
var definitionColumns = []string{
	"批次号", "检查单号", "检查项编码", "检查项名称", "制度条款出处", "条款要求原文",
	"取证方式", "所需证据", "截止时间", "口径版本", "责任科室", "状态", "下发人", "下发时间",
}

// BatchDefinition 是一批检查单的定义（复合键 batch_no + task_id）。
type BatchDefinition struct {
	BatchNo string
	Tasks   []model.InspectionTask
	Dirty   []DirtyRow
	// Warnings 是解析告警，例如表内出现多个口径版本号。
	Warnings []string `json:"warnings,omitempty"`
}

// LoadBatchDefinition 读检查单定义表。
//
// 一行 = 一个检查项；同一张检查单的多个检查项按复合键归并到同一张单。
// 脏行（缺检查单号、缺截止时间、时间无法解析）不丢弃，记行号报出来。
func LoadBatchDefinition(path string) (*BatchDefinition, error) {
	t, err := parseTable(path, "检查单号")
	if err != nil {
		return nil, err
	}
	if missing := t.missingColumns(definitionColumns); len(missing) > 0 {
		return nil, fmt.Errorf("%s 缺少列：%s", filepath.Base(path), strings.Join(missing, "、"))
	}

	def := &BatchDefinition{}
	index := map[string]int{}
	allVersions := map[string]bool{}

	for i, row := range t.Rows {
		line := t.lineOf(i)
		if isBlankRow(row) {
			continue
		}
		batchNo := t.cell(row, t.Header["批次号"])
		taskID := t.cell(row, t.Header["检查单号"])
		if taskID == "" {
			def.Dirty = append(def.Dirty, DirtyRow{
				File: t.File, Line: line, Reason: "缺检查单号，无法定位到具体检查单",
				Raw: strings.Join(row, " | "),
			})
			continue
		}
		if batchNo == "" {
			def.Dirty = append(def.Dirty, DirtyRow{
				File: t.File, Line: line, Reason: "缺批次号",
				Raw: strings.Join(row, " | "),
			})
			continue
		}
		if def.BatchNo == "" {
			def.BatchNo = batchNo
		}
		if batchNo != def.BatchNo {
			return nil, fmt.Errorf("%s 第 %d 行批次号 %q 与表内批次 %q 不一致", t.File, line, batchNo, def.BatchNo)
		}

		deadline, err := parseTime(t.cell(row, t.Header["截止时间"]))
		if err != nil {
			def.Dirty = append(def.Dirty, DirtyRow{
				File: t.File, Line: line, Reason: "截止时间缺失或无法解析：" + err.Error(),
				Raw: strings.Join(row, " | "),
			})
			continue
		}
		issuedAt, err := parseTime(t.cell(row, t.Header["下发时间"]))
		if err != nil {
			issuedAt = deadline.Add(-72 * 3600)
		}

		// 口径版本按行收集：同一检查单的多行可能带不同版本，
		// 归并后只剩首行版本，因此必须在这里独立收集。
		if v := t.cell(row, t.Header["口径版本"]); v != "" {
			allVersions[v] = true
		}
		key := batchNo + "|" + taskID
		pos, ok := index[key]
		if !ok {
			index[key] = len(def.Tasks)
			def.Tasks = append(def.Tasks, model.InspectionTask{
				BatchNo:        batchNo,
				TaskID:         taskID,
				EvidenceMode:   model.EvidenceMode(t.cell(row, t.Header["取证方式"])),
				Deadline:       deadline,
				DeptCode:       t.cell(row, t.Header["责任科室"]),
				DeptName:       t.cell(row, t.Header["责任科室"]),
				CatalogVersion: t.cell(row, t.Header["口径版本"]),
				IssuedAt:       issuedAt,
				Revision:       1,
			})
			pos = len(def.Tasks) - 1
		}
		def.Tasks[pos].CheckItems = append(def.Tasks[pos].CheckItems, model.CheckItem{
			Code:             t.cell(row, t.Header["检查项编码"]),
			Name:             t.cell(row, t.Header["检查项名称"]),
			ClauseRef:        t.cell(row, t.Header["制度条款出处"]),
			ClauseText:       t.cell(row, t.Header["条款要求原文"]),
			EvidenceRequired: splitList(t.cell(row, t.Header["所需证据"])),
		})
	}

	if len(def.Tasks) == 0 {
		return nil, fmt.Errorf("%s 没有读到任何检查单", t.File)
	}
	// 多版本号：取数值最大者并告警，避免不同行的口径版本被混用。
	if w := WarnOnMultipleVersions(allVersions); w != "" {
		def.Warnings = append(def.Warnings, w)
		if best := MaxVersion(keysOf(allVersions)); best != "" {
			for i := range def.Tasks {
				def.Tasks[i].CatalogVersion = best
			}
		}
	}
	return def, nil
}

func keysOf(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// DefinitionState 读取定义表里某张单的状态登记（用于还原已下发/已撤回的既有状态）。
type DefinitionState struct {
	TaskID string
	State  string
	Issuer string
}

// LoadDefinitionStates 读定义表里的状态登记列。
func LoadDefinitionStates(path string) (map[string]DefinitionState, error) {
	t, err := parseTable(path, "检查单号")
	if err != nil {
		return nil, err
	}
	out := map[string]DefinitionState{}
	for _, row := range t.Rows {
		taskID := t.cell(row, t.Header["检查单号"])
		if taskID == "" {
			continue
		}
		out[taskID] = DefinitionState{
			TaskID: taskID,
			State:  t.cell(row, t.Header["状态"]),
			Issuer: t.cell(row, t.Header["下发人"]),
		}
	}
	return out, nil
}
