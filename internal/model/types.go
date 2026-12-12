package model

import "time"

// 复核状态的稳定取值。结论一律先落为 ReviewPending，只能经人工确认改变。
const (
	ReviewPending   = "待人工确认"
	ReviewConfirmed = "已人工确认"
	ReviewRejected  = "已人工驳回"
)

// ModelMeta 是一次模型调用的审计元数据。凭据与完整请求体不得进入本结构。
type ModelMeta struct {
	Model        string `json:"model"`
	BaseURLHost  string `json:"base_url_host"`
	PromptHash   string `json:"prompt_hash"`
	SchemaHash   string `json:"schema_hash"`
	LatencyMS    int64  `json:"latency_ms"`
	RetryCount   int    `json:"retry_count"`
	ResultStatus string `json:"result_status"`
}

// TimeConflictType 是事件时序冲突的稳定类型码。
type TimeConflictType string

const (
	ConflictNone          TimeConflictType = ""
	ConflictSeqRegression TimeConflictType = "SEQ_REGRESSION"
	ConflictTimeInversion TimeConflictType = "TIME_INVERSION"
	ConflictSeqDuplicate  TimeConflictType = "SEQ_DUPLICATE"
)

// EvidenceMode 是检查项的取证方式。
type EvidenceMode string

const (
	// EvidenceOnSite 现场核查：专员到科室现场核。
	EvidenceOnSite EvidenceMode = "现场核查"
	// EvidenceLedger 台账抽查：抽查科室台账。
	EvidenceLedger EvidenceMode = "台账抽查"
	// EvidenceReport 材料上报：科室交材料。
	EvidenceReport EvidenceMode = "材料上报"
	// EvidenceSystem 系统取数：从院内系统取数。
	EvidenceSystem EvidenceMode = "系统取数"
)

// AllEvidenceModes 返回全部取证方式（按确定序匹配时的候选全集）。
func AllEvidenceModes() []EvidenceMode {
	return []EvidenceMode{EvidenceOnSite, EvidenceLedger, EvidenceReport, EvidenceSystem}
}

// CheckItem 是检查单下的一个检查项。
type CheckItem struct {
	Code             string
	Name             string
	ClauseRef        string
	ClauseText       string
	EvidenceRequired []string
}

// InspectionTask 是一张检查单，复合键为 batch_no + task_id（批次即命名空间）。
type InspectionTask struct {
	BatchNo        string       `json:"batch_no"`
	TaskID         string       `json:"task_id"`
	CheckItems     []CheckItem  `json:"check_items"`
	EvidenceMode   EvidenceMode `json:"evidence_mode"`
	Deadline       time.Time    `json:"deadline"`
	DeptCode       string       `json:"dept_code"`
	DeptName       string       `json:"dept_name"`
	CatalogVersion string       `json:"catalog_version"`
	PolicyVersion  string       `json:"policy_version,omitempty"`
	IssuedAt       time.Time    `json:"issued_at"`
	Revision       int          `json:"revision"`
}

// Key 返回检查单的复合键。
func (t InspectionTask) Key() string { return t.BatchNo + "|" + t.TaskID }

// ItemByCode 按检查项编码取检查项。
func (t InspectionTask) ItemByCode(code string) (CheckItem, bool) {
	for _, item := range t.CheckItems {
		if item.Code == code {
			return item, true
		}
	}
	return CheckItem{}, false
}

// Actor 是事件操作人（医务人员工号，不落患者可识别明细）。
type Actor struct {
	OperatorID   string
	OperatorName string
	Role         string
}

