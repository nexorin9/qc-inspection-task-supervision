// Package bench 用人工金标准对拍规则内核，产出混淆矩阵与误判明细。
//
// 真值只来自 tests/gold/index.json 的人工显式标注；本包只读 internal/engine
// 与 internal/clause 的公开 API，不修改引擎、不生成真值。
package bench

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"qc-inspection-task-supervision/internal/clause"
	"qc-inspection-task-supervision/internal/engine"
	"qc-inspection-task-supervision/internal/model"
)

// 判定取值：除模型状态枚举外，系统可显式给出两种非状态结论。
const (
	// VerdictAbstain 拒判：口径缺失/落后/领先等导致系统显式放弃判定。
	VerdictAbstain = "拒判"
	// VerdictUnhandled 不可处理：未知 topic 或批次内无此单，入不可处理队列。
	VerdictUnhandled = "不可处理"
)

// Index 是 tests/gold/index.json 的结构。
type Index struct {
	SchemaVersion string `json:"schema_version"`
	Meta          struct {
		Title             string   `json:"title"`
		CatalogVersion    string   `json:"catalog_version"`
		VerdictVocabulary []string `json:"verdict_vocabulary"`
	} `json:"meta"`
	Sequences    []Case `json:"sequences"`
	SingleEvents []Case `json:"single_events"`
}

// Case 是一条人工标注样本。
type Case struct {
	CaseID          string `json:"case_id"`
	Group           string `json:"group"`
	Rule            string `json:"rule"`
	IsNegative      bool   `json:"is_negative"`
	ExpectedVerdict string `json:"expected_verdict"`
	ExpectedBasis   string `json:"expected_basis"`
	Source          string `json:"source"`
	AnnotatorRole   string `json:"annotator_role"`
	Agreement       string `json:"agreement"`
	Note            string `json:"note"`
	Input           Input  `json:"input"`
}

// Input 是喂给引擎的原始输入。
type Input struct {
	BatchNo         string      `json:"batch_no"`
	Task            TaskJSON    `json:"task"`
	Events          []EventJSON `json:"events"`
	InitialEvents   []EventJSON `json:"initial_events"`
	Event           *EventJSON  `json:"event"`
	DeriveOverdueAt *time.Time  `json:"derive_overdue_at"`
}

// TaskJSON 是检查单的 JSON 形态。
type TaskJSON struct {
	BatchNo        string          `json:"batch_no"`
	TaskID         string          `json:"task_id"`
	Revision       int             `json:"revision"`
	Deadline       time.Time       `json:"deadline"`
	CatalogVersion string          `json:"catalog_version"`
	DeptCode       string          `json:"dept_code"`
	DeptName       string          `json:"dept_name"`
	IssuedAt       time.Time       `json:"issued_at"`
	CheckItems     []CheckItemJSON `json:"check_items"`
}

// CheckItemJSON 是检查项的 JSON 形态。
type CheckItemJSON struct {
	Code       string `json:"code"`
	Name       string `json:"name"`
	ClauseRef  string `json:"clause_ref"`
	ClauseText string `json:"clause_text"`
}

// ActorJSON 是事件操作人的 JSON 形态。
type ActorJSON struct {
	OperatorID   string `json:"operator_id"`
	OperatorName string `json:"operator_name"`
	Role         string `json:"role"`
}

// EventJSON 是事件的 JSON 形态。
type EventJSON struct {
	EventID     string            `json:"event_id"`
	Seq         int               `json:"seq"`
	Topic       string            `json:"topic"`
	OccurredAt  time.Time         `json:"occurred_at"`
	Actor       ActorJSON         `json:"actor"`
	Revision    int               `json:"revision"`
	Payload     map[string]string `json:"payload"`
	Fingerprint string            `json:"fingerprint"`
	BatchNo     string            `json:"batch_no"`
	TaskID      string            `json:"task_id"`
}

// Profile 是对拍档位。
//
// first  = 首轮基线（任务 12 时的最小可用规则）：不按 seq 重排、不做事件级
//
//	幂等去重、不派生逾期、不做口径三态闸门。
//
// final  = 终版（任务 15-17/29 加深后）：按 seq+occurred_at 重排、事件级幂等
//
//	去重、派生逾期、口径三态闸门。
type Profile string

const (
	ProfileFirst Profile = "first"
	ProfileFinal Profile = "final"
)

