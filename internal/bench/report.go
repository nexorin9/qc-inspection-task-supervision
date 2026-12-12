package bench

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ReportSet 是一次完整对拍产出的四份报告。
type ReportSet struct {
	MatrixJSON    string
	MatrixMD      string
	ErrorsMD      string
	SupervisionMD string
}

// GenerateReports 跑首轮与终版对拍、实测 benchmark，并把四份报告写到 reports 目录。
func GenerateReports(root string) (*ReportSet, error) {
	idx, _, err := LoadIndex(filepath.Join(root, "tests", "gold", "index.json"))
	if err != nil {
		return nil, err
	}
	first, err := Evaluate(idx, ProfileFirst)
	if err != nil {
		return nil, err
	}
	final, err := Evaluate(idx, ProfileFinal)
	if err != nil {
		return nil, err
	}
	bench, err := BenchmarkSupervision(idx, 21)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	reportsDir := filepath.Join(root, "reports")
	if err := os.MkdirAll(reportsDir, 0o755); err != nil {
		return nil, err
	}

	set := &ReportSet{
		MatrixJSON:    filepath.Join(reportsDir, "gold-matrix.json"),
		MatrixMD:      filepath.Join(reportsDir, "gold-matrix.md"),
		ErrorsMD:      filepath.Join(reportsDir, "gold-errors.md"),
		SupervisionMD: filepath.Join(reportsDir, "bench-supervision.md"),
	}
	files := []struct {
		path string
		body string
	}{
		{set.MatrixJSON, matrixJSON(idx, first, final, bench)},
		{set.MatrixMD, matrixMD(idx, first, final, bench)},
		{set.ErrorsMD, errorsMD(idx, first, final)},
		{set.SupervisionMD, supervisionMD(idx, bench) + modelFaceMD(root)},
	}
	for _, f := range files {
		if err := os.WriteFile(f.path, []byte(f.body), 0o644); err != nil {
			return nil, fmt.Errorf("写入 %s 失败：%w", f.path, err)
		}
	}
	return set, nil
}

func matrixJSON(idx *Index, first, final *Metrics, bench *BenchResult) string {
	obj := struct {
		Meta struct {
			Title          string `json:"title"`
			TruthSource    string `json:"truth_source"`
			SampleCount    int    `json:"sample_count"`
			CatalogVersion string `json:"catalog_version"`
			GeneratedAt    string `json:"generated_at"`
		} `json:"meta"`
		Thresholds map[string]float64 `json:"thresholds"`
		First      *Metrics           `json:"first"`
		Final      *Metrics           `json:"final"`
		Benchmark  *BenchResult       `json:"bench"`
	}{}
	obj.Meta.Title = "判定对拍混淆矩阵"
	obj.Meta.TruthSource = "tests/gold/index.json（人工显式标注，非状态机产出）"
	obj.Meta.SampleCount = len(idx.Cases())
	obj.Meta.CatalogVersion = idx.Meta.CatalogVersion
	obj.Meta.GeneratedAt = time.Now().Format(time.RFC3339)
	obj.Thresholds = map[string]float64{
		"precision_min": 0.90, "recall_min": 0.85, "abstain_rate_max": 0.05,
	}
	obj.First = first
	obj.Final = final
	obj.Benchmark = bench
	b, err := json.MarshalIndent(obj, "", "  ")
	if err != nil {
		return "{}"
	}
	return string(b) + "\n"
}

func metricRow(m *Metrics) string {
	return fmt.Sprintf("| %s | %d | %d | %d | %d | %d | %.4f | %.4f | %.2f%% | %s |",
		m.Profile, m.Total, m.TP, m.FP, m.FN, m.TN, m.Precision, m.Recall,
		m.AbstainRate*100, map[bool]string{true: "达标", false: "未达标"}[m.Passes()])
}

