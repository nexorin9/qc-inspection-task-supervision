package qcsystem

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"qc-inspection-task-supervision/internal/model"
)

// rawObject 是对端 JSON 对象的宽松表示。院内质控系统在不同版本里混用
// snake_case 与 camelCase，且字段值常出现 null / 空串 / 整个缺失。
// 这里统一按「按候选键取第一个非空非 null 值」的方式归一。
type rawObject map[string]json.RawMessage

func parseRawObject(data []byte) (rawObject, error) {
	var m rawObject
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	return m, nil
}

// get 返回候选键里第一个存在且非 null 的原始值。
func (r rawObject) get(keys ...string) (json.RawMessage, bool) {
	for _, k := range keys {
		v, ok := r[k]
		if !ok {
			continue
		}
		trimmed := strings.TrimSpace(string(v))
		if trimmed == "" || trimmed == "null" {
			continue
		}
		return v, true
	}
	return nil, false
}

// str 取字符串并 trim；数字/布尔按文本回落，null/空串/缺字段归一为 ""。
func (r rawObject) str(keys ...string) string {
	v, ok := r.get(keys...)
	if !ok {
		return ""
	}
	var s string
	if json.Unmarshal(v, &s) == nil {
		return strings.TrimSpace(s)
	}
	var f float64
	if json.Unmarshal(v, &f) == nil {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return ""
}

// integer 取整数；缺字段/ null 归一为 0。
func (r rawObject) integer(keys ...string) int {
	v, ok := r.get(keys...)
	if !ok {
		return 0
	}
	var n int
	if json.Unmarshal(v, &n) == nil {
		return n
	}
	var f float64
	if json.Unmarshal(v, &f) == nil {
		return int(f)
	}
	var s string
	if json.Unmarshal(v, &s) == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
			return n
		}
	}
	return 0
}

// boolean 取布尔；缺字段/ null 归一为 false，第二返回值表示是否取到。
func (r rawObject) boolean(keys ...string) (bool, bool) {
	v, ok := r.get(keys...)
	if !ok {
		return false, false
	}
	var b bool
	if json.Unmarshal(v, &b) == nil {
		return b, true
	}
	return false, false
}

// timestamp 取时间：支持 RFC3339、常见院内写法、Unix 秒/毫秒。
func (r rawObject) timestamp(keys ...string) time.Time {
	v, ok := r.get(keys...)
	if !ok {
		return time.Time{}
	}
	var s string
	if json.Unmarshal(v, &s) != nil {
		var n int64
		if json.Unmarshal(v, &n) == nil {
			if n > 1e12 {
				n /= 1000
			}
			return time.Unix(n, 0).UTC()
		}
		return time.Time{}
	}
	s = strings.TrimSpace(s)
	for _, layout := range []string{time.RFC3339, "2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, s, time.UTC); err == nil {
			return t
		}
	}
	return time.Time{}
}

