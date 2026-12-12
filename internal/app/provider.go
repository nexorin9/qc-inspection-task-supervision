package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"qc-inspection-task-supervision/internal/adapter/qcsystem"
	"qc-inspection-task-supervision/internal/clause"
	"qc-inspection-task-supervision/internal/engine"
	"qc-inspection-task-supervision/internal/export"
	"qc-inspection-task-supervision/internal/model"
	"qc-inspection-task-supervision/internal/store"
	"qc-inspection-task-supervision/internal/ui"
)

// RuntimeProvider 把真实 replay 结果、SQLite 状态与出站客户端接到本机界面。
//
// 它只放开一个写动作：人工确认后的写回；未勾选、缺操作人或 G2 硬校验不通过
// 都在写请求发出前拒绝。快照每次从同一条 replay 主路径重算，不另写一套逻辑。
type RuntimeProvider struct {
	Batch    string
	Fixtures string
	Now      func() time.Time
	Store    *store.Store
	Client   *qcsystem.Client
	Offline  bool
	RuleMode bool

	mu      sync.Mutex
	lastRun *ReplayResult
}

// NewRuntimeProvider 用环境配置构造运行时数据源。
// 出站配置缺失时不报错退出：界面转只读并提示配置错误，但本地跑批照常。
func NewRuntimeProvider(batch, fixtures, dbPath string) (*RuntimeProvider, error) {
	st, err := store.Open(dbPath)
	if err != nil {
		return nil, err
	}
	rp := &RuntimeProvider{
		Batch: batch, Fixtures: fixtures, Store: st,
		Now: func() time.Time { return time.Now().In(CNLocation) },
	}
	if client, err := qcsystem.NewFromEnv(); err == nil {
		client.SetReceiptSink(&receiptSinkAdapter{st: st})
		client.SetTaskSink(&taskSinkAdapter{st: st})
		rp.Client = client
	} else {
		rp.Offline = true
	}
	return rp, nil
}

// Close 释放本地状态库。
func (p *RuntimeProvider) Close() error {
	if p != nil && p.Store != nil {
		return p.Store.Close()
	}
	return nil
}