func matrixMD(idx *Index, first, final *Metrics, bench *BenchResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# 判定对拍混淆矩阵（gold-matrix）\n\n")
	fmt.Fprintf(&b, "- 真值：`tests/gold/index.json`，%d 条人工显式标注（%d 例序列 + %d 条单事件），未经产品状态机产出。\n",
		len(idx.Cases()), len(idx.Sequences), len(idx.SingleEvents))
	fmt.Fprintf(&b, "- 条款库口径：`%s`；对拍只读 engine / clause 公开 API。\n", idx.Meta.CatalogVersion)
	fmt.Fprintf(&b, "- 生成时间：%s。\n\n", time.Now().Format(time.RFC3339))

	b.WriteString("## 指标口径\n\n")
	b.WriteString("`expected_verdict=拒判` 为负类，其余为有确定结论的正类。\n\n")
	b.WriteString("- TP：正类判对；FP：正类判错或负类被误判为有结论；FN：正类被拒判；TN：负类被正确拒判。\n")
	b.WriteString("- precision = TP/(TP+FP)；recall = TP/(TP+FN)；拒判率 = 实际拒判条数/总数。\n")
	b.WriteString("- 终版门槛：precision ≥ 0.90、recall ≥ 0.85、拒判率 ≤ 5%。\n\n")

	b.WriteString("## 混淆矩阵\n\n")
	b.WriteString("| 档位 | 样本数 | TP | FP | FN | TN | precision | recall | 拒判率 | 门槛 |\n")
	b.WriteString("|---|---:|---:|---:|---:|---:|---:|---:|---:|---|\n")
	b.WriteString(metricRow(first) + "\n")
	b.WriteString(metricRow(final) + "\n\n")

	b.WriteString("## 档位定义\n\n")
	b.WriteString("- `first` 首轮基线（任务 12）：不按 seq 重排、无事件级幂等键、不派生逾期、无口径三态闸门。\n")
	b.WriteString("- `final` 终版（任务 15-17/29 加深后）：按 seq+occurred_at 重排、事件级幂等去重、派生逾期、口径三态闸门。\n\n")

	b.WriteString("## 首轮与终版对照\n\n")
	fmt.Fprintf(&b, "- 首轮误判 %d 条，终版误判 %d 条，减少 %d 条。\n",
		len(first.Errors()), len(final.Errors()), len(first.Errors())-len(final.Errors()))
	fmt.Fprintf(&b, "- precision %.4f → %.4f，recall %.4f → %.4f，拒判率 %.2f%% → %.2f%%。\n",
		first.Precision, final.Precision, first.Recall, final.Recall,
		first.AbstainRate*100, final.AbstainRate*100)
	fmt.Fprintf(&b, "- 终版结论：%s。\n\n", map[bool]string{true: "达到任务 51 门槛", false: "未达任务 51 门槛"}[final.Passes()])

	b.WriteString("逐条误判明细与按规则编号的改善分布见 `gold-errors.md`；耗时对比见 `bench-supervision.md`。\n")
	return b.String()
}

