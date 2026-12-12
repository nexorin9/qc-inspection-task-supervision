// Package clause 装载本院条款库并做引用完整性校验。
//
// 条款原文一律取自官方文件（国卫医发〔2018〕8号《医疗质量安全核心制度要点》），
// 载体与逐条依据登记在 catalog.json 的 basis 字段，不得凭印象写条款。
// 口径见 spec.md §3 规则表 G1 / G2 / G8。
//
// catalog_version 采用「CSYYYY.N」形式，按字典序即升序（CS2021.1 < CS2022.1 <
// CS2024.1）。version_registry 按升序列出已登记版本，LoadVersion 仅接受已登记
// 且有快照的版本；未登记版本拒绝装载，不静默回落到当前口径。
package clause

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"qc-inspection-task-supervision/internal/model"
)

//go:embed catalog.json
var catalogJSON []byte

//go:embed catalog_v2022.json
var catalogV2022JSON []byte

//go:embed catalog_v2021.json
var catalogV2021JSON []byte

// versionSnapshots 是已登记版本的只读快照。顺序即 catalog_version 升序。
var versionSnapshots = []struct {
	Version string
	JSON    []byte
}{
	{"CS2021.1", catalogV2021JSON},
	{"CS2022.1", catalogV2022JSON},
	{"CS2024.1", catalogJSON},
}

// Basis 是条款依据的文档级登记。
type Basis struct {
	DocTitle    string `json:"doc_title"`
	DocNumber   string `json:"doc_number"`
	Carrier     string `json:"carrier"`
	CarrierFile string `json:"carrier_file"`
}

// VersionEntry 是口径版本登记项。
type VersionEntry struct {
	CatalogVersion string `json:"catalog_version"`
	EffectiveFrom  string `json:"effective_from"`
	Note           string `json:"note"`
}

// Clause 是条款库中的一条条款。
type Clause struct {
	ClauseRef      string `json:"clause_ref"`
	CatalogVersion string `json:"catalog_version"`
	SystemNo       int    `json:"system_no"`
	SystemName     string `json:"system_name"`
	Level          string `json:"level"`
	ItemNo         string `json:"item_no"`
	ClauseText     string `json:"clause_text"`
	Basis          string `json:"basis"`
}

// Catalog 是条款库。
type Catalog struct {
	Version         string         `json:"catalog_version"`
	Basis           Basis          `json:"basis"`
	VersionRegistry []VersionEntry `json:"version_registry"`
	Clauses         []Clause       `json:"clauses"`

	index map[string]Clause
}

func parseCatalog(data []byte) (*Catalog, error) {
	var c Catalog
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("条款库装载失败：%w", err)
	}
	if c.Version == "" {
		return nil, fmt.Errorf("条款库缺少口径版本")
	}
	c.index = make(map[string]Clause, len(c.Clauses))
	for _, cl := range c.Clauses {
		if cl.ClauseRef == "" {
			return nil, fmt.Errorf("条款库存在缺少 clause_ref 的条目")
		}
		if _, dup := c.index[cl.ClauseRef]; dup {
			return nil, fmt.Errorf("条款库存在重复条目 %s", cl.ClauseRef)
		}
		if strings.TrimSpace(cl.ClauseText) == "" {
			return nil, fmt.Errorf("条款 %s 的条款正文为空", cl.ClauseRef)
		}
		if strings.TrimSpace(cl.Basis) == "" {
			return nil, fmt.Errorf("条款 %s 缺少依据字段", cl.ClauseRef)
		}
		if cl.CatalogVersion == "" {
			// 兼容历史夹具：未逐条标注版本的条目按库版本归属。
			cl.CatalogVersion = c.Version
			c.index[cl.ClauseRef] = cl
			for i := range c.Clauses {
				if c.Clauses[i].ClauseRef == cl.ClauseRef {
					c.Clauses[i].CatalogVersion = c.Version
				}
			}
			continue
		}
		c.index[cl.ClauseRef] = cl
	}
	if len(c.index) == 0 {
		return nil, fmt.Errorf("条款库为空")
	}
	return &c, nil
}

