// Package tests 存放跨包验收测试。
//
// 本文件是条款原文一致性机械核对主体，供 clause_basis_test.go 的 TestClauseBasis 调用。
// 逐条核对 clause_ref / 载体原文 / basis，防止条款库在多轮迭代中「凭印象写条款」而漂移。
package tests

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode"

	"qc-inspection-task-supervision/internal/clause"
	"qc-inspection-task-supervision/internal/model"
)

const corpusRel = "domain/corpus/records/core_systems_18_医疗质量安全核心制度要点18项全文.html"

// findCorpus 从当前工作目录向上查找 round 根下的 domain 软链。
// 兼容 go test ./tests/...（cwd=tests）与从项目根直接运行。
func findCorpus(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 6; i++ {
		p := filepath.Join(dir, corpusRel)
		if _, err := os.Stat(p); err == nil {
			return p
		}
		dir = filepath.Dir(dir)
	}
	t.Fatalf("未找到语料载体 %s（请检查 round 根 domain 软链）", corpusRel)
	return ""
}

var (
	tagRE   = regexp.MustCompile(`(?s)<[^>]+>`)
	spaceRE = regexp.MustCompile(`\s+`)
)

// normalize 去掉 HTML 标签与全部空白（含全角空格），使同一句原文可比。
func normalize(s string) string {
	s = tagRE.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "\u3000", " ")
	return spaceRE.ReplaceAllString(strings.TrimSpace(s), "")
}

func loadCorpus(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(findCorpus(t))
	if err != nil {
		t.Fatal(err)
	}
	return normalize(string(b))
}

func loadFixture(t *testing.T) map[string]clause.Clause {
	t.Helper()
	var c clause.Catalog
	b, err := os.ReadFile(filepath.Join("fixtures", "clause_catalog.json"))
	if err != nil {
		t.Fatalf("读取 fixtures/clause_catalog.json 失败：%v", err)
	}
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatalf("解析 fixtures/clause_catalog.json 失败：%v", err)
	}
	out := make(map[string]clause.Clause, len(c.Clauses))
	for _, cl := range c.Clauses {
		out[cl.ClauseRef] = cl
	}
	return out
}

// CheckClauseBasis 主验收：每条条款的 clause_ref / 原文 / basis 三者一致。
func CheckClauseBasis(t *testing.T) {
	cat, err := clause.Load()
	if err != nil {
		t.Fatalf("装载条款库失败：%v", err)
	}
	corpus := loadCorpus(t)
	fixture := loadFixture(t)

	if len(cat.Clauses) < 60 {
		t.Fatalf("条款覆盖不足：仅 %d 条，需覆盖 18 项核心制度基本要求", len(cat.Clauses))
	}

	systems := map[int]bool{}
	for _, cl := range cat.Clauses {
		t.Run(cl.ClauseRef, func(t *testing.T) {
			// 1) clause_ref 自洽：CS18-<两位制度号>-<条款项号>
			wantRef := fmt.Sprintf("CS18-%02d-%s", cl.SystemNo, cl.ItemNo)
			if cl.ClauseRef != wantRef {
				t.Errorf("clause_ref %s 与 system_no=%d / item_no=%s 不一致，应为 %s",
					cl.ClauseRef, cl.SystemNo, cl.ItemNo, wantRef)
			}
			// 2) 制度号在 1..18，且层级为「基本要求」
			if cl.SystemNo < 1 || cl.SystemNo > 18 {
				t.Errorf("clause_ref %s 的 system_no=%d 超出 1..18", cl.ClauseRef, cl.SystemNo)
			}
			if cl.Level != "基本要求" {
				t.Errorf("clause_ref %s 的 level=%q，不是「基本要求」", cl.ClauseRef, cl.Level)
			}
			systems[cl.SystemNo] = true

			// 3) basis 必须是「国卫医发〔2018〕8号 + 制度名 +（二）+ 条款号」
			basisWant := fmt.Sprintf("国卫医发〔2018〕8号 %s、%s（二）%s",
				cnNumeral(cl.SystemNo), cl.SystemName, cl.ItemNo)
			if cl.Basis != basisWant {
				t.Errorf("clause_ref %s 的 basis 不符：got %q, want %q", cl.ClauseRef, cl.Basis, basisWant)
			}
			// 4) 条款正文逐字出现在权威载体中（空白归一后比较）
			text := normalize(cl.ClauseText)
			if text == "" {
				t.Fatalf("clause_ref %s 的条款正文为空", cl.ClauseRef)
			}
			if !strings.Contains(corpus, text) {
				t.Errorf("clause_ref %s 的条款正文未在载体原文中命中：%s", cl.ClauseRef, cl.ClauseText)
			}
			// 5) fixture 与内置条款库逐条一致
			fc, ok := fixture[cl.ClauseRef]
			if !ok {
				t.Errorf("fixtures/clause_catalog.json 缺少 clause_ref %s", cl.ClauseRef)
				return
			}
			if fc.ClauseText != cl.ClauseText || fc.Basis != cl.Basis || fc.SystemName != cl.SystemName {
				t.Errorf("fixtures 与内置条款库在 %s 上不一致", cl.ClauseRef)
			}
		})
	}

	for i := 1; i <= 18; i++ {
		if !systems[i] {
			t.Errorf("第 %d 项核心制度无任何条款覆盖", i)
		}
	}
	if len(systems) != 18 {
		t.Errorf("覆盖制度数=%d，应为 18", len(systems))
	}
}

