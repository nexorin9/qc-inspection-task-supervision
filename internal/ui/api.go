package ui

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	assets "qc-inspection-task-supervision"
	"qc-inspection-task-supervision/internal/export"
	"qc-inspection-task-supervision/internal/model"
)

// 本机 JSON 接口（只绑回环）契约见 docs/ui-tray.md：
//
//	GET  /api/snapshot  只读快照（检查单 / 结论 / 审计 / 催办草稿）
//	POST /api/confirm   人工确认闸门；未勾选确认一律 422，不写回
//	GET  /api/export    导出《本批督查进度表》xlsx
//
// /api/snapshot 与 /api/export 是只读 GET；/api/confirm 是唯一的写接口，
// 必须由前端显式勾选「已人工复核」并填工号才能通过闸门。

// ClauseView 是一条条款出处（原文与依据）。
type ClauseView struct {
	System string `json:"system"`
	Level  string `json:"level"`
	Basis  string `json:"basis"`
	Text   string `json:"text"`
}

// TaskView 是主屏一行检查单。
type TaskView struct {
	BatchNo      string   `json:"batch_no"`
	TaskID       string   `json:"task_id"`
	DeptCode     string   `json:"dept_code"`
	DeptName     string   `json:"dept_name"`
	EvidenceMode string   `json:"evidence_mode"`
	Deadline     string   `json:"deadline"`
	State        string   `json:"state"`
	OverdueDays  int      `json:"overdue_days"`
	Next         string   `json:"next"`
	ClauseRefs   []string `json:"clause_refs"`
	Revision     int      `json:"revision"`
	FindingIDs   []string `json:"finding_ids"`
	BasisIssue   string   `json:"basis_issue,omitempty"`
	IssuedAt     string   `json:"issued_at,omitempty"`
	ReportCount  int      `json:"report_count"`
}

// FindingView 是一条待人工确认的结论（证据抽屉的完整内容）。
type FindingView struct {
	FindingID     string          `json:"finding_id"`
	BatchNo       string          `json:"batch_no"`
	TaskID        string          `json:"task_id"`
	DeptName      string          `json:"dept_name"`
	CheckItemCode string          `json:"check_item_code"`
	CheckItemName string          `json:"check_item_name"`
	DefectType    string          `json:"defect_type"`
	Quote         string          `json:"quote"`
	ClauseRef     string          `json:"clause_ref"`
	ClauseBasis   string          `json:"clause_basis"`
	ClauseText    string          `json:"clause_text"`
	EvidenceRefs  []string        `json:"evidence_refs"`
	EvidenceLines []int           `json:"evidence_lines"`
	ModelMeta     model.ModelMeta `json:"model_meta"`
	ReviewStatus  string          `json:"review_status"`
	ConfirmedBy   string          `json:"confirmed_by,omitempty"`
	ConfirmedAt   string          `json:"confirmed_at,omitempty"`
	ReceiptID     string          `json:"receipt_id,omitempty"`
	SourceFile    string          `json:"source_file,omitempty"`
	SourceLine    int             `json:"source_line,omitempty"`
	Reporter      string          `json:"reporter,omitempty"`
	OccurredAt    string          `json:"occurred_at,omitempty"`
	OverdueDays   int             `json:"overdue_days"`
}

// AuditView 是审计链一行。
type AuditView struct {
	Time   string `json:"time"`
	Actor  string `json:"actor"`
	Action string `json:"action"`
	From   string `json:"from"`
	To     string `json:"to"`
	Detail string `json:"detail"`
}

// UrgeDraftView 是按批次 + 科室聚合的催办话术草稿。
type UrgeDraftView struct {
	BatchNo        string   `json:"batch_no"`
	DeptName       string   `json:"dept_name"`
	TaskIDs        []string `json:"task_ids"`
	MaxOverdueDays int      `json:"max_overdue_days"`
	Text           string   `json:"text"`
}

// Snapshot 是主屏的一次只读快照。
type Snapshot struct {
	BatchNo        string                `json:"batch_no"`
	CatalogVersion string                `json:"catalog_version"`
	GeneratedAt    string                `json:"generated_at"`
	Connection     string                `json:"connection"`
	Clauses        map[string]ClauseView `json:"clauses"`
	Tasks          []TaskView            `json:"tasks"`
	Findings       []FindingView         `json:"findings"`
	Audits         []AuditView           `json:"audits"`
	UrgeDrafts     []UrgeDraftView       `json:"urge_drafts"`
}

// ConfirmRequest 是人工确认闸门请求。
type ConfirmRequest struct {
	FindingIDs     []string `json:"finding_ids"`
	Confirmed      bool     `json:"confirmed"`
	ConfirmedBy    string   `json:"confirmed_by"`
	IdempotencyKey string   `json:"idempotency_key,omitempty"`
}

