// Command gen 生成本轮竖切用的真实形态夹具。
//
// 夹具是提交进仓库的固定样例，不是测试期现造的：形状照院内质控系统的导出表
// 与科室回报表来（两行表头 + 合并单元格 + 空值 + 脏行 + 混合编码），
// 供 internal/adapter/inbox 解析。
//
//	go run ./tests/fixtures/gen -out tests/fixtures/batch
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/xuri/excelize/v2"
	"golang.org/x/text/encoding/simplifiedchinese"
)

const (
	batchNo       = "示例批次"
	catalogVer    = "CS2021.1"
	issuer        = "督查专员 E1024"
	deptEmergency = "急诊医学科"
	deptICU       = "重症医学科"
	deptPharmacy  = "药剂科"
	deptOR        = "手术室"
	deptLab       = "检验科"
	deptIT        = "信息科"
	deptMR        = "病案室"
)

func main() {
	out := flag.String("out", filepath.Join("tests", "fixtures", "batch"), "夹具输出根目录")
	flag.Parse()

	batchDir := filepath.Join(*out, batchNo)
	reportDir := filepath.Join(batchDir, "回报")
	if err := os.MkdirAll(reportDir, 0o755); err != nil {
		fail(err)
	}
	if err := writeDefinition(filepath.Join(batchDir, "检查单定义.xlsx")); err != nil {
		fail(err)
	}
	if err := writeEmergencyReport(filepath.Join(reportDir, "急诊医学科-回报-v1.xlsx")); err != nil {
		fail(err)
	}
	if err := writeICUReport(filepath.Join(reportDir, "重症医学科-回报-v1.csv")); err != nil {
		fail(err)
	}
	if err := writePharmacyReport(filepath.Join(reportDir, "药剂科-回报-v1.csv")); err != nil {
		fail(err)
	}
	if err := writeMRReport(filepath.Join(reportDir, "病案室-回报-v1.csv")); err != nil {
		fail(err)
	}
	fmt.Printf("夹具已生成：%s\n", batchDir)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "错误：", err)
	os.Exit(1)
}

