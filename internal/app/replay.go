// Package app 把命令行的「读批次 → 装配 → 事件推进 → 结论」编排成可复用服务。
//
// 同一份结果同时供 replay 台账、export 导出、submit 写回与 UI 快照使用，
// 避免 CLI 和界面各写一套简化逻辑。
package app

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"qc-inspection-task-supervision/internal/adapter/inbox"
	"qc-inspection-task-supervision/internal/clause"
	"qc-inspection-task-supervision/internal/engine"
	"qc-inspection-task-supervision/internal/model"
	"qc-inspection-task-supervision/internal/report"
)

// CNLocation 是院内业务时间统一时区。
var CNLocation = time.FixedZone("CST", 8*3600)

// ReplayOptions 是一次重放的输入。
type ReplayOptions struct {
	Batch      string
	Fixtures   string
	Now        time.Time
	Definition *inbox.BatchDefinition
	States     map[string]inbox.DefinitionState
	Reports    *inbox.LoadedReports
}

// ReplayResult 是一次重放的完整产物（未落盘）。
type ReplayResult struct {
	Batch           string
	Now             time.Time
	Catalog         *clause.Catalog
	Tasks           []engine.TaskState
	Findings        []model.Finding
	Audits          []model.AuditEntry
	Dirty           []model.DirtyRow
	Deduped         int
	RejectedByState int
	RejectedByBasis int
	OverdueCount    int
}

// RunReplay 按同一条主路径执行一次重放。
// Definition/States/Reports 已由调用方读好时可复用（UI 快照与 CLI 共享数据）。
func RunReplay(o ReplayOptions) (*ReplayResult, error) {
	if strings.TrimSpace(o.Batch) == "" {
		return nil, fmt.Errorf("必须指定批次号")
	}
	def := o.Definition
	states := o.States
	reports := o.Reports
	var err error
	if def == nil {
		def, err = inbox.LoadBatchDefinition(o.DefinitionPath())
		if err != nil {
			return nil, err
		}
	}
	if states == nil {
		states, err = inbox.LoadDefinitionStates(o.DefinitionPath())
		if err != nil {
			return nil, err
		}
	}
	if reports == nil {
		reports, err = inbox.LoadReports(o.ReportDir())
		if err != nil {
			return nil, err
		}
	}
	if def.BatchNo != o.Batch {
		return nil, fmt.Errorf("批次目录里的批次号是 %q，与指定批次 %q 不一致", def.BatchNo, o.Batch)
	}

	cat, err := clause.Load()
	if err != nil {
		return nil, err
	}
	eng := engine.New()
	for _, t := range def.Tasks {
		if err := eng.LoadTask(t); err != nil {
			return nil, err
		}
	}

	seq := map[string]int{}
	nextSeq := func(taskID string) int { seq[taskID]++; return seq[taskID] }

	for _, t := range def.Tasks {
		issuer := states[t.TaskID].Issuer
		ev := model.TaskEvent{
			BatchNo: t.BatchNo, TaskID: t.TaskID, Seq: nextSeq(t.TaskID),
			Topic: engine.TopicDispatch, OccurredAt: t.IssuedAt,
			Actor:    model.Actor{OperatorID: "E1024", OperatorName: issuer, Role: "质控科 督查专员"},
			Revision: t.Revision,
			Payload:  map[string]string{"dept_code": t.DeptCode, "catalog_version": t.CatalogVersion},
		}
		ev.IdempotencyKey = model.EventIdempotencyKey(ev)
		if err := eng.Apply(ev); err != nil {
			return nil, err
		}
	}

	for _, t := range def.Tasks {
		if states[t.TaskID].State != string(model.StateWithdrawn) {
			continue
		}
		ev := model.TaskEvent{
			BatchNo: t.BatchNo, TaskID: t.TaskID, Seq: nextSeq(t.TaskID),
			Topic: engine.TopicWithdraw, OccurredAt: t.IssuedAt.Add(2 * time.Hour),
			Actor:    model.Actor{OperatorID: "E1024", OperatorName: states[t.TaskID].Issuer, Role: "质控科 督查专员"},
			Revision: t.Revision,
			Payload:  map[string]string{"reason": "科室申请撤回，改期后重新派发"},
		}
		ev.IdempotencyKey = model.EventIdempotencyKey(ev)
		if err := eng.Apply(ev); err != nil {
			return nil, err
		}
	}

	findings := make([]model.Finding, 0, len(reports.Rows))
	rejectedByState, rejectedByBasis, deduped := 0, 0, 0
	for _, r := range reports.Rows {
		task, err := eng.Task(r.BatchNo, r.TaskID)
		if err != nil {
			rejectedByState++
			continue
		}
		ev := model.TaskEvent{
			BatchNo: r.BatchNo, TaskID: r.TaskID, Seq: nextSeq(r.TaskID),
			Topic: engine.TopicReport, OccurredAt: r.OccurredAt,
			Actor:    model.Actor{OperatorID: "", OperatorName: r.Reporter, Role: "责任科室 回报人"},
			Revision: task.Task.Revision,
			Payload: map[string]string{
				"check_item_code": r.CheckItemCode, "defect_type": r.DefectType,
				"quote": r.Quote, "evidence_file": r.EvidenceFile,
				"evidence_line": fmt.Sprintf("%d", r.EvidenceLine),
				"source_file":   r.SourceFile, "source_line": fmt.Sprintf("%d", r.SourceLine),
			},
		}
		ev.Fingerprint = ReportFingerprint(r)
		ev.IdempotencyKey = model.EventIdempotencyKey(ev)
		if err := eng.Apply(ev); err != nil {
			if errors.Is(err, engine.ErrDuplicateEvent) {
				deduped++
				continue
			}
			rejectedByState++
			continue
		}
		f, reason, ok := BuildFinding(cat, task, r)
		if !ok {
			rejectedByBasis++
			eng.AppendAudit(model.AuditEntry{
				BatchNo: r.BatchNo, TaskID: r.TaskID, OccurredAt: r.OccurredAt,
				Actor:  model.Actor{OperatorName: r.Reporter, Role: "责任科室 回报人"},
				Action: "依据校验不通过", From: model.StateExecuting, To: model.StateExecuting,
				Detail: reason, CatalogVersion: task.Task.CatalogVersion,
			})
			continue
		}
		findings = append(findings, f)
	}

	now := o.Now
	if now.IsZero() {
		now = time.Now().In(CNLocation)
	}
	overdue := eng.DeriveOverdue(now)
	tasks := eng.TaskStates()
	for i := range findings {
		if st, err := eng.Task(findings[i].BatchNo, findings[i].TaskID); err == nil {
			findings[i].OverdueDays = st.OverdueDays
		}
	}

	dirty := append([]model.DirtyRow{}, def.Dirty...)
	dirty = append(dirty, reports.Dirty...)
	return &ReplayResult{
		Batch: o.Batch, Now: now, Catalog: cat, Tasks: tasks, Findings: findings,
		Audits: eng.Audits(), Dirty: dirty, Deduped: deduped,
		RejectedByState: rejectedByState, RejectedByBasis: rejectedByBasis,
		OverdueCount: len(overdue),
	}, nil
}