// ConfirmResult 是确认结果（成功时带回执号）。
type ConfirmResult struct {
	ReceiptID    string   `json:"receipt_id,omitempty"`
	Duplicate    bool     `json:"duplicate"`
	ConfirmedIDs []string `json:"confirmed_ids,omitempty"`
	ConfirmedAt  string   `json:"confirmed_at,omitempty"`
	ErrorCode    string   `json:"error_code,omitempty"`
	Message      string   `json:"message,omitempty"`
}

// Provider 是界面数据来源。总集成可注入接了 engine/store 的实现；
// 未注入时使用内置的演示快照提供者（不破坏 web/ 的 go:embed）。
type Provider interface {
	Snapshot() (Snapshot, error)
	Confirm(ConfirmRequest) ConfirmResult
}

// Confirm 闸门错误码（错误码同时回给前端展示，不靠颜色表意）。
const (
	ErrCodeNotConfirmed = "QC_GATE_001"
	ErrCodeNoOperator   = "QC_GATE_002"
	ErrCodeBadFinding   = "QC_GATE_003"
)

// DemoProvider 用 web/demo-snapshot.json 作为本机演示数据源。
//
// 它同时扮演「本地缓存」：确认后的状态保存在内存，重复提交同一把幂等键
// 返回同一张回执，不产生第二份结果。
type DemoProvider struct {
	mu       sync.Mutex
	snapshot Snapshot
	receipts map[string]ConfirmResult
	nowFunc  func() time.Time
}

// NewDemoProvider 从打进二进制的演示快照构造数据源。
func NewDemoProvider() (*DemoProvider, error) {
	web, err := assets.Web()
	if err != nil {
		return nil, err
	}
	f, err := web.Open("demo-snapshot.json")
	if err != nil {
		return nil, fmt.Errorf("打开演示快照失败：%w", err)
	}
	defer f.Close()
	raw, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	var snap Snapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return nil, fmt.Errorf("解析演示快照失败：%w", err)
	}
	return &DemoProvider{
		snapshot: snap,
		receipts: map[string]ConfirmResult{},
		nowFunc:  func() time.Time { return time.Now().UTC() },
	}, nil
}

// Snapshot 返回快照副本（防止调用方改到共享状态）。
func (p *DemoProvider) Snapshot() (Snapshot, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return cloneSnapshot(p.snapshot), nil
}

// Confirm 实现人工确认闸门。
func (p *DemoProvider) Confirm(req ConfirmRequest) ConfirmResult {
	p.mu.Lock()
	defer p.mu.Unlock()

	if !req.Confirmed {
		return ConfirmResult{ErrorCode: ErrCodeNotConfirmed, Message: "未勾选「已人工复核」，不得写回"}
	}
	if strings.TrimSpace(req.ConfirmedBy) == "" {
		return ConfirmResult{ErrorCode: ErrCodeNoOperator, Message: "缺少确认人工号，不得写回"}
	}
	if len(req.FindingIDs) == 0 {
		return ConfirmResult{ErrorCode: ErrCodeBadFinding, Message: "没有待确认的结论"}
	}

	ids := append([]string{}, req.FindingIDs...)
	sort.Strings(ids)
	key := req.IdempotencyKey
	if key == "" {
		sum := sha256.Sum256([]byte(strings.Join(ids, ",") + "|" + strings.TrimSpace(req.ConfirmedBy)))
		key = hex.EncodeToString(sum[:])
	}
	// 幂等键命中必须先于状态校验：重复投递同一次确认时返回原回执，
	// 不因「结论已确认」而报错，更不会写出第二份结果。
	if prior, ok := p.receipts[key]; ok {
		prior.Duplicate = true
		return prior
	}

	byID := map[string]int{}
	for i := range p.snapshot.Findings {
		byID[p.snapshot.Findings[i].FindingID] = i
	}
	targets := make([]int, 0, len(req.FindingIDs))
	for _, id := range req.FindingIDs {
		idx, ok := byID[id]
		if !ok {
			return ConfirmResult{ErrorCode: ErrCodeBadFinding, Message: "结论不存在：" + id}
		}
		if p.snapshot.Findings[idx].ReviewStatus != model.ReviewPending {
			return ConfirmResult{ErrorCode: ErrCodeBadFinding, Message: "结论已处理，不能重复确认：" + id}
		}
		targets = append(targets, idx)
	}

	at := p.nowFunc().Format(time.RFC3339)
	sum := sha256.Sum256([]byte(key + "|" + at))
	receipt := "RC-" + strings.ToUpper(hex.EncodeToString(sum[:6]))

	for _, idx := range targets {
		f := &p.snapshot.Findings[idx]
		f.ReviewStatus = model.ReviewConfirmed
		f.ConfirmedBy = strings.TrimSpace(req.ConfirmedBy)
		f.ConfirmedAt = at
		f.ReceiptID = receipt
	}
	result := ConfirmResult{
		ReceiptID:    receipt,
		ConfirmedIDs: req.FindingIDs,
		ConfirmedAt:  at,
	}
	p.receipts[key] = result
	return result
}