func cnNumeral(n int) string {
	cn := []string{"一", "二", "三", "四", "五", "六", "七", "八", "九", "十",
		"十一", "十二", "十三", "十四", "十五", "十六", "十七", "十八"}
	if n < 1 || n > len(cn) {
		return "?"
	}
	return cn[n-1]
}

// CheckClauseBasisVersion 校验 catalog_version 升序登记、三态比对与拒写回。
func CheckClauseBasisVersion(t *testing.T) {
	cat, err := clause.Load()
	if err != nil {
		t.Fatal(err)
	}
	versions := clause.RegisteredVersions()
	if len(versions) < 2 {
		t.Fatalf("已登记版本不足：%v", versions)
	}
	// 文档化约束：catalog_version 升序（CSYYYY.N 的字典序即升序）
	for i := 1; i < len(versions); i++ {
		if versions[i-1] >= versions[i] {
			t.Errorf("版本未按升序登记：%s >= %s", versions[i-1], versions[i])
		}
	}
	for _, v := range versions {
		c, err := clause.LoadVersion(v)
		if err != nil {
			t.Errorf("LoadVersion(%s) 失败：%v", v, err)
			continue
		}
		if c.CatalogVersion() != v {
			t.Errorf("LoadVersion(%s) 返回库版本 %s", v, c.CatalogVersion())
		}
		for _, cl := range c.Clauses {
			if cl.CatalogVersion != v {
				t.Errorf("版本 %s 中条款 %s 的 catalog_version=%s", v, cl.ClauseRef, cl.CatalogVersion)
			}
		}
	}
	if _, err := clause.LoadVersion("CS9999.9"); err == nil {
		t.Error("未登记版本应拒绝装载，不得静默回落")
	}

	tests := []struct {
		bound, current string
		want           clause.VersionRelation
	}{
		{"CS2021.1", "CS2024.1", clause.VersionBehind},
		{"CS2024.1", "CS2024.1", clause.VersionSame},
		{"CS2025.1", "CS2024.1", clause.VersionAhead},
	}
	for _, tc := range tests {
		got := clause.VersionCompare(tc.bound, tc.current)
		if got != tc.want {
			t.Errorf("VersionCompare(%s,%s)=%s，want %s", tc.bound, tc.current, got, tc.want)
		}
	}

	base := model.InspectionTask{TaskID: "T-VERSION", CatalogVersion: "CS2024.1"}
	cases := []struct {
		name   string
		task   model.InspectionTask
		passed bool
		code   string
	}{
		{"一致", base, true, ""},
		{"缺失", model.InspectionTask{TaskID: "T-VERSION", CatalogVersion: ""}, false, clause.ReasonCatalogVersionMissing},
		{"落后", model.InspectionTask{TaskID: "T-VERSION", CatalogVersion: "CS2021.1"}, false, clause.ReasonCatalogVersionBehind},
		{"领先", model.InspectionTask{TaskID: "T-VERSION", CatalogVersion: "CS2025.1"}, false, clause.ReasonCatalogVersionAhead},
	}
	for _, tc := range cases {
		got := cat.CheckVersion(tc.task)
		if got.Passed != tc.passed || got.ReasonCode != tc.code {
			t.Errorf("%s：CheckVersion=%+v，want passed=%v code=%s", tc.name, got, tc.passed, tc.code)
		}
	}
}

// CheckClauseBasisRefusal 覆盖「条款未登记」标记与 G1/G2 原因码兼容。
func CheckClauseBasisRefusal(t *testing.T) {
	cat, err := clause.Load()
	if err != nil {
		t.Fatal(err)
	}
	iv := cat.ValidateItem(model.CheckItem{Code: "I-1", ClauseRef: "CS18-99-9", ClauseText: "任意"})
	if iv.Passed || !iv.Unregistered || iv.ReasonCode != clause.ReasonClauseNotRegistered {
		t.Errorf("条款未登记应拒并打标记：%+v", iv)
	}
	cl, ok := cat.Lookup("CS18-15-1")
	if !ok {
		t.Fatal("CS18-15-1 应存在")
	}
	iv = cat.ValidateItem(model.CheckItem{Code: "I-2", ClauseRef: cl.ClauseRef, ClauseText: cl.ClauseText})
	if !iv.Passed || iv.Unregistered {
		t.Errorf("已登记条款应通过：%+v", iv)
	}
	// 条款原文逐字来自载体，空白字符只可能是排版噪声。
	if strings.ContainsFunc(cl.ClauseText, func(r rune) bool { return unicode.IsSpace(r) && r != ' ' }) {
		t.Errorf("条款 %s 含异常空白字符", cl.ClauseRef)
	}
}