// definitionRows 是检查单定义表的数据行。
// 刻意留了两处现场脏点：一行缺截止时间（脏行），一行条款要求原文为空（G1 不通过）。
var definitionRows = [][]string{
	{batchNo, "ZD-示例-01", "CS18-01-1", "明确诊疗各阶段责任主体", "CS18-01-1",
		"明确患者在诊疗过程中不同阶段的责任主体。", "材料上报", "首诊责任分工表、急诊首诊登记本",
		"2026-11-25 18:00", catalogVer, deptEmergency, "已派发", issuer, "2026-11-16 09:00"},
	{batchNo, "ZD-示例-01", "CS18-01-3", "首诊医疗记录可追溯", "CS18-01-3",
		"首诊医师应当作好医疗记录，保障医疗行为可追溯。", "材料上报", "急诊病历首页抽查表",
		"2026-11-25 18:00", catalogVer, deptEmergency, "已派发", issuer, "2026-11-16 09:00"},
	{batchNo, "ZD-示例-02", "CS18-07-1", "明确急危重患者范围", "CS18-07-1",
		"医疗机构及临床科室应当明确急危重患者的范围，包括但不限于出现以下情形的患者：病情危重，不立即处置可能存在危及生命或出现重要脏器功能严重损害；生命体征不稳定并有恶化倾向等。",
		"材料上报", "危重患者台账、抢救预案", "2026-11-18 18:00", catalogVer, deptICU, "已派发", issuer, "2026-11-16 09:05"},
	{batchNo, "ZD-示例-02", "CS18-07-4", "抢救记录 6 小时内记入病历", "CS18-07-4",
		"抢救完成后6小时内应当将抢救记录记入病历，记录时间应具体到分钟，主持抢救的人员应当审核并签字。",
		"材料上报", "抢救记录本", "2026-11-18 18:00", catalogVer, deptICU, "已派发", issuer, "2026-11-16 09:05"},
	{batchNo, "ZD-示例-03", "CS18-11-1", "建立手术安全核查流程", "CS18-11-1",
		"医疗机构应当建立手术安全核查制度和标准化流程。", "现场核查", "核查表、手术间核查记录",
		"2026-11-28 18:00", catalogVer, deptOR, "已派发", issuer, "2026-11-16 09:10"},
	{batchNo, "ZD-示例-03", "CS18-11-3", "手术安全核查表纳入病历", "CS18-11-3",
		"手术安全核查表应当纳入病历。", "现场核查", "病历抽查记录",
		"2026-11-28 18:00", catalogVer, deptOR, "已派发", issuer, "2026-11-16 09:10"},
	{batchNo, "ZD-示例-04", "CS18-14-1", "危急值报告流程与记录规范", "CS18-14-1",
		"医疗机构应当分别建立住院和门急诊患者危急值报告具体管理流程和记录规范，确保危急值信息准确，传递及时，信息传递各环节无缝衔接且可追溯。",
		"系统取数", "危急值报告清单、通知记录", "2026-11-20 18:00", catalogVer, deptLab, "已派发", issuer, "2026-11-16 09:15"},
	{batchNo, "ZD-示例-04", "CS18-14-6", "危急值登记四要素可追溯", "CS18-14-6",
		"医疗机构应当统一制定临床危急值信息登记专册和模板，确保危急值信息报告全流程的人员、时间、内容等关键要素可追溯。",
		"系统取数", "危急值登记专册", "2026-11-20 18:00", catalogVer, deptLab, "已派发", issuer, "2026-11-16 09:15"},
	{batchNo, "ZD-示例-05", "CS18-18-1", "诊疗信息安全责任体系", "CS18-18-1",
		"医疗机构应当依法依规建立覆盖患者诊疗信息管理全流程的制度和技术保障体系，完善组织架构，明确管理部门，落实信息安全等级保护等有关要求。",
		"台账抽查", "等保备案、制度文件", "2026-11-24 18:00", catalogVer, deptIT, "已派发", issuer, "2026-11-16 09:20"},
	{batchNo, "ZD-示例-05", "CS18-18-6", "员工授权管理制度", "CS18-18-6",
		"医疗机构应当建立员工授权管理制度，明确员工的患者诊疗信息使用权限和相关责任。医疗机构应当为员工使用患者诊疗信息提供便利和安全保障，因个人授权信息保管不当造成的不良后果由被授权人承担。",
		"台账抽查", "权限台账、授权单", "2026-11-24 18:00", catalogVer, deptIT, "已派发", issuer, "2026-11-16 09:20"},
	// 脏点一：条款要求原文为空 → 条款引用完整性校验不通过（G1）。
	{batchNo, "ZD-示例-06", "CS18-16-2", "抗菌药物分级目录与处方权限", "CS18-16-2", "",
		"系统取数", "抗菌药物分级目录", "2026-11-27 18:00", catalogVer, deptPharmacy, "已派发", issuer, "2026-11-16 09:25"},
	// 脏点二：条款出处未登记 → 依据不在本院条款库内（G1）。
	{batchNo, "ZD-示例-07", "CS18-16-4", "抗菌药物全流程管理制度", "CS18-99-9",
		"医疗机构应当按照抗菌药物分级管理原则，建立抗菌药物遴选、采购、处方、调剂、临床应用和药物评价的管理制度和具体操作流程。",
		"材料上报", "处方点评记录", "2026-11-27 18:00", catalogVer, deptPharmacy, "已派发", issuer, "2026-11-16 09:25"},
	// 脏点三：状态登记为「已撤回」，随后仍收到科室回报 → 撤回后回报属非法时序。
	{batchNo, "ZD-示例-08", "CS18-15-3", "电子病历全流程管理制度", "CS18-15-3",
		"实施电子病历的医疗机构，应当建立电子病历的建立、记录、修改、使用、存储、传输、质控、安全等级保护等管理制度。",
		"材料上报", "病案室质控台账", "2026-11-26 18:00", catalogVer, deptMR, "已撤回", issuer, "2026-11-16 09:30"},
	// 脏点四：截止时间为空 → 该行作为脏行跳过并带行号报出。
	{batchNo, "ZD-示例-09", "CS18-15-1", "病历质控与反馈机制", "CS18-15-1",
		"医疗机构应当建立住院及门急诊病历管理和质量控制制度，严格落实国家病历书写、管理和应用相关规定，建立病历质量检查、评估与反馈机制。",
		"材料上报", "质控反馈单", "", catalogVer, deptMR, "已派发", issuer, "2026-11-16 09:30"},
}