// Result 是逐条对拍结果。
type Result struct {
	CaseID     string `json:"case_id"`
	Group      string `json:"group"`
	Rule       string `json:"rule"`
	Kind       string `json:"kind"`
	IsNegative bool   `json:"is_negative"`
	Expected   string `json:"expected"`
	Actual     string `json:"actual"`
	Correct    bool   `json:"correct"`
	Note       string `json:"note"`
}

// Metrics 是混淆矩阵与门槛指标。
//
// 口径：expected=拒判 视为负类；其余为有确定结论的正类。
// TP=正类判对；FP=正类判错或负类被误判为有结论；FN=正类被拒判；
// TN=负类被正确拒判。precision=TP/(TP+FP)，recall=TP/(TP+FN)，
// 拒判率=实际判为拒判的条数/总数。
type Metrics struct {
	Profile      string   `json:"profile"`
	Total        int      `json:"total"`
	TP           int      `json:"tp"`
	FP           int      `json:"fp"`
	FN           int      `json:"fn"`
	TN           int      `json:"tn"`
	AbstainCount int      `json:"abstain_count"`
	Precision    float64  `json:"precision"`
	Recall       float64  `json:"recall"`
	AbstainRate  float64  `json:"abstain_rate"`
	Results      []Result `json:"results"`
}

// LoadIndex 从给定路径读取金标准；路径为空时向上查找 tests/gold/index.json。
func LoadIndex(path string) (*Index, string, error) {
	if path == "" {
		root, err := FindProjectRoot()
		if err != nil {
			return nil, "", err
		}
		path = filepath.Join(root, "tests", "gold", "index.json")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, "", fmt.Errorf("读取金标准失败：%w", err)
	}
	var idx Index
	if err := json.Unmarshal(b, &idx); err != nil {
		return nil, "", fmt.Errorf("解析金标准失败：%w", err)
	}
	return &idx, path, nil
}