// Snapshot 实现 ui.Provider。
func (p *RuntimeProvider) Snapshot() (ui.Snapshot, error) {
	res, err := p.replay()
	if err != nil {
		return ui.Snapshot{}, err
	}
	// 本地库是人工确认与回执的权威缓存：重算出的规则态叠加已确认结论，
	// 保证写回后窗口与导出表立刻显示确认人和回执号。
	confirmedByID := map[string]model.Finding{}
	if p.Store != nil {
		if saved, err := p.Store.Findings(p.Batch); err == nil {
			for _, f := range saved {
				confirmedByID[f.FindingID] = f
			}
		}
	}
	cat := res.Catalog
	snap := ui.Snapshot{
		BatchNo: p.Batch, CatalogVersion: cat.CatalogVersion(),
		GeneratedAt: p.Now().Format(time.RFC3339),
		Connection:  "online", Clauses: map[string]ui.ClauseView{},
		Tasks: []ui.TaskView{}, Findings: []ui.FindingView{},
		Audits: []ui.AuditView{}, UrgeDrafts: []ui.UrgeDraftView{},
	}
	if p.Offline {
		snap.Connection = "offline"
	}
	if p.RuleMode {
		snap.Connection = "rule-mode"
	}
	for _, cl := range cat.Clauses {
		snap.Clauses[cl.ClauseRef] = ui.ClauseView{
			System: cl.SystemName, Level: cl.Level, Basis: cl.Basis, Text: cl.ClauseText,
		}
	}
	byTask := map[string][]string{}
	for _, f := range res.Findings {
		if saved, ok := confirmedByID[f.FindingID]; ok && saved.ReviewStatus != model.ReviewPending {
			f.ReviewStatus = saved.ReviewStatus
			f.ConfirmedBy = saved.ConfirmedBy
			f.ConfirmedAt = saved.ConfirmedAt
			f.ReceiptID = saved.ReceiptID
		}
		byTask[f.TaskID] = append(byTask[f.TaskID], f.FindingID)
		view := ui.FindingView{
			FindingID: f.FindingID, BatchNo: f.BatchNo, TaskID: f.TaskID,
			DeptName: f.DeptName, CheckItemCode: f.CheckItemCode, CheckItemName: f.CheckItemName,
			DefectType: f.DefectType, Quote: f.Quote, ClauseRef: f.ClauseRef,
			ClauseBasis: f.ClauseBasis, ClauseText: f.ClauseText,
			EvidenceRefs:  append([]string{}, f.EvidenceRefs...),
			EvidenceLines: append([]int{}, f.EvidenceLines...),
			ModelMeta:     f.ModelMeta, ReviewStatus: f.ReviewStatus,
			ConfirmedBy: f.ConfirmedBy, SourceFile: f.SourceFile, SourceLine: f.SourceLine,
			Reporter: f.Reporter, OverdueDays: f.OverdueDays,
		}
		if !f.ConfirmedAt.IsZero() {
			view.ConfirmedAt = f.ConfirmedAt.Format(time.RFC3339)
		}
		if f.ReceiptID != "" {
			view.ReceiptID = f.ReceiptID
		}
		if !f.OccurredAt.IsZero() {
			view.OccurredAt = f.OccurredAt.Format(time.RFC3339)
		}
		snap.Findings = append(snap.Findings, view)
	}
	for _, st := range res.Tasks {
		refs := make([]string, 0, len(st.Task.CheckItems))
		for _, item := range st.Task.CheckItems {
			refs = append(refs, item.ClauseRef)
		}
		d := engine.Derive(st)
		snap.Tasks = append(snap.Tasks, ui.TaskView{
			BatchNo: st.Task.BatchNo, TaskID: st.Task.TaskID,
			DeptCode: st.Task.DeptCode, DeptName: st.Task.DeptName,
			EvidenceMode: string(st.Task.EvidenceMode),
			Deadline:     st.Task.Deadline.Format("2006-01-02 15:04"),
			State:        string(st.State), OverdueDays: st.OverdueDays,
			Next:       string(d.Blocker) + " · " + d.Owner,
			ClauseRefs: refs, Revision: st.Task.Revision,
			FindingIDs: byTask[st.Task.TaskID], BasisIssue: st.RejectReason,
			IssuedAt:    st.Task.IssuedAt.Format("2006-01-02 15:04"),
			ReportCount: st.ReportCount,
		})
	}
	for _, a := range res.Audits {
		snap.Audits = append(snap.Audits, ui.AuditView{
			Time:  a.OccurredAt.Format("2006-01-02 15:04:05"),
			Actor: a.Actor.OperatorName, Action: a.Action,
			From: string(a.From), To: string(a.To), Detail: a.Detail,
		})
	}
	rows := make([]export.ProgressRow, 0, len(snap.Tasks))
	for _, t := range snap.Tasks {
		rows = append(rows, export.ProgressRow{
			BatchNo: t.BatchNo, TaskID: t.TaskID, DeptName: t.DeptName,
			State: t.State, OverdueDays: t.OverdueDays,
			ClauseRef: strings.Join(t.ClauseRefs, " / "),
		})
	}
	for _, d := range export.AggregateUrges(rows) {
		snap.UrgeDrafts = append(snap.UrgeDrafts, ui.UrgeDraftView{
			BatchNo: d.BatchNo, DeptName: d.DeptName, TaskIDs: d.TaskIDs,
			MaxOverdueDays: d.MaxOverdueDays, Text: export.UrgeText(d),
		})
	}
	return snap, nil
}

