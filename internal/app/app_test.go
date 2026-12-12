package app

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"qc-inspection-task-supervision/internal/model"
	"qc-inspection-task-supervision/internal/ui"
)

// 固定判定时点跑两次，核验总集成层与主路径完全确定。
func TestRunReplayDeterministic(t *testing.T) {
	now := time.Date(2026, 11, 21, 9, 0, 0, 0, CNLocation)
	opts := ReplayOptions{Batch: "示例批次", Fixtures: fixturesDir(t), Now: now}
	a, err := RunReplay(opts)
	if err != nil {
		t.Fatal(err)
	}
	b, err := RunReplay(opts)
	if err != nil {
		t.Fatal(err)
	}
	ja, _ := json.Marshal(struct {
		Tasks    interface{}        `json:"tasks"`
		Findings []model.Finding    `json:"findings"`
		Audits   []model.AuditEntry `json:"audits"`
	}{Tasks: a.Tasks, Findings: a.Findings, Audits: a.Audits})
	jb, _ := json.Marshal(struct {
		Tasks    interface{}        `json:"tasks"`
		Findings []model.Finding    `json:"findings"`
		Audits   []model.AuditEntry `json:"audits"`
	}{Tasks: b.Tasks, Findings: b.Findings, Audits: b.Audits})
	if string(ja) != string(jb) {
		t.Fatal("同一批固定输入两次重放的结果不一致")
	}
	if len(a.Findings) == 0 {
		t.Fatal("示例批次应产出至少一条带条款依据的结论")
	}
	for _, f := range a.Findings {
		if f.ClauseRef == "" || f.ClauseBasis == "" || len(f.EvidenceRefs) == 0 {
			t.Fatalf("结论 %s 缺少条款出处/依据/证据行号", f.FindingID)
		}
	}
}

// 人工确认闸：未勾选、缺工号均不得进入写回路径。
func TestConfirmGateRejectsUnconfirmed(t *testing.T) {
	p := &RuntimeProvider{Batch: "示例批次", Fixtures: fixturesDir(t), Now: func() time.Time { return time.Now() }}
	r := p.Confirm(ui.ConfirmRequest{FindingIDs: []string{"F-any"}, Confirmed: false, ConfirmedBy: "E1024"})
	if r.ErrorCode != ui.ErrCodeNotConfirmed {
		t.Fatalf("未勾选应被闸门拒绝，实际 %+v", r)
	}
	r = p.Confirm(ui.ConfirmRequest{FindingIDs: []string{"F-any"}, Confirmed: true, ConfirmedBy: " "})
	if r.ErrorCode != ui.ErrCodeNoOperator {
		t.Fatalf("缺工号应被闸门拒绝，实际 %+v", r)
	}
}

func fixturesDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("..", "..", "tests", "fixtures", "batch"))
	if err != nil {
		t.Fatal(err)
	}
	return dir
}