// DefinitionPath / ReportDir 返回固定投递目录布局下的路径。
func (o ReplayOptions) DefinitionPath() string {
	return o.Fixtures + "/" + o.Batch + "/检查单定义.xlsx"
}
func (o ReplayOptions) ReportDir() string {
	return o.Fixtures + "/" + o.Batch + "/回报"
}

// ReportFingerprint 计算回报的语义指纹（不含文件行号）。
func ReportFingerprint(r inbox.ReportRow) string {
	raw := strings.Join([]string{
		r.BatchNo, r.TaskID, r.CheckItemCode, r.DefectType, r.Quote,
		r.EvidenceFile, fmt.Sprintf("%d", r.EvidenceLine),
		r.OccurredAt.UTC().Format(time.RFC3339),
	}, "|")
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// BuildFinding 把一条被状态机接受的回报落成带制度依据与证据行号的结论。
func BuildFinding(cat *clause.Catalog, task engine.TaskState, r inbox.ReportRow) (model.Finding, string, bool) {
	item, ok := task.Task.ItemByCode(r.CheckItemCode)
	if !ok {
		return model.Finding{}, fmt.Sprintf("回报的检查项 %s 不在本单的检查项清单内", r.CheckItemCode), false
	}
	v := cat.ValidateItem(item)
	if !v.Passed {
		return model.Finding{}, v.Reason, false
	}

	defectType := r.DefectType
	if defectType == "" {
		defectType = "（回报未填缺陷类型·待人工确认）"
	}
	evidenceRefs := []string{fmt.Sprintf("%s:行%d", r.SourceFile, r.SourceLine)}
	evidenceLines := []int{}
	if r.EvidenceFile != "" {
		evidenceRefs = append(evidenceRefs, fmt.Sprintf("%s:行%d", r.EvidenceFile, r.EvidenceLine))
		evidenceLines = append(evidenceLines, r.EvidenceLine)
	}
	f := model.Finding{
		FindingID: fmt.Sprintf("F-%s-%s", r.TaskID, r.CheckItemCode),
		BatchNo:   r.BatchNo, TaskID: r.TaskID,
		DeptCode: task.Task.DeptCode, DeptName: task.Task.DeptName,
		CheckItemCode: item.Code, CheckItemName: item.Name,
		DefectType: defectType, Quote: r.Quote,
		EvidenceRefs: evidenceRefs, EvidenceLines: evidenceLines,
		ClauseRef: v.Clause.ClauseRef, ClauseBasis: v.Clause.Basis, ClauseText: v.Clause.ClauseText,
		CatalogVersion: task.Task.CatalogVersion,
		ReviewStatus:   model.ReviewPending,
		SourceFile:     r.SourceFile, SourceLine: r.SourceLine,
		Reporter: r.Reporter, OccurredAt: r.OccurredAt,
	}
	if chk := clause.ValidateWriteBack(f, r.Reporter, r.OccurredAt); !chk.Passed {
		f.ReviewStatus = "拒写回：" + chk.Reason
		f.MissingEvidence = chk.MissingFields
	}
	return f, "", true
}

// TaskStateRows 把引擎状态转成台账行。
func TaskStateRows(r *ReplayResult) []report.TaskStateRow {
	stateText := map[string]string{}
	rows := make([]report.TaskStateRow, 0, len(r.Tasks))
	for _, st := range r.Tasks {
		stateText[st.Task.Key()] = string(st.State)
		refs := make([]string, 0, len(st.Task.CheckItems))
		for _, item := range st.Task.CheckItems {
			refs = append(refs, item.ClauseRef)
		}
		note := st.RejectReason
		if st.State == model.StateOverdue {
			note = strings.TrimSpace(note + " 已过截止时间")
		}
		rows = append(rows, report.TaskStateRow{
			BatchNo: st.Task.BatchNo, TaskID: st.Task.TaskID, DeptName: st.Task.DeptName,
			EvidenceMode: string(st.Task.EvidenceMode), Deadline: st.Task.Deadline,
			CatalogVersion: st.Task.CatalogVersion, State: string(st.State),
			OverdueDays: st.OverdueDays, ReportCount: st.ReportCount,
			ClauseRefs: strings.Join(refs, " / "), Note: note,
		})
	}
	return rows
}