// Confirm 实现 ui.Provider：人工确认闸 + G2 硬校验 + 幂等写回。
func (p *RuntimeProvider) Confirm(req ui.ConfirmRequest) ui.ConfirmResult {
	if !req.Confirmed {
		return ui.ConfirmResult{ErrorCode: ui.ErrCodeNotConfirmed, Message: "未勾选「已人工复核」，不得写回"}
	}
	operator := strings.TrimSpace(req.ConfirmedBy)
	if operator == "" {
		return ui.ConfirmResult{ErrorCode: ui.ErrCodeNoOperator, Message: "缺少确认人工号，不得写回"}
	}
	if len(req.FindingIDs) == 0 {
		return ui.ConfirmResult{ErrorCode: ui.ErrCodeBadFinding, Message: "没有待确认的结论"}
	}
	res, err := p.replay()
	if err != nil {
		return ui.ConfirmResult{ErrorCode: "QC_CONFIRM_REPLAY", Message: err.Error()}
	}
	byID := map[string]model.Finding{}
	for _, f := range res.Findings {
		byID[f.FindingID] = f
	}
	targets := make([]model.Finding, 0, len(req.FindingIDs))
	for _, id := range req.FindingIDs {
		f, ok := byID[id]
		if !ok {
			return ui.ConfirmResult{ErrorCode: ui.ErrCodeBadFinding, Message: "结论不存在：" + id}
		}
		if f.ReviewStatus != model.ReviewPending {
			return ui.ConfirmResult{ErrorCode: ui.ErrCodeBadFinding, Message: "结论已处理，不能重复确认：" + id}
		}
		check := clause.ValidateWriteBack(f, operator, p.Now())
		if !check.Passed {
			return ui.ConfirmResult{ErrorCode: "G2_WRITE_BACK_BLOCKED", Message: check.Reason}
		}
		targets = append(targets, f)
	}

	ids := append([]string{}, req.FindingIDs...)
	sort.Strings(ids)
	key := req.IdempotencyKey
	if key == "" {
		sum := sha256.Sum256([]byte(strings.Join(ids, ",") + "|" + operator + "|" + p.Batch))
		key = hex.EncodeToString(sum[:])
	}
	if p.Store != nil {
		rec, ok, err := p.Store.ReceiptByKey(key)
		if err != nil {
			return ui.ConfirmResult{ErrorCode: "QC_SINK_ERROR", Message: err.Error()}
		}
		if ok {
			return ui.ConfirmResult{ReceiptID: rec.ReceiptID, Duplicate: true, ConfirmedIDs: req.FindingIDs, ConfirmedAt: rec.AcceptedAt.Format(time.RFC3339)}
		}
	}
	if p.Client == nil {
		return ui.ConfirmResult{ErrorCode: qcsystem.ErrorCodeConfig, Message: "未配置院内质控系统，写回已禁用；本地结论保持待人工确认"}
	}

	byTask := map[string]int{}
	for i := range targets {
		byTask[targets[i].TaskID]++
	}
	var receiptID, at string
	tasks := make([]string, 0, len(byTask))
	for id := range byTask {
		tasks = append(tasks, id)
	}
	sort.Strings(tasks)
	for _, taskID := range tasks {
		group := make([]model.Finding, 0, byTask[taskID])
		for _, f := range targets {
			if f.TaskID == taskID {
				group = append(group, f)
			}
		}
		rev := group[0].CatalogVersion
		_ = rev // revision 从检查单定义取，由 Store 幂等键最终约束
		rec, err := p.Client.WriteResults(context.Background(), p.Batch, taskID, revisionOf(res, taskID), group)
		if err != nil {
			return ui.ConfirmResult{ErrorCode: qcsystem.CodeOf(err), Message: err.Error()}
		}
		receiptID, at = rec.ReceiptID, rec.AcceptedAt.Format(time.RFC3339)
		r2, err := p.Client.UpdateStatus(context.Background(), p.Batch, taskID, revisionOf(res, taskID), model.StatePendingReview)
		if err != nil {
			return ui.ConfirmResult{ErrorCode: qcsystem.CodeOf(err), Message: err.Error()}
		}
		receiptID, at = r2.ReceiptID, r2.AcceptedAt.Format(time.RFC3339)
	}
	confirmedAt, _ := time.Parse(time.RFC3339, at)
	for _, f := range targets {
		f.ReviewStatus = model.ReviewConfirmed
		f.ConfirmedBy = operator
		f.ConfirmedAt = confirmedAt
		f.ReceiptID = receiptID
		if p.Store != nil {
			_ = p.Store.SaveFinding(f)
		}
	}
	return ui.ConfirmResult{ReceiptID: receiptID, ConfirmedIDs: req.FindingIDs, ConfirmedAt: at}
}

func revisionOf(r *ReplayResult, taskID string) int {
	for _, st := range r.Tasks {
		if st.Task.TaskID == taskID {
			return st.Task.Revision
		}
	}
	return 1
}

func (p *RuntimeProvider) replay() (*ReplayResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return RunReplay(ReplayOptions{Batch: p.Batch, Fixtures: p.Fixtures, Now: p.Now()})
}

// receiptSinkAdapter 把仓储方法接到出站客户端定义的接口。
type receiptSinkAdapter struct{ st *store.Store }

func (a *receiptSinkAdapter) SaveReceipt(_ context.Context, r model.Receipt) error {
	return a.st.SaveReceipt(r)
}
func (a *receiptSinkAdapter) ReceiptByIdempotencyKey(_ context.Context, key string) (*model.Receipt, bool) {
	r, ok, err := a.st.ReceiptByKey(key)
	if err != nil || !ok {
		return nil, false
	}
	return &r, true
}

type taskSinkAdapter struct{ st *store.Store }

func (a *taskSinkAdapter) UpsertBatchTasks(_ context.Context, tasks []model.InspectionTask) error {
	for _, t := range tasks {
		if err := a.st.SaveTask(t); err != nil {
			return err
		}
	}
	return nil
}

// Ensure 编译期接口检查。
var _ ui.Provider = (*RuntimeProvider)(nil)
var _ qcsystem.ReceiptSink = (*receiptSinkAdapter)(nil)
var _ qcsystem.TaskSink = (*taskSinkAdapter)(nil)

// DescribeConfig 返回给 doctor 子命令的配置摘要（不含令牌）。
func DescribeConfig() string {
	_, qcErr := qcsystem.ConfigFromEnv()
	if qcErr != nil {
		return fmt.Sprintf("质控系统出站：未配置（%s），界面转只读本地缓存", qcErr)
	}
	return "质控系统出站：已配置（令牌只在进程内存）"
}
