package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"qc-inspection-task-supervision/internal/model"
)

// summarizeSchema 约束「归并结论」的结构化输出。
// 最多三条，但每条必须带原话引用，保证三措辞归并后三条 quote 都被保留。
const summarizeSchema = `{
  "type": "object",
  "properties": {
    "items": {
      "type": "array",
      "minItems": 1,
      "maxItems": 3,
      "items": {
        "type": "object",
        "properties": {
          "defect_type": {"type": "string", "minLength": 1},
          "quote": {"type": "string", "minLength": 1},
          "clause_ref": {"type": "string", "minLength": 1}
        },
        "required": ["defect_type", "quote", "clause_ref"],
        "additionalProperties": false
      }
    }
  },
  "required": ["items"],
  "additionalProperties": false
}`

// judgeSchema 约束「证据充分性判定」的结构化输出。
// gaps 必须给出具体缺口，禁止用空泛结论糊弄。
const judgeSchema = `{
  "type": "object",
  "properties": {
    "sufficient": {"type": "boolean"},
    "category_matched": {"type": "boolean"},
    "gaps": {"type": "array", "items": {"type": "string"}},
    "reason": {"type": "string", "minLength": 1}
  },
  "required": ["sufficient", "category_matched", "gaps", "reason"],
  "additionalProperties": false
}`

// SummaryItem 是一条归并后的结论，quote 为原始材料中的原话。
type SummaryItem struct {
	DefectType string `json:"defect_type"`
	Quote      string `json:"quote"`
	ClauseRef  string `json:"clause_ref"`
}

// SummarizeConclusion 是归并结论。
type SummarizeConclusion struct {
	Items []SummaryItem `json:"items"`
}

// EvidenceJudgement 是证据充分性判定。
type EvidenceJudgement struct {
	Sufficient      bool     `json:"sufficient"`
	CategoryMatched bool     `json:"category_matched"`
	Gaps            []string `json:"gaps"`
	Reason          string   `json:"reason"`
}

// SummarizeResult / JudgeResult 都带一次调用的审计元数据。
type SummarizeResult struct {
	Conclusion *SummarizeConclusion
	Meta       model.ModelMeta
}

func (r SummarizeResult) ShouldAdvance() bool {
	return r.Meta.ResultStatus == StatusOK && r.Conclusion != nil
}

type JudgeResult struct {
	Conclusion *EvidenceJudgement
	Meta       model.ModelMeta
}

func (r JudgeResult) ShouldAdvance() bool {
	return r.Meta.ResultStatus == StatusOK && r.Conclusion != nil
}

// SummarizeInput 是归并结论的输入。
type SummarizeInput struct {
	BatchNo  string
	TaskID   string
	Revision int
	Findings []model.Finding
}

// SummarizeFindings 把多条措辞相近的结论归并，但保留每条原话引用。
// 不可达 / schema 不合法 / 规则模式时 Conclusion 为 nil，绝不产出结论。
func (c *Client) SummarizeFindings(ctx context.Context, in SummarizeInput) (SummarizeResult, error) {
	key := CallKey(in.BatchNo, in.TaskID, in.Revision)
	system := "你是院内质控检查结论归并器。把措辞相近的缺陷结论归并，最多三条；" +
		"每条必须原样保留输入中的 quote，不得改写或合并引用；clause_ref 取对应条款出处。"
	var b strings.Builder
	for i, f := range in.Findings {
		fmt.Fprintf(&b, "%d. 缺陷类型=%s；原话=%s；条款=%s\n", i+1, f.DefectType, f.Quote, f.ClauseRef)
	}
	out := c.call(ctx, system, b.String(), json.RawMessage(summarizeSchema), 800, key)
	if out.Status != StatusOK {
		return SummarizeResult{Meta: out.Meta}, nil
	}
	var conclusion SummarizeConclusion
	if json.Unmarshal([]byte(out.Content), &conclusion) != nil || len(conclusion.Items) == 0 {
		out.Meta.ResultStatus = StatusSchemaError
		_ = c.trace.Record(ctx, out.Meta)
		return SummarizeResult{Meta: out.Meta}, nil
	}
	// 二次校验：每条 quote 必须来自输入，防止模型改写引用。
	allowed := map[string]bool{}
	for _, f := range in.Findings {
		allowed[strings.TrimSpace(f.Quote)] = true
	}
	for _, item := range conclusion.Items {
		if !allowed[strings.TrimSpace(item.Quote)] {
			out.Meta.ResultStatus = StatusSchemaError
			_ = c.trace.Record(ctx, out.Meta)
			return SummarizeResult{Meta: out.Meta}, nil
		}
	}
	return SummarizeResult{Conclusion: &conclusion, Meta: out.Meta}, nil
}

// EvidenceInput 是证据充分性判定的输入。
type EvidenceInput struct {
	BatchNo          string
	TaskID           string
	Revision         int
	CheckItemCode    string
	DefectType       string
	ClauseText       string
	ExpectedCategory string
	EvidenceRefs     []string
	Quotes           []string
}

// JudgeEvidenceSufficiency 判定证据是否充分、类别是否相符，并给出具体缺口。
func (c *Client) JudgeEvidenceSufficiency(ctx context.Context, in EvidenceInput) (JudgeResult, error) {
	key := CallKey(in.BatchNo+"/evidence", in.TaskID, in.Revision)
	system := "你是院内质控证据判定器。按条款正文判断证据是否充分、缺陷类别是否相符；" +
		"不充分或类别不符时，gaps 必须列出具体缺口（缺哪份材料、哪条原话或哪个字段），不得空泛。"
	var b strings.Builder
	fmt.Fprintf(&b, "检查项=%s；缺陷类型=%s；期望类别=%s\n", in.CheckItemCode, in.DefectType, in.ExpectedCategory)
	fmt.Fprintf(&b, "条款正文=%s\n", in.ClauseText)
	fmt.Fprintf(&b, "证据引用=%s\n", strings.Join(in.EvidenceRefs, "、"))
	fmt.Fprintf(&b, "原话=%s\n", strings.Join(in.Quotes, " | "))
	out := c.call(ctx, system, b.String(), json.RawMessage(judgeSchema), 600, key)
	if out.Status != StatusOK {
		return JudgeResult{Meta: out.Meta}, nil
	}
	var conclusion EvidenceJudgement
	if json.Unmarshal([]byte(out.Content), &conclusion) != nil {
		out.Meta.ResultStatus = StatusSchemaError
		_ = c.trace.Record(ctx, out.Meta)
		return JudgeResult{Meta: out.Meta}, nil
	}
	return JudgeResult{Conclusion: &conclusion, Meta: out.Meta}, nil
}