// Load 装载当前（最新）口径的条款库，并做装载期自检。
func Load() (*Catalog, error) {
	return LoadVersion(versionSnapshots[len(versionSnapshots)-1].Version)
}

// LoadVersion 装载指定口径版本的条款库快照。
//
// 版本未登记（无快照）时显式报错，绝不静默按当前口径处理旧单。
func LoadVersion(version string) (*Catalog, error) {
	if strings.TrimSpace(version) == "" {
		return nil, fmt.Errorf("口径版本缺失：无法装载条款库")
	}
	for _, s := range versionSnapshots {
		if s.Version == version {
			return parseCatalog(s.JSON)
		}
	}
	return nil, fmt.Errorf("口径版本 %s 未登记：本院条款库无该版本快照，拒绝按当前口径兜底", version)
}

// RegisteredVersions 返回按 catalog_version 升序排列的已登记版本。
func RegisteredVersions() []string {
	out := make([]string, 0, len(versionSnapshots))
	for _, s := range versionSnapshots {
		out = append(out, s.Version)
	}
	return out
}

// VersionRelation 是检查单绑定口径与当前口径的三态关系。
type VersionRelation int

const (
	// VersionBehind 落后：单据绑定的口径早于当前条款库，须迁移后写回。
	VersionBehind VersionRelation = -1
	// VersionSame 一致：单据口径与当前条款库相同。
	VersionSame VersionRelation = 0
	// VersionAhead 领先：单据口径晚于当前条款库，拒绝按旧口径写回。
	VersionAhead VersionRelation = 1
)

// String 返回三态的中文口径。
func (r VersionRelation) String() string {
	switch r {
	case VersionBehind:
		return "落后"
	case VersionSame:
		return "一致"
	case VersionAhead:
		return "领先"
	default:
		return "未知"
	}
}

var versionRE = regexp.MustCompile(`^CS(\d{4})\.(\d+)$`)

func versionParts(v string) (year, minor int) {
	if m := versionRE.FindStringSubmatch(strings.TrimSpace(v)); m != nil {
		year, _ = strconv.Atoi(m[1])
		minor, _ = strconv.Atoi(m[2])
		return year, minor
	}
	// 未识别格式按字符串比较的降级序：返回 0 让后续走原样字符串比较。
	return 0, 0
}

// VersionCompare 比较「单据绑定口径 bound」与「当前口径 current」。
//
// 返回落后 / 一致 / 领先三态。CSYYYY.N 按数值（年、修订号）比较，
// 与字典序一致；未识别格式退化为字符串比较，保证三态总有确定结论。
func VersionCompare(bound, current string) VersionRelation {
	bYear, bMinor := versionParts(bound)
	cYear, cMinor := versionParts(current)
	if bYear != 0 && cYear != 0 {
		if bYear < cYear || (bYear == cYear && bMinor < cMinor) {
			return VersionBehind
		}
		if bYear > cYear || (bYear == cYear && bMinor > cMinor) {
			return VersionAhead
		}
		return VersionSame
	}
	switch strings.Compare(strings.TrimSpace(bound), strings.TrimSpace(current)) {
	case -1:
		return VersionBehind
	case 1:
		return VersionAhead
	default:
		return VersionSame
	}
}

// VersionCheck 是检查单口径版本比对结论（G8）。
type VersionCheck struct {
	Passed         bool
	Relation       VersionRelation
	ReasonCode     string
	Reason         string
	BoundVersion   string
	CurrentVersion string
}

// 口径比对与条款未登记的拒写回理由码。
const (
	ReasonCatalogVersionMissing = "CATALOG_VERSION_MISSING"
	ReasonCatalogVersionBehind  = "CATALOG_VERSION_BEHIND"
	ReasonCatalogVersionAhead   = "CATALOG_VERSION_AHEAD"
)

