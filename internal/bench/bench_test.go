package bench

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEvaluate(t *testing.T) {
	idx, _, err := LoadIndex("")
	if err != nil {
		t.Fatal(err)
	}
	cases := idx.Cases()
	if len(idx.Sequences) < 50 || len(idx.SingleEvents) < 60 {
		t.Fatalf("金标准规模不足：序列 %d，单事件 %d", len(idx.Sequences), len(idx.SingleEvents))
	}
	neg := 0
	for _, c := range cases {
		if c.IsNegative {
			neg++
		}
	}
	if float64(neg)/float64(len(cases)) < 0.5 {
		t.Fatalf("负样本占比不足：%d/%d", neg, len(cases))
	}

	first, err := Evaluate(idx, ProfileFirst)
	if err != nil {
		t.Fatal(err)
	}
	final, err := Evaluate(idx, ProfileFinal)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("首轮：%s", first.Summary())
	t.Logf("终版：%s", final.Summary())

	if first.Passes() {
		t.Errorf("首轮基线应未达门槛，实际 %s", first.Summary())
	}
	if !final.Passes() {
		t.Errorf("终版应达门槛，实际 %s", final.Summary())
	}
	if final.AbstainRate > 0.05 {
		t.Errorf("拒判率 %.4f 超过 5%%", final.AbstainRate)
	}
	if len(final.Errors()) > len(first.Errors()) {
		t.Errorf("终版误判数不应多于首轮：%d > %d", len(final.Errors()), len(first.Errors()))
	}
}

func TestBenchmark(t *testing.T) {
	idx, _, err := LoadIndex("")
	if err != nil {
		t.Fatal(err)
	}
	res, err := BenchmarkSupervision(idx, 3)
	if err != nil {
		t.Fatal(err)
	}
	if res.SampleCount != len(idx.Cases()) || res.MedianBatchDuration <= 0 {
		t.Fatalf("计时结果异常：%+v", res)
	}
	if !res.UnderTenSeconds {
		t.Errorf("实测 %.6f 秒，应小于 10 秒", res.MedianBatchDuration.Seconds())
	}
}

func TestReportsGenerate(t *testing.T) {
	_, path, err := LoadIndex("")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	dst := filepath.Join(root, "tests", "gold")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dst, "index.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	set, err := GenerateReports(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{set.MatrixJSON, set.MatrixMD, set.ErrorsMD, set.SupervisionMD} {
		info, err := os.Stat(p)
		if err != nil || info.Size() == 0 {
			t.Errorf("报告 %s 未生成或为空：%v", p, err)
		}
	}
	md, err := os.ReadFile(set.MatrixMD)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"precision", "recall", "拒判率", "达标"} {
		if !strings.Contains(string(md), want) {
			t.Errorf("gold-matrix.md 缺少 %q", want)
		}
	}
	errDoc, err := os.ReadFile(set.ErrorsMD)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"case_id", "修复任务", "按规则编号的改善分布", "首轮 → 终版改善对照"} {
		if !strings.Contains(string(errDoc), want) {
			t.Errorf("gold-errors.md 缺少 %q", want)
		}
	}
}

func TestVerdictVocabulary(t *testing.T) {
	idx, _, err := LoadIndex("")
	if err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{}
	for _, v := range idx.Meta.VerdictVocabulary {
		allowed[v] = true
	}
	for _, c := range idx.Cases() {
		if !allowed[c.ExpectedVerdict] {
			t.Errorf("%s 的 expected_verdict=%q 不在词汇表内", c.CaseID, c.ExpectedVerdict)
		}
		if c.Source == "" || c.AnnotatorRole == "" || c.ExpectedBasis == "" || c.Rule == "" {
			t.Errorf("%s 缺标注字段", c.CaseID)
		}
	}
}