// strings 取字符串数组；null/空串/缺字段归一为 nil。
func (r rawObject) strings(keys ...string) []string {
	v, ok := r.get(keys...)
	if !ok {
		return nil
	}
	var arr []json.RawMessage
	if json.Unmarshal(v, &arr) != nil {
		// 单个字符串按单元素数组处理。
		if s := r.str(keys...); s != "" {
			return []string{s}
		}
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		var s string
		if json.Unmarshal(item, &s) == nil {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ints 取整数数组。
func (r rawObject) ints(keys ...string) []int {
	v, ok := r.get(keys...)
	if !ok {
		return nil
	}
	var arr []json.RawMessage
	if json.Unmarshal(v, &arr) != nil {
		return nil
	}
	out := make([]int, 0, len(arr))
	for _, item := range arr {
		var n int
		if json.Unmarshal(item, &n) == nil {
			out = append(out, n)
		}
	}
	return out
}

// parseTask 把一条对端任务记录归一成内部结构，兼容 snake_case / camelCase。
func parseTask(data []byte) (model.InspectionTask, error) {
	r, err := parseRawObject(data)
	if err != nil {
		return model.InspectionTask{}, err
	}
	t := model.InspectionTask{
		BatchNo:        r.str("batch_no", "batchNo"),
		TaskID:         r.str("task_id", "taskId"),
		DeptCode:       r.str("dept_code", "deptCode"),
		DeptName:       r.str("dept_name", "deptName"),
		EvidenceMode:   model.EvidenceMode(r.str("evidence_mode", "evidenceMode")),
		Deadline:       r.timestamp("deadline"),
		IssuedAt:       r.timestamp("issued_at", "issuedAt"),
		CatalogVersion: r.str("catalog_version", "catalogVersion"),
		PolicyVersion:  r.str("policy_version", "policyVersion"),
		Revision:       r.integer("revision"),
	}
	if v, ok := r.get("check_items", "checkItems"); ok {
		var arr []json.RawMessage
		if json.Unmarshal(v, &arr) == nil {
			for _, item := range arr {
				ir, err := parseRawObject(item)
				if err != nil {
					continue
				}
				t.CheckItems = append(t.CheckItems, model.CheckItem{
					Code:             ir.str("code", "item_code", "itemCode"),
					Name:             ir.str("name", "item_name", "itemName"),
					ClauseRef:        ir.str("clause_ref", "clauseRef"),
					ClauseText:       ir.str("clause_text", "clauseText"),
					EvidenceRequired: ir.strings("evidence_required", "evidenceRequired"),
				})
			}
		}
	}
	if t.TaskID == "" {
		return model.InspectionTask{}, fmt.Errorf("任务记录缺 task_id")
	}
	return t, nil
}

// taskPage 是一次分页响应的归一结果。
type taskPage struct {
	Tasks      []model.InspectionTask
	Total      int
	NextCursor string
	HasMore    bool
}

// parseTaskPage 解析分页响应。items / tasks / data.items / data.tasks 都接受。
func parseTaskPage(data []byte, pageSize int) (taskPage, error) {
	r, err := parseRawObject(data)
	if err != nil {
		return taskPage{}, err
	}
	body := r
	if v, ok := r.get("data"); ok {
		if nested, err := parseRawObject(v); err == nil {
			body = nested
		}
	}
	page := taskPage{
		Total:      body.integer("total", "total_count", "totalCount"),
		NextCursor: body.str("next_cursor", "nextCursor", "cursor"),
	}
	hasMoreGiven := false
	if more, ok := body.boolean("has_more", "hasMore"); ok {
		page.HasMore = more
		hasMoreGiven = true
	}
	var arr []json.RawMessage
	if v, ok := body.get("items", "tasks", "records", "results"); ok {
		if json.Unmarshal(v, &arr) != nil {
			return taskPage{}, fmt.Errorf("分页响应里的任务列表不是数组")
		}
	}
	for _, item := range arr {
		t, err := parseTask(item)
		if err != nil {
			continue
		}
		page.Tasks = append(page.Tasks, t)
	}
	// 只有对端未显式给出 has_more、且未给游标时才按 total 推断，
	// 不能覆盖对端明确的 has_more:false（否则会无限翻页）。
	if !hasMoreGiven && page.NextCursor == "" && page.Total > 0 && pageSize > 0 && len(page.Tasks) > 0 {
		page.HasMore = len(page.Tasks) < page.Total
	}
	return page, nil
}

// resultFindingWire 是 POST /inspection-results 请求体里允许出现的字段白名单。
// 只序列化这些字段，避免把内部字段（确认人、模型元数据等）误传到对端。
type resultFindingWire struct {
	FindingID       string    `json:"finding_id"`
	BatchNo         string    `json:"batch_no"`
	TaskID          string    `json:"task_id"`
	CheckItemCode   string    `json:"check_item_code"`
	DefectType      string    `json:"defect_type"`
	Quote           string    `json:"quote,omitempty"`
	ClauseRef       string    `json:"clause_ref,omitempty"`
	ClauseBasis     string    `json:"clause_basis,omitempty"`
	ClauseText      string    `json:"clause_text,omitempty"`
	CatalogVersion  string    `json:"catalog_version,omitempty"`
	EvidenceRefs    []string  `json:"evidence_refs"`
	EvidenceLines   []int     `json:"evidence_lines,omitempty"`
	MissingEvidence []string  `json:"missing_evidence,omitempty"`
	OccurredAt      time.Time `json:"occurred_at,omitempty"`
}

type resultRequest struct {
	BatchNo  string              `json:"batch_no"`
	TaskID   string              `json:"task_id"`
	Revision int                 `json:"revision"`
	Findings []resultFindingWire `json:"findings"`
	IdemKey  string              `json:"idempotency_key"`
}

func toFindingWire(f model.Finding) resultFindingWire {
	return resultFindingWire{
		FindingID:       f.FindingID,
		BatchNo:         f.BatchNo,
		TaskID:          f.TaskID,
		CheckItemCode:   f.CheckItemCode,
		DefectType:      f.DefectType,
		Quote:           f.Quote,
		ClauseRef:       f.ClauseRef,
		ClauseBasis:     f.ClauseBasis,
		ClauseText:      f.ClauseText,
		CatalogVersion:  f.CatalogVersion,
		EvidenceRefs:    f.EvidenceRefs,
		EvidenceLines:   f.EvidenceLines,
		MissingEvidence: f.MissingEvidence,
		OccurredAt:      f.OccurredAt,
	}
}

// validateFindings 逐字段校验出站结论。required 为五个必填字段，
// evidence_refs 至少一条；任何缺失都明确指出字段路径，不整批丢弃。
func validateFindings(findings []model.Finding) error {
	if len(findings) == 0 {
		return &ClientError{Code: ErrorCodeValidation, Message: "findings 不能为空"}
	}
	for i, f := range findings {
		required := []struct {
			path  string
			value string
		}{
			{fmt.Sprintf("findings[%d].finding_id", i), f.FindingID},
			{fmt.Sprintf("findings[%d].batch_no", i), f.BatchNo},
			{fmt.Sprintf("findings[%d].task_id", i), f.TaskID},
			{fmt.Sprintf("findings[%d].check_item_code", i), f.CheckItemCode},
			{fmt.Sprintf("findings[%d].defect_type", i), f.DefectType},
		}
		for _, req := range required {
			if strings.TrimSpace(req.value) == "" {
				return &ClientError{Code: ErrorCodeValidation, Message: "必填字段缺失：" + req.path}
			}
		}
		if len(f.EvidenceRefs) == 0 {
			return &ClientError{Code: ErrorCodeValidation, Message: "必填字段缺失：findings[" + fmt.Sprint(i) + "].evidence_refs 不能为空"}
		}
		for j, ref := range f.EvidenceRefs {
			if strings.TrimSpace(ref) == "" {
				return &ClientError{Code: ErrorCodeValidation, Message: "字段值无效：findings[" + fmt.Sprint(i) + "].evidence_refs[" + fmt.Sprint(j) + "] 为空"}
			}
		}
	}
	return nil
}

// parseReceiptID 从写回响应里取回执号；缺字段时以幂等键作为回执号兜底，
// 确保回执号与幂等键一一绑定。
func parseReceiptID(data []byte, fallback string) string {
	r, err := parseRawObject(data)
	if err != nil {
		return fallback
	}
	if id := r.str("receipt_id", "receiptId", "id"); id != "" {
		return id
	}
	return fallback
}