// CheckVersion 比对检查单绑定口径与当前条款库口径。
//
// 三态处置：落后→须先迁移再写回；一致→放行；领先→拒绝按当前口径写回。
// 口径缺失单独拒写回，不参与三态静默兜底。
func (c *Catalog) CheckVersion(t model.InspectionTask) VersionCheck {
	bound := strings.TrimSpace(t.CatalogVersion)
	current := c.Version
	check := VersionCheck{BoundVersion: bound, CurrentVersion: current}
	if bound == "" {
		check.ReasonCode = ReasonCatalogVersionMissing
		check.Reason = fmt.Sprintf("检查单 %s 未登记 catalog_version，口径缺失，拒绝写回", t.TaskID)
		return check
	}
	rel := VersionCompare(bound, current)
	check.Relation = rel
	switch rel {
	case VersionBehind:
		check.ReasonCode = ReasonCatalogVersionBehind
		check.Reason = fmt.Sprintf("检查单 %s 绑定口径 %s 落后于当前口径 %s，须先迁移并留告警后再写回", t.TaskID, bound, current)
	case VersionAhead:
		check.ReasonCode = ReasonCatalogVersionAhead
		check.Reason = fmt.Sprintf("检查单 %s 绑定口径 %s 领先于本院条款库 %s，拒绝按当前口径写回", t.TaskID, bound, current)
	default:
		check.Passed = true
	}
	return check
}

// CatalogVersion 返回条款库口径版本。
func (c *Catalog) CatalogVersion() string { return c.Version }

// Lookup 按 clause_ref 取条款。
func (c *Catalog) Lookup(ref string) (Clause, bool) {
	cl, ok := c.index[ref]
	return cl, ok
}

// ItemValidation 是单个检查项的条款引用完整性结论（G1）。
type ItemValidation struct {
	CheckItemCode string
	Passed        bool
	ReasonCode    string
	Reason        string
	MissingFields []string
	// Unregistered 标记「条款未登记」：clause_ref 不在本院条款库内。
	// 该标记供上游在审计与拒写回理由中直接识别，布尔与原因码同时保留兼容。
	Unregistered bool
	Clause       Clause
}

// 拒写回理由码（G1）。
const (
	ReasonClauseNotRegistered = "CLAUSE_NOT_REGISTERED"
	ReasonClauseTextEmpty     = "CLAUSE_TEXT_EMPTY"
	ReasonNoBasicRequirement  = "NO_BASIC_REQUIREMENT"
)

// ValidateItem 校验一个检查项是否挂接了可查的条款依据。
//
// G1 三项同时满足才算通过：clause_ref 命中本院条款库、导出的条款正文非空、
// 条款层级为「基本要求」。
func (c *Catalog) ValidateItem(item model.CheckItem) ItemValidation {
	v := ItemValidation{CheckItemCode: item.Code}

	cl, ok := c.Lookup(item.ClauseRef)
	if !ok {
		v.ReasonCode = ReasonClauseNotRegistered
		v.Reason = fmt.Sprintf("检查项 %s 的依据 %s 不在本院条款库内", item.Code, item.ClauseRef)
		v.MissingFields = []string{"条款出处未登记:" + item.ClauseRef}
		v.Unregistered = true
		return v
	}
	v.Clause = cl

	if strings.TrimSpace(item.ClauseText) == "" {
		v.ReasonCode = ReasonClauseTextEmpty
		v.Reason = fmt.Sprintf("检查项 %s 未抄录条款要求原文", item.Code)
		v.MissingFields = []string{"条款要求原文:" + item.ClauseRef}
		return v
	}
	if cl.Level != "基本要求" {
		v.ReasonCode = ReasonNoBasicRequirement
		v.Reason = fmt.Sprintf("检查项 %s 引用的条款 %s 不是「基本要求」层级", item.Code, item.ClauseRef)
		v.MissingFields = []string{"基本要求条款:" + item.ClauseRef}
		return v
	}

	v.Passed = true
	return v
}