func cloneSnapshot(s Snapshot) Snapshot {
	out := s
	out.Clauses = make(map[string]ClauseView, len(s.Clauses))
	for k, v := range s.Clauses {
		out.Clauses[k] = v
	}
	out.Tasks = append([]TaskView{}, s.Tasks...)
	for i := range out.Tasks {
		out.Tasks[i].ClauseRefs = append([]string{}, s.Tasks[i].ClauseRefs...)
		out.Tasks[i].FindingIDs = append([]string{}, s.Tasks[i].FindingIDs...)
	}
	out.Findings = append([]FindingView{}, s.Findings...)
	for i := range out.Findings {
		out.Findings[i].EvidenceRefs = append([]string{}, s.Findings[i].EvidenceRefs...)
		out.Findings[i].EvidenceLines = append([]int{}, s.Findings[i].EvidenceLines...)
	}
	out.Audits = append([]AuditView{}, s.Audits...)
	out.UrgeDrafts = append([]UrgeDraftView{}, s.UrgeDrafts...)
	for i := range out.UrgeDrafts {
		out.UrgeDrafts[i].TaskIDs = append([]string{}, s.UrgeDrafts[i].TaskIDs...)
	}
	return out
}

// NewAPIHandler 把 JSON 接口挂到静态资源处理器前：
// 命中 /api/ 的走 API，其余交给原来的只读静态处理器。
func NewAPIHandler(provider Provider) (http.Handler, error) {
	static, err := Handler()
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/snapshot", func(w http.ResponseWriter, r *http.Request) {
		snap, err := provider.Snapshot()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{
				"error_code": "QC_SNAPSHOT_500", "message": err.Error(),
			})
			return
		}
		writeJSON(w, http.StatusOK, snap)
	})
	mux.HandleFunc("POST /api/confirm", func(w http.ResponseWriter, r *http.Request) {
		var req ConfirmRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		if err := dec.Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error_code": "QC_CONFIRM_400", "message": "请求体不是合法 JSON：" + err.Error(),
			})
			return
		}
		result := provider.Confirm(req)
		code := http.StatusOK
		if result.ErrorCode != "" {
			code = http.StatusUnprocessableEntity
		}
		writeJSON(w, code, result)
	})
	mux.HandleFunc("GET /api/export", func(w http.ResponseWriter, r *http.Request) {
		snap, err := provider.Snapshot()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{
				"error_code": "QC_EXPORT_500", "message": err.Error(),
			})
			return
		}
		w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
		w.Header().Set("Content-Disposition", `attachment; filename="inspection-progress.xlsx"`)
		w.Header().Set("Cache-Control", "no-store")
		if err := export.WriteProgressXLSX(w, toExportInput(snap)); err != nil {
			// 头已发出，无法再改状态码；用连接中断让前端捕获失败。
			w.Header().Set("X-Export-Error", err.Error())
		}
	})
	mux.Handle("/", static)
	return mux, nil
}

// HandlerWithProvider 用注入的数据源组装处理器；传 nil 接内置演示数据源，
// cmd/serve 不需改动即可出数。Handler()（静态资源）仍由 handler.go 提供。
func HandlerWithProvider(p Provider) (http.Handler, error) {
	if p == nil {
		demo, err := NewDemoProvider()
		if err != nil {
			return nil, err
		}
		p = demo
	}
	return NewAPIHandler(p)
}

func toExportInput(snap Snapshot) export.Input {
	receiptByTask := map[string]string{}
	for _, f := range snap.Findings {
		if f.ReceiptID != "" {
			receiptByTask[f.TaskID] = f.ReceiptID
		}
	}
	rows := make([]export.ProgressRow, 0, len(snap.Tasks))
	for _, t := range snap.Tasks {
		rows = append(rows, export.ProgressRow{
			BatchNo:     t.BatchNo,
			TaskID:      t.TaskID,
			DeptName:    t.DeptName,
			State:       t.State,
			OverdueDays: t.OverdueDays,
			ClauseRef:   strings.Join(t.ClauseRefs, " / "),
			ReceiptID:   receiptByTask[t.TaskID],
		})
	}
	return export.Input{
		BatchNo:        snap.BatchNo,
		CatalogVersion: snap.CatalogVersion,
		GeneratedAt:    snap.GeneratedAt,
		Rows:           rows,
	}
}

func writeJSON(w http.ResponseWriter, code int, body interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}