// writeDefinition 写检查单定义表（两行表头 + 合并单元格）。
func writeDefinition(path string) error {
	f := excelize.NewFile()
	defer f.Close()
	sheet := "检查单定义"
	f.SetSheetName(f.GetSheetName(0), sheet)

	headers := []string{
		"批次号", "检查单号", "检查项编码", "检查项名称", "制度条款出处", "条款要求原文",
		"取证方式", "所需证据", "截止时间", "口径版本", "责任科室", "状态", "下发人", "下发时间",
	}

	// 第 1 行：批次横幅（整行合并）。
	f.MergeCell(sheet, "A1", "N1")
	f.SetCellStr(sheet, "A1", "示例批次 · 院级核心制度检查单定义（口径版本 "+catalogVer+"）")
	// 第 2 行：三个合并的说明块。
	f.MergeCell(sheet, "A2", "C2")
	f.SetCellStr(sheet, "A2", "模板：院级核心制度检查单（2026 年版）")
	f.MergeCell(sheet, "D2", "G2")
	f.SetCellStr(sheet, "D2", "下发部门：院质控办")
	f.MergeCell(sheet, "H2", "N2")
	f.SetCellStr(sheet, "H2", "导出时间：2026-11-16 08:40")
	// 第 3 行：分组表头（横向合并）。
	f.MergeCell(sheet, "A3", "B3")
	f.SetCellStr(sheet, "A3", "检查单编号")
	f.MergeCell(sheet, "C3", "F3")
	f.SetCellStr(sheet, "C3", "检查项")
	f.MergeCell(sheet, "G3", "H3")
	f.SetCellStr(sheet, "G3", "取证要求")
	f.MergeCell(sheet, "I3", "J3")
	f.SetCellStr(sheet, "I3", "时限与口径")
	f.MergeCell(sheet, "K3", "N3")
	f.SetCellStr(sheet, "K3", "归属与状态")
	// 第 4 行：列表头。
	for i, h := range headers {
		cell, _ := excelize.CoordinatesToCellName(i+1, 4)
		f.SetCellStr(sheet, cell, h)
	}
	// 第 5 行起：数据。
	for r, row := range definitionRows {
		for c, v := range row {
			cell, _ := excelize.CoordinatesToCellName(c+1, r+5)
			f.SetCellStr(sheet, cell, v)
		}
	}
	f.SetColWidth(sheet, "A", "N", 18)
	f.SetColWidth(sheet, "F", "F", 46)
	return f.SaveAs(path)
}

// emergencyRows 是急诊医学科的回报行。
// 最后一列留给「重复投递」：与首行内容完全相同，用来验证幂等去重。
var emergencyRows = [][]string{
	{batchNo, "ZD-示例-01", "CS18-01-1", "未明确责任主体", "急诊-首诊责任分工表（2026Q4）.xlsx", "12",
		"夜班首诊未写明各阶段责任医师，交班记录也未标注责任交接人", deptEmergency + " 回报人", "2026-11-19 09:20"},
	{batchNo, "ZD-示例-01", "CS18-01-3", "", "急诊-病历首页抽查表.csv", "7",
		"抽查 10 份急诊病历首页，有 3 份未记录接诊医师交接时间（缺陷类型待科室补填）", deptEmergency + " 回报人", "2026-11-19 09:35"},
	{batchNo, "", "CS18-01-1", "未明确责任主体", "急诊-首诊责任分工表（2026Q4）.xlsx", "12",
		"重复上传，漏填检查单号", deptEmergency + " 回报人", "2026-11-19 09:40"},
	{batchNo, "ZD-示例-01", "CS18-01-1", "未明确责任主体", "急诊-首诊责任分工表（2026Q4）.xlsx", "12",
		"夜班首诊未写明各阶段责任医师，交班记录也未标注责任交接人", deptEmergency + " 回报人", "2026-11-19 09:20"},
}

// writeEmergencyReport 写 xlsx 形态的科室回报。
func writeEmergencyReport(path string) error {
	f := excelize.NewFile()
	defer f.Close()
	sheet := "科室回报"
	f.SetSheetName(f.GetSheetName(0), sheet)

	headers := []string{
		"批次号", "检查单号", "检查项编码", "缺陷类型", "证据文件", "证据行号", "问题描述", "回报人", "回报时间",
	}

	f.MergeCell(sheet, "A1", "I1")
	f.SetCellStr(sheet, "A1", "示例批次 · 急诊医学科 · 院级核心制度检查单回报（版本 v1）")
	f.MergeCell(sheet, "A2", "B2")
	f.SetCellStr(sheet, "A2", "检查单")
	f.MergeCell(sheet, "C2", "D2")
	f.SetCellStr(sheet, "C2", "检查结果")
	f.MergeCell(sheet, "E2", "F2")
	f.SetCellStr(sheet, "E2", "证据")
	f.MergeCell(sheet, "G2", "I2")
	f.SetCellStr(sheet, "G2", "说明与回报信息")
	for i, h := range headers {
		cell, _ := excelize.CoordinatesToCellName(i+1, 3)
		f.SetCellStr(sheet, cell, h)
	}
	for r, row := range emergencyRows {
		for c, v := range row {
			cell, _ := excelize.CoordinatesToCellName(c+1, r+4)
			f.SetCellStr(sheet, cell, v)
		}
	}
	f.SetColWidth(sheet, "A", "I", 18)
	f.SetColWidth(sheet, "G", "G", 44)
	return f.SaveAs(path)
}