// TaskValidation 是一张检查单的条款引用完整性结论。
type TaskValidation struct {
	Passed        bool
	Items         []ItemValidation
	MissingFields []string
	Reason        string
}

// ValidateTask 校验一张检查单：每个检查项都要挂接可查依据，且至少一条是「基本要求」层级。
func (c *Catalog) ValidateTask(t model.InspectionTask) TaskValidation {
	res := TaskValidation{Passed: true}
	baseCount := 0

	for _, item := range t.CheckItems {
		iv := c.ValidateItem(item)
		res.Items = append(res.Items, iv)
		if !iv.Passed {
			res.Passed = false
			res.MissingFields = append(res.MissingFields, iv.MissingFields...)
			if res.Reason == "" {
				res.Reason = iv.Reason
			}
			continue
		}
		if iv.Clause.Level == "基本要求" {
			baseCount++
		}
	}

	if baseCount == 0 {
		res.Passed = false
		res.MissingFields = append(res.MissingFields, "基本要求条款")
		if res.Reason == "" {
			res.Reason = "该检查单未挂接任何「基本要求」层级的条款"
		}
	}
	return res
}

// WriteBackCheck 是写回前的硬校验结论（G2）。
type WriteBackCheck struct {
	Passed        bool
	ReasonCode    string
	Reason        string
	MissingFields []string
}

// 拒写回理由码（G2）。
const (
	ReasonMissingEvidenceRefs = "MISSING_EVIDENCE_REFS"
	ReasonMissingOperator     = "MISSING_OPERATOR"
	ReasonMissingSubmittedAt  = "MISSING_SUBMITTED_AT"
	ReasonMissingClauseRef    = "MISSING_CLAUSE_REF"
)

// ValidateWriteBack 写回前硬校验：证据行号、操作人、提交时间、条款出处缺一即拒。
//
// 该校验与模型判定解耦：模型只给提示，是否允许写回由本校验决定。
func ValidateWriteBack(f model.Finding, operator string, submittedAt time.Time) WriteBackCheck {
	var missing []string
	var reasons []string

	if len(f.EvidenceRefs) == 0 {
		missing = append(missing, "证据行号")
		reasons = append(reasons, "结论缺少证据行号，请先补齐")
	}
	if strings.TrimSpace(operator) == "" {
		missing = append(missing, "操作人")
		reasons = append(reasons, "结论缺少操作人，无法登记审计四要素")
	}
	if submittedAt.IsZero() {
		missing = append(missing, "提交时间")
		reasons = append(reasons, "结论缺少提交时间")
	}
	if strings.TrimSpace(f.ClauseRef) == "" {
		missing = append(missing, "条款出处")
		reasons = append(reasons, "该检查单未挂接可查条款依据")
	}

	if len(missing) == 0 {
		return WriteBackCheck{Passed: true}
	}
	return WriteBackCheck{
		Passed:        false,
		ReasonCode:    "G2_WRITE_BACK_BLOCKED",
		Reason:        strings.Join(reasons, "；"),
		MissingFields: missing,
	}
}

// Systems 返回条款库按制度序号升序去重的制度清单，供分类展示与覆盖统计。
func (c *Catalog) Systems() []struct {
	No    int
	Name  string
	Count int
} {
	m := make(map[int]struct {
		No    int
		Name  string
		Count int
	})
	for _, cl := range c.Clauses {
		v := m[cl.SystemNo]
		v.No = cl.SystemNo
		v.Name = cl.SystemName
		v.Count++
		m[cl.SystemNo] = v
	}
	out := make([]struct {
		No    int
		Name  string
		Count int
	}, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].No < out[j].No })
	return out
}