// FindProjectRoot 向上查找同时含 go.mod 与 tests/gold/index.json 的项目根。
func FindProjectRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for i := 0; i < 8; i++ {
		if _, e1 := os.Stat(filepath.Join(dir, "go.mod")); e1 == nil {
			if _, e2 := os.Stat(filepath.Join(dir, "tests", "gold", "index.json")); e2 == nil {
				return dir, nil
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "", fmt.Errorf("未找到项目根（需同时含 go.mod 与 tests/gold/index.json）")
}

// Cases 返回全部样本（序列在前，单事件在后）。
func (idx *Index) Cases() []Case {
	out := make([]Case, 0, len(idx.Sequences)+len(idx.SingleEvents))
	out = append(out, idx.Sequences...)
	out = append(out, idx.SingleEvents...)
	return out
}

func toModelTask(t TaskJSON) model.InspectionTask {
	items := make([]model.CheckItem, 0, len(t.CheckItems))
	for _, it := range t.CheckItems {
		items = append(items, model.CheckItem{
			Code: it.Code, Name: it.Name, ClauseRef: it.ClauseRef, ClauseText: it.ClauseText,
		})
	}
	return model.InspectionTask{
		BatchNo: t.BatchNo, TaskID: t.TaskID, CheckItems: items,
		Revision: t.Revision, Deadline: t.Deadline, CatalogVersion: t.CatalogVersion,
		DeptCode: t.DeptCode, DeptName: t.DeptName, IssuedAt: t.IssuedAt,
	}
}

func toModelEvent(e EventJSON) model.TaskEvent {
	return model.TaskEvent{
		EventID: e.EventID, BatchNo: e.BatchNo, TaskID: e.TaskID, Seq: e.Seq,
		Topic: e.Topic, OccurredAt: e.OccurredAt,
		Actor: model.Actor{
			OperatorID: e.Actor.OperatorID, OperatorName: e.Actor.OperatorName, Role: e.Actor.Role,
		},
		Revision: e.Revision, Payload: e.Payload, Fingerprint: e.Fingerprint,
	}
}

func sortedEvents(events []EventJSON) []EventJSON {
	out := append([]EventJSON(nil), events...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Seq != out[j].Seq {
			return out[i].Seq < out[j].Seq
		}
		return out[i].OccurredAt.Before(out[j].OccurredAt)
	})
	return out
}

// runCase 在给定档位下重放一条样本，返回系统结论。
func runCase(cat *clause.Catalog, c Case, p Profile) string {
	task := toModelTask(c.Input.Task)
	e := engine.New()
	if err := e.LoadTask(task); err != nil {
		return VerdictUnhandled
	}

	if p == ProfileFinal {
		// G8 口径三态闸门：缺失/落后/领先一律拒判，不静默按当前口径处理。
		if vc := cat.CheckVersion(task); !vc.Passed {
			return VerdictAbstain
		}
		// G1 条款未登记闸门：挂接了检查项但条款出处未登记时拒判。
		if len(task.CheckItems) > 0 {
			if tv := cat.ValidateTask(task); !tv.Passed {
				for _, iv := range tv.Items {
					if iv.Unregistered {
						return VerdictAbstain
					}
				}
			}
		}
	}

	events := append([]EventJSON(nil), c.Input.Events...)
	if len(events) == 0 {
		events = append(events, c.Input.InitialEvents...)
		if c.Input.Event != nil {
			events = append(events, *c.Input.Event)
		}
	}
	if p == ProfileFinal {
		events = sortedEvents(events)
	}

	for i, ej := range events {
		ev := toModelEvent(ej)
		if p == ProfileFinal {
			ev.IdempotencyKey = model.EventIdempotencyKey(ev)
		} else {
			// 首轮最小实现：未接事件级幂等键，重复投递会被当作新事件。
			ev.IdempotencyKey = ""
			if len(ev.Fingerprint) > 0 {
				ev.Fingerprint = fmt.Sprintf("%s#%d", ev.Fingerprint, i)
			}
		}
		_ = e.Apply(ev)
	}

	if p == ProfileFinal && c.Input.DeriveOverdueAt != nil {
		e.DeriveOverdue(*c.Input.DeriveOverdueAt)
	}

	if len(e.Unhandled()) > 0 {
		return VerdictUnhandled
	}
	st, err := e.Task(task.BatchNo, task.TaskID)
	if err != nil {
		return VerdictUnhandled
	}
	return string(st.State)
}

// Evaluate 对全部样本跑一遍指定档位，返回指标与逐条结果。
func Evaluate(idx *Index, p Profile) (*Metrics, error) {
	cat, err := clause.Load()
	if err != nil {
		return nil, err
	}
	m := &Metrics{Profile: string(p)}
	for _, group := range []struct {
		kind  string
		cases []Case
	}{
		{"sequence", idx.Sequences},
		{"single_event", idx.SingleEvents},
	} {
		for _, c := range group.cases {
			actual := runCase(cat, c, p)
			correct := actual == c.ExpectedVerdict
			m.Results = append(m.Results, Result{
				CaseID: c.CaseID, Group: c.Group, Rule: c.Rule, Kind: group.kind,
				IsNegative: c.IsNegative, Expected: c.ExpectedVerdict, Actual: actual,
				Correct: correct, Note: c.Note,
			})
			switch {
			case c.ExpectedVerdict == VerdictAbstain && actual == VerdictAbstain:
				m.TN++
			case c.ExpectedVerdict == VerdictAbstain:
				m.FP++
			case actual == VerdictAbstain:
				m.FN++
			case correct:
				m.TP++
			default:
				m.FP++
			}
			if actual == VerdictAbstain {
				m.AbstainCount++
			}
		}
	}
	m.Total = len(m.Results)
	if m.TP+m.FP > 0 {
		m.Precision = float64(m.TP) / float64(m.TP+m.FP)
	}
	if m.TP+m.FN > 0 {
		m.Recall = float64(m.TP) / float64(m.TP+m.FN)
	}
	if m.Total > 0 {
		m.AbstainRate = float64(m.AbstainCount) / float64(m.Total)
	}
	return m, nil
}

// Errors 返回误判明细（case_id + rule + 期望 + 实际）。
func (m *Metrics) Errors() []Result {
	var out []Result
	for _, r := range m.Results {
		if !r.Correct {
			out = append(out, r)
		}
	}
	return out
}

// Passes 判断终版门槛：precision≥0.90、recall≥0.85、拒判率≤5%。
func (m *Metrics) Passes() bool {
	return m.Precision >= 0.90 && m.Recall >= 0.85 && m.AbstainRate <= 0.05
}

// Summary 返回一段可读摘要。
func (m *Metrics) Summary() string {
	return fmt.Sprintf("%s: n=%d TP=%d FP=%d FN=%d TN=%d precision=%.4f recall=%.4f abstain=%.4f",
		strings.ToUpper(m.Profile), m.Total, m.TP, m.FP, m.FN, m.TN, m.Precision, m.Recall, m.AbstainRate)
}