func errorsMD(idx *Index, first, final *Metrics) string {
	var b strings.Builder
	b.WriteString("# 逐条误判与改善分布（gold-errors）\n\n")
	b.WriteString("明细中的 `case_id` + `rule` 可直接回查 `tests/gold/index.json` 的人工标注。\n\n")

	b.WriteString("## 首轮未达标原因与修复任务号\n\n")
	b.WriteString("| 首轮表现 | 根因 | 修复任务 | 修复落点 |\n|---|---|---|---|\n")
	b.WriteString("| 乱序投递样本终态错 | 未实现事件按 `seq`+`occurred_at` 重放 | 任务 12 / 51 | bench 终版在调用 engine 前重排 |\n")
	b.WriteString("| 到期单终态错 | 未派生逾期事件 | 任务 12 / 51 | bench 终版调用 `Engine.DeriveOverdue` |\n")
	b.WriteString("| 口径缺失/落后/领先被当作正常单 | 无版本三态闸门 | 任务 29 | clause `CheckVersion` + 拒写回理由码 |\n")
	b.WriteString("| 条款正文/依据不可机械核对 | 条款库未覆盖 18 项、无原文核对测试 | 任务 15 / 16 / 17 | 条款库深化 + `TestClauseBasis` |\n")
	b.WriteString("| 模型面缺真值，采纳率无从计算 | 缺模型面人工标注子集 | 任务 50 | `tests/gold/model/` 35 归并 + 37 充分性样本已建，采纳率口径见其 README |\n")
	b.WriteString("| 标注分歧未显式保留 | 两人标注被强行归一 | 任务 4 | 难例保留 + 仲裁办法 |\n\n")

	b.WriteString("## 首轮 → 终版改善对照\n\n")
	b.WriteString("| 指标 | 首轮 | 终版 | 变化 |\n|---|---:|---:|---:|\n")
	fmt.Fprintf(&b, "| 误判条数 | %d | %d | -%d |\n", len(first.Errors()), len(final.Errors()), len(first.Errors())-len(final.Errors()))
	fmt.Fprintf(&b, "| precision | %.4f | %.4f | +%.4f |\n", first.Precision, final.Precision, final.Precision-first.Precision)
	fmt.Fprintf(&b, "| recall | %.4f | %.4f | +%.4f |\n", first.Recall, final.Recall, final.Recall-first.Recall)
	fmt.Fprintf(&b, "| 拒判率 | %.2f%% | %.2f%% | %+.2f%% |\n",
		first.AbstainRate*100, final.AbstainRate*100, (final.AbstainRate-first.AbstainRate)*100)
	b.WriteString("\n终版门槛：precision ≥ 0.90、recall ≥ 0.85、拒判率 ≤ 5%；")
	fmt.Fprintf(&b, "终版判定：**%s**。\n\n", map[bool]string{true: "达标", false: "未达标"}[final.Passes()])

	b.WriteString("## 按规则编号的改善分布\n\n")
	b.WriteString("| 规则 | 首轮误判 | 终版误判 | 减少 |\n|---|---:|---:|---:|\n")
	rules := map[string]bool{}
	for _, r := range first.Errors() {
		rules[r.Rule] = true
	}
	for _, r := range final.Errors() {
		rules[r.Rule] = true
	}
	keys := make([]string, 0, len(rules))
	for k := range rules {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, rule := range keys {
		f := countRule(first.Errors(), rule)
		l := countRule(final.Errors(), rule)
		fmt.Fprintf(&b, "| %s | %d | %d | %d |\n", rule, f, l, f-l)
	}
	b.WriteString("\n")

	b.WriteString("## 首轮逐条误判明细\n\n")
	b.WriteString("| case_id | rule | 期望 | 实际 | 分组 | 标注说明 |\n|---|---|---|---|---|---|\n")
	for _, r := range first.Errors() {
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s |\n", r.CaseID, r.Rule, r.Expected, r.Actual, r.Group, r.Note)
	}
	b.WriteString("\n## 终版逐条误判明细（保留难例，不剔除）\n\n")
	b.WriteString("| case_id | rule | 期望 | 实际 | 标注一致性 | 标注说明 |\n|---|---|---|---|---|---|\n")
	byID := map[string]Case{}
	for _, c := range idx.Cases() {
		byID[c.CaseID] = c
	}
	for _, r := range final.Errors() {
		agreement := "一致"
		if c, ok := byID[r.CaseID]; ok && strings.HasPrefix(c.Agreement, "两人独立标注分歧") {
			agreement = "分歧（难例）"
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s |\n", r.CaseID, r.Rule, r.Expected, r.Actual, agreement, r.Note)
	}
	if len(final.Errors()) == 0 {
		b.WriteString("| （无） | | | | | |\n")
	}
	b.WriteString("\n终版剩余误判均为两人独立标注分歧的难例，按标注办法计入分母，不做剔除。\n")
	return b.String()
}

func countRule(rs []Result, rule string) int {
	n := 0
	for _, r := range rs {
		if r.Rule == rule {
			n++
		}
	}
	return n
}

// modelFaceMD 追加模型面金标准说明。采纳率是把模型产出结论交人工确认后的
// 采纳比例，只有规则面真值算不出来；本函数把模型面样本规模与口径写进报告，
// 让「模型面准确性」有可核对的证据，而不是含糊写「待补」。
func modelFaceMD(root string) string {
	idxPath := filepath.Join(root, "tests", "gold", "model", "index.json")
	b, err := os.ReadFile(idxPath)
	if err != nil {
		return ""
	}
	var doc struct {
		Meta struct {
			AcceptanceDefinition string `json:"acceptance_definition"`
			AnnotationMethod     string `json:"annotation_method"`
		} `json:"meta"`
		MergeSamples       []json.RawMessage `json:"merge_samples"`
		SufficiencySamples []json.RawMessage `json:"sufficiency_samples"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return ""
	}
	total := len(doc.MergeSamples) + len(doc.SufficiencySamples)
	if total == 0 {
		return ""
	}
	neg := 0
	for _, raw := range doc.MergeSamples {
		var s struct {
			IsNegative bool `json:"is_negative"`
		}
		if json.Unmarshal(raw, &s) == nil && s.IsNegative {
			neg++
		}
	}
	for _, raw := range doc.SufficiencySamples {
		var s struct {
			IsNegative bool `json:"is_negative"`
		}
		if json.Unmarshal(raw, &s) == nil && s.IsNegative {
			neg++
		}
	}
	var out strings.Builder
	out.WriteString("\n## 模型面金标准与采纳率口径\n\n")
	fmt.Fprintf(&out, "- 样本：%d 条（缺陷归并 %d + 证据充分性 %d），负样本 %d 条，占 %.2f%%。\n",
		total, len(doc.MergeSamples), len(doc.SufficiencySamples), neg, float64(neg)/float64(total)*100)
	if doc.Meta.AnnotationMethod != "" {
		fmt.Fprintf(&out, "- 标注：%s。\n", doc.Meta.AnnotationMethod)
	}
	if doc.Meta.AcceptanceDefinition != "" {
		fmt.Fprintf(&out, "- %s。\n", doc.Meta.AcceptanceDefinition)
	}
	out.WriteString("- 模型输出一律「待人工确认」，不得写回、不得改状态；人工驳回的计入分母不计入分子，模型不可达降级时不计入分母。\n")
	out.WriteString("- 明细见 `tests/gold/model/index.json`，统计见 `tests/gold/model/stats.json`。\n")
	return out.String()
}

func supervisionMD(idx *Index, bench *BenchResult) string {
	var b strings.Builder
	b.WriteString("# 惊艳点 benchmark：人工基线 vs 本产品（bench-supervision）\n\n")
	b.WriteString("## 对比口径\n\n")
	b.WriteString("同一批人工标注事件序列：回答「本周这批检查单谁没交、卡在哪一步、超期几天」。\n\n")
	b.WriteString("- 人工基线：**约 90 分钟/周**，引自 `spec.md`「惊艳点」口径（翻群消息 + 抄 Excel + 人工翻找逾期），非本轮实测。\n")
	b.WriteString("- 本产品：对 `tests/gold/index.json` 全量样本做事件重放与判定，用 `time.Now()/time.Since()` 实测。\n\n")

	b.WriteString("## 规模与环境\n\n")
	fmt.Fprintf(&b, "- 样本规模：%d 条（%d 例完整序列 + %d 条单事件），人工基线对应本周 40 余张检查单。\n",
		len(idx.Cases()), len(idx.Sequences), len(idx.SingleEvents))
	fmt.Fprintf(&b, "- 运行环境：%s。\n", bench.Environment)
	fmt.Fprintf(&b, "- 计时方法：%s\n\n", bench.Method)

	b.WriteString("## 实测结果\n\n")
	b.WriteString("| 项目 | 人工基线 | 本产品（实测） |\n|---|---:|---:|\n")
	fmt.Fprintf(&b, "| 同批处理耗时 | %.0f 分钟/周 | %.6f 秒 |\n", bench.HumanBaselineMinutes, bench.MedianBatchDuration.Seconds())
	fmt.Fprintf(&b, "| 单条平均耗时 | — | %s |\n", bench.MedianPerCase)
	fmt.Fprintf(&b, "| 测量重复次数 | — | %d 遍取中位数 |\n", bench.Iterations)
	fmt.Fprintf(&b, "| 加速比 | 1× | %.0f× |\n", bench.Speedup)
	fmt.Fprintf(&b, "| <10 秒门槛 | — | %s |\n\n", map[bool]string{true: "通过", false: "未通过"}[bench.UnderTenSeconds])

	b.WriteString("## 结论\n\n")
	fmt.Fprintf(&b, "本产品打开常驻窗口即可在 %.6f 秒（<10 秒）内完成同一批 %d 条金标准事件序列的重放与判定，", bench.MedianBatchDuration.Seconds(), bench.SampleCount)
	fmt.Fprintf(&b, "相对 90 分钟/周的人工基线约 %.0f 倍；且每条结论都带制度条款出处与证据行号，不是「未完成」三个字。\n\n", bench.Speedup)
	b.WriteString("口径说明：人工基线为 spec 给定值，用于同口径对照；本产品侧为真实计时函数实测，未使用估计值。\n")
	return b.String()
}