// icuRows 是重症医学科的回报行（该文件用 GB18030 编码，含生僻字）。
var icuRows = [][]string{
	{batchNo, "ZD-示例-02", "CS18-07-1", "危重患者范围未成文", "重症-危重患者台账.xlsx", "4",
		"台账未按要点列明急危重患者判定范围，仅有床位号", "冼昶霖", "2026-11-19 10:12"},
	{batchNo, "ZD-示例-02", "CS18-07-4", "抢救记录超时", "重症-抢救记录本（含生僻字 龘 𬭶）.xlsx", "31",
		"本月 2 例抢救记录超过 6 小时才记入病历，且未写明主持抢救医师", "冼昶霖", "2026-11-19 10:05"},
}

// writeICUReport 写 GB18030 编码的 csv 回报。
//
// 科室用 Excel 另存为 CSV 时中文编码常是 GB18030（含生僻字），
// 这正是编码探测要处理的现场形态。
func writeICUReport(path string) error {
	header := []string{"批次号", "检查单号", "检查项编码", "缺陷类型", "证据文件", "证据行号", "问题描述", "回报人", "回报时间"}
	lines := append([][]string{header}, icuRows...)

	var sb strings.Builder
	for _, row := range lines {
		sb.WriteString(strings.Join(row, ","))
		sb.WriteString("\r\n")
	}
	encoded, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte(sb.String()))
	if err != nil {
		return err
	}
	return os.WriteFile(path, encoded, 0o644)
}

// pharmacyRows 是药剂科的回报行（UTF-8 带 BOM 的 csv）。
//
// 这两条回报对应的检查单条款依据不成立（一条正文为空、一条出处未登记），
// 用来验证「依据不成立就不进人工确认清单」。
var pharmacyRows = [][]string{
	{batchNo, "ZD-示例-06", "CS18-16-2", "分级目录未更新", "抗菌药物分级目录（2024 版）.xlsx", "9",
		"目录仍为 2024 年版，与本批次口径版本不一致", deptPharmacy + " 回报人", "2026-11-19 11:05"},
	{batchNo, "ZD-示例-07", "CS18-16-4", "全流程制度缺环节", "抗菌药物处方点评（10 月）.xlsx", "22",
		"点评只覆盖特殊使用级，未见遴选与采购环节记录", deptPharmacy + " 回报人", "2026-11-19 11:12"},
}

// writePharmacyReport 写 UTF-8（带 BOM）的 csv 回报。
func writePharmacyReport(path string) error {
	header := []string{"批次号", "检查单号", "检查项编码", "缺陷类型", "证据文件", "证据行号", "问题描述", "回报人", "回报时间"}
	lines := append([][]string{header}, pharmacyRows...)

	var sb strings.Builder
	for _, row := range lines {
		sb.WriteString(strings.Join(row, ","))
		sb.WriteString("\r\n")
	}
	return os.WriteFile(path, append([]byte{0xEF, 0xBB, 0xBF}, []byte(sb.String())...), 0o644)
}

// mrRows 是病案室的回报行。
//
// 该单在定义表里已登记为「已撤回」，之后仍收到科室回报：
// 属撤回后回报的非法时序，状态机须拒绝推进并记审计。
var mrRows = [][]string{
	{batchNo, "ZD-示例-08", "CS18-15-3", "电子病历修改留痕不全", "病案-电子病历修改记录（10 月）.xlsx", "18",
		"抽查 15 条修改记录，其中 4 条只有操作人没有修改时间", deptMR + " 回报人", "2026-11-19 14:20"},
}

// writeMRReport 写 UTF-8（带 BOM）的 csv 回报（撤回后回报场景）。
func writeMRReport(path string) error {
	header := []string{"批次号", "检查单号", "检查项编码", "缺陷类型", "证据文件", "证据行号", "问题描述", "回报人", "回报时间"}
	lines := append([][]string{header}, mrRows...)

	var sb strings.Builder
	for _, row := range lines {
		sb.WriteString(strings.Join(row, ","))
		sb.WriteString("\r\n")
	}
	return os.WriteFile(path, append([]byte{0xEF, 0xBB, 0xBF}, []byte(sb.String())...), 0o644)
}