// TaskEvent 是推进检查单状态的事件。
type TaskEvent struct {
	EventID    string            `json:"event_id"`
	BatchNo    string            `json:"batch_no"`
	TaskID     string            `json:"task_id"`
	Seq        int               `json:"seq"`
	Topic      string            `json:"topic"`
	OccurredAt time.Time         `json:"occurred_at"`
	Actor      Actor             `json:"actor"`
	Revision   int               `json:"revision"`
	Payload    map[string]string `json:"payload,omitempty"`
	// Fingerprint 是事件内容指纹：同一次投递重投时指纹不变，
	// 因此「重复回报」能被识别为同一次而不是第二次推进。
	Fingerprint string `json:"fingerprint,omitempty"`
	// IdempotencyKey 是事件级幂等键，由 Fingerprint 派生。
	IdempotencyKey string           `json:"idempotency_key,omitempty"`
	ConflictType   TimeConflictType `json:"conflict_type,omitempty"`
}

// Finding 是一条缺陷结论。一律「待人工确认」，模型与规则都不得直接写回。
type Finding struct {
	FindingID       string    `json:"finding_id"`
	BatchNo         string    `json:"batch_no"`
	TaskID          string    `json:"task_id"`
	DeptCode        string    `json:"dept_code"`
	DeptName        string    `json:"dept_name"`
	CheckItemCode   string    `json:"check_item_code"`
	CheckItemName   string    `json:"check_item_name"`
	DefectType      string    `json:"defect_type"`
	Quote           string    `json:"quote"`
	EvidenceRefs    []string  `json:"evidence_refs"`
	EvidenceLines   []int     `json:"evidence_lines,omitempty"`
	MissingEvidence []string  `json:"missing_evidence,omitempty"`
	ClauseRef       string    `json:"clause_ref"`
	ClauseBasis     string    `json:"clause_basis"`
	ClauseText      string    `json:"clause_text"`
	CatalogVersion  string    `json:"catalog_version,omitempty"`
	ReviewStatus    string    `json:"review_status"`
	ConfirmedBy     string    `json:"confirmed_by,omitempty"`
	ConfirmedAt     time.Time `json:"confirmed_at,omitempty"`
	ReceiptID       string    `json:"receipt_id,omitempty"`
	ModelMeta       ModelMeta `json:"model_meta,omitempty"`
	// 回报来源：文件、行号、回报人、回报时间，便于专员点回原始材料。
	SourceFile string    `json:"source_file,omitempty"`
	SourceLine int       `json:"source_line,omitempty"`
	Reporter   string    `json:"reporter,omitempty"`
	OccurredAt time.Time `json:"occurred_at,omitempty"`
	// OverdueDays 是结论产生时该检查单的超期天数。
	OverdueDays int `json:"overdue_days"`
}

// Confirmed 判断是否已人工确认。
func (f Finding) Confirmed() bool { return f.ReviewStatus == ReviewConfirmed }

// DirtyRow 是一条被跳过但仍需留痕的脏行（缺列、缺时间、空值等）。
type DirtyRow struct {
	File   string
	Line   int
	Reason string
	Raw    string
}

// AuditEntry 是审计条目。审计链只增不改：仓储层不提供 update / delete 路径。
type AuditEntry struct {
	AuditID        string    `json:"audit_id"`
	BatchNo        string    `json:"batch_no"`
	TaskID         string    `json:"task_id"`
	OccurredAt     time.Time `json:"occurred_at"`
	Actor          Actor     `json:"actor"`
	Action         string    `json:"action"`
	From           State     `json:"from"`
	To             State     `json:"to"`
	Detail         string    `json:"detail"`
	IdempotencyKey string    `json:"idempotency_key,omitempty"`
	ReceiptID      string    `json:"receipt_id,omitempty"`
	CatalogVersion string    `json:"catalog_version,omitempty"`
	ErrorCode      string    `json:"error_code,omitempty"`
	ModelMeta      ModelMeta `json:"model_meta,omitempty"`
}

// Receipt 是写回院内质控系统后拿到的回执。
type Receipt struct {
	ReceiptID      string    `json:"receipt_id"`
	IdempotencyKey string    `json:"idempotency_key"`
	BatchNo        string    `json:"batch_no"`
	TaskID         string    `json:"task_id"`
	Revision       int       `json:"revision"`
	AcceptedAt     time.Time `json:"accepted_at"`
}
