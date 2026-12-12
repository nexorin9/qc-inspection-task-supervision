package engine

import (
	"sort"
	"strings"

	"qc-inspection-task-supervision/internal/model"
)

// EvidenceUnavailable 是全不可用时显式写入的取证状态，不兜底换成任意方式。
const EvidenceUnavailable = "当前无法取证"

// EvidenceAvailability 是四种取证方式当前是否可实际完成。
type EvidenceAvailability struct {
	OnSite bool // 现场核查记录已提交
	Ledger bool // 台账文件可读
	Report bool // 回报文件存在且字段齐备
	System bool // 系统取数适配器可用
}

// EvidenceAttempt 是一次取证尝试的轨迹。
type EvidenceAttempt struct {
	Mode   model.EvidenceMode
	OK     bool
	Reason string
}

// available 判断某方式当前是否可完成。
func (a EvidenceAvailability) available(mode model.EvidenceMode) bool {
	switch mode {
	case model.EvidenceOnSite:
		return a.OnSite
	case model.EvidenceLedger:
		return a.Ledger
	case model.EvidenceReport:
		return a.Report
	case model.EvidenceSystem:
		return a.System
	}
	return false
}

// SelectEvidence 按「默认方式优先，其余按名称字典序」逐个尝试，
// 第一个可实际完成者胜出；全不可用返回 false 与完整尝试轨迹，不兜底。
func SelectEvidence(preferred model.EvidenceMode, avail EvidenceAvailability, reasons map[model.EvidenceMode]string) (model.EvidenceMode, []EvidenceAttempt, bool) {
	candidates := candidateModes(preferred)
	attempts := make([]EvidenceAttempt, 0, len(candidates))
	for _, mode := range candidates {
		ok := avail.available(mode)
		reason := reasons[mode]
		if ok {
			reason = "可完成"
		} else if reason == "" {
			reason = "该方式当前不可完成"
		}
		attempts = append(attempts, EvidenceAttempt{Mode: mode, OK: ok, Reason: reason})
		if ok {
			return mode, attempts, true
		}
	}
	return "", attempts, false
}

// candidateModes 按确定序给出候选：默认方式优先，其余按名称升序。
func candidateOrder(preferred model.EvidenceMode) []model.EvidenceMode {
	all := model.AllEvidenceModes()
	names := make([]string, 0, len(all))
	for _, m := range all {
		names = append(names, string(m))
	}
	sort.Strings(sortedNames(names))
	var out []model.EvidenceMode
	if preferred != "" {
		for _, m := range all {
			if m == preferred {
				out = append(out, m)
				break
			}
		}
	}
	for _, name := range names {
		m := model.EvidenceMode(name)
		if preferred != "" && m == preferred {
			continue
		}
		out = append(out, m)
	}
	return out
}

// candidateModes 是 candidateOrder 的别名，保留语义化命名。
func candidateModes(preferred model.EvidenceMode) []model.EvidenceMode {
	return candidateOrder(preferred)
}

// sortedNames 原地排序（辅助保持候选序确定）。
func sortedNames(s []string) []string {
	sort.Strings(s)
	return s
}

// UnavailableDetail 把全部失败原因拼成可读说明，写入「当前无法取证」状态旁。
func UnavailableDetail(attempts []EvidenceAttempt) string {
	var parts []string
	for _, a := range attempts {
		parts = append(parts, string(a.Mode)+"："+a.Reason)
	}
	return EvidenceUnavailable + "（" + strings.Join(parts, "；") + "）"
}

// PickForTask 按检查单登记的取证方式给出确定序取证结果。
func PickForTask(t model.InspectionTask, avail EvidenceAvailability, reasons map[model.EvidenceMode]string) (model.EvidenceMode, []EvidenceAttempt, bool) {
	return SelectEvidence(t.EvidenceMode, avail, reasons)
}
