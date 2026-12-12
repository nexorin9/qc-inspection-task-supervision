// Command qc-supervisor 是质控检查任务督办系统的命令行入口。
//
// 日常主路径是桌面窗口内嵌的 WebView 单页（serve）；本入口是同一套内核的
// 运维与排障通道：批处理重放、导出、人工确认后写回、对拍基准与环境自检。
package main

import (
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"qc-inspection-task-supervision/internal/app"
	"qc-inspection-task-supervision/internal/bench"
	"qc-inspection-task-supervision/internal/export"
	"qc-inspection-task-supervision/internal/model"
	"qc-inspection-task-supervision/internal/report"
	"qc-inspection-task-supervision/internal/ui"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "错误：", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		usage()
		return fmt.Errorf("缺少子命令")
	}
	switch args[0] {
	case "replay":
		return runReplay(args[1:])
	case "serve":
		return runServe(args[1:])
	case "export":
		return runExport(args[1:])
	case "submit":
		return runSubmit(args[1:])
	case "bench":
		return runBench(args[1:])
	case "doctor":
		return runDoctor(args[1:])
	case "gen-demo":
		return runGenDemo(args[1:])
	case "help", "-h", "--help":
		usage()
		return nil
	default:
		usage()
		return fmt.Errorf("未知子命令 %q", args[0])
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `质控检查任务督办系统 · 命令行入口

用法：
  qc-supervisor replay   --batch <批次号> [选项]
  qc-supervisor serve    [--batch 示例批次] [--addr 127.0.0.1:0]
  qc-supervisor export   --batch <批次号> --out <进度表.xlsx>
  qc-supervisor submit   --batch <批次号> --task <检查单号> --operator <工号>
  qc-supervisor bench    [--root <项目根>]
  qc-supervisor doctor
  qc-supervisor gen-demo

可用子命令：
  replay    读检查单定义与科室回报，推进状态机，落盘判定台账
  serve     起本机单页服务，供桌面窗口的内嵌 WebView 加载
  export    导出《本批督查进度表》xlsx
  submit    人工确认后幂等写回院内质控系统
  bench     金标准对拍与 benchmark
  doctor    环境自检
  gen-demo  离线生成演示批次与压力集
  help      显示本帮助`)
}

func parseNow(value string) (time.Time, error) {
	if strings.TrimSpace(value) == "" {
		return time.Now().In(app.CNLocation), nil
	}
	v, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("解析时间失败：%w", err)
	}
	return v.In(app.CNLocation), nil
}

func runReplay(args []string) error {
	fs := flag.NewFlagSet("replay", flag.ContinueOnError)
	batch := fs.String("batch", "", "批次号（必填）")
	fixtures := fs.String("fixtures", "tests/fixtures/batch", "投递目录（批次根目录）")
	outDir := fs.String("out", "out", "产物输出目录")
	nowStr := fs.String("now", "", "判定时点（RFC3339，固定该值可复现同一份台账）")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *batch == "" {
		return fmt.Errorf("必须指定 --batch")
	}
	now, err := parseNow(*nowStr)
	if err != nil {
		return err
	}
	res, err := app.RunReplay(app.ReplayOptions{Batch: *batch, Fixtures: *fixtures, Now: now})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		return err
	}
	stateText := map[string]string{}
	for _, st := range res.Tasks {
		stateText[st.Task.Key()] = string(st.State)
	}
	taskRows := app.TaskStateRows(res)
	if err := report.WriteCSV(filepath.Join(*outDir, report.FileVerdicts), report.VerdictHeader, report.VerdictRows(res.Findings, stateText)); err != nil {
		return err
	}
	if err := report.WriteCSV(filepath.Join(*outDir, report.FileTasks), report.TaskHeader, report.TaskRows(taskRows)); err != nil {
		return err
	}
	if err := report.WriteCSV(filepath.Join(*outDir, report.FileAudit), report.AuditHeader, report.AuditRows(res.Audits)); err != nil {
		return err
	}
	if err := report.WriteCSV(filepath.Join(*outDir, report.FileDirty), report.DirtyHeader, report.DirtyRows(res.Dirty)); err != nil {
		return err
	}

	fmt.Printf("批次 %s｜判定时点 %s\n", res.Batch, res.Now.Format("2006-01-02 15:04"))
	fmt.Printf("条款库 %s（%d 条，依据 %s）\n", res.Catalog.CatalogVersion(), len(res.Catalog.Clauses), res.Catalog.Basis.DocNumber)
	fmt.Printf("检查单 %d 张｜科室回报 %d 条（重复 %d 条，状态机拒绝 %d 条，依据不成立 %d 条）｜脏行 %d 条｜到期派生 %d 条\n",
		len(res.Tasks), len(res.Findings)+res.Deduped+res.RejectedByState+res.RejectedByBasis,
		res.Deduped, res.RejectedByState, res.RejectedByBasis, len(res.Dirty), res.OverdueCount)
	fmt.Println()
	fmt.Println("检查单状态：")
	for _, row := range taskRows {
		fmt.Printf("  %s  %s  %-8s  超期 %d 天  回报 %d 条  %s\n",
			row.TaskID, row.DeptName, row.State, row.OverdueDays, row.ReportCount, row.ClauseRefs)
	}
	fmt.Println()
	fmt.Printf("结论 %d 条（全部待人工确认）\n", len(res.Findings))
	for _, f := range res.Findings {
		fmt.Printf("  %s / %s  %s  依据 %s  证据 %s\n",
			f.TaskID, f.CheckItemCode, f.DefectType, f.ClauseRef, strings.Join(f.EvidenceRefs, " / "))
	}
	fmt.Println()
	fmt.Printf("产物已落盘：%s、%s、%s、%s\n",
		filepath.Join(*outDir, report.FileVerdicts), filepath.Join(*outDir, report.FileTasks),
		filepath.Join(*outDir, report.FileAudit), filepath.Join(*outDir, report.FileDirty))
	return nil
}

func runExport(args []string) error {
	fs := flag.NewFlagSet("export", flag.ContinueOnError)
	batch := fs.String("batch", "", "批次号（必填）")
	fixtures := fs.String("fixtures", "tests/fixtures/batch", "投递目录")
	out := fs.String("out", "out/progress.xlsx", "xlsx 输出路径")
	nowStr := fs.String("now", "", "判定时点")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *batch == "" {
		return fmt.Errorf("必须指定 --batch")
	}
	now, err := parseNow(*nowStr)
	if err != nil {
		return err
	}
	res, err := app.RunReplay(app.ReplayOptions{Batch: *batch, Fixtures: *fixtures, Now: now})
	if err != nil {
		return err
	}
	rows := make([]export.ProgressRow, 0, len(res.Tasks))
	for _, st := range res.Tasks {
		refs := make([]string, 0, len(st.Task.CheckItems))
		for _, item := range st.Task.CheckItems {
			refs = append(refs, item.ClauseRef)
		}
		rows = append(rows, export.ProgressRow{
			BatchNo: st.Task.BatchNo, TaskID: st.Task.TaskID, DeptName: st.Task.DeptName,
			State: string(st.State), OverdueDays: st.OverdueDays,
			ClauseRef: strings.Join(refs, " / "),
		})
	}
	if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
		return err
	}
	f, err := os.Create(*out)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := export.WriteProgressXLSX(f, export.Input{BatchNo: *batch, CatalogVersion: res.Catalog.CatalogVersion(), Rows: rows}); err != nil {
		return err
	}
	fmt.Printf("《本批督查进度表》已导出：%s（%d 张检查单）\n", *out, len(rows))
	return nil
}

func runSubmit(args []string) error {
	fs := flag.NewFlagSet("submit", flag.ContinueOnError)
	batch := fs.String("batch", "", "批次号（必填）")
	taskID := fs.String("task", "", "检查单号（必填）")
	operator := fs.String("operator", "", "确认人工号（必填）")
	fixtures := fs.String("fixtures", "tests/fixtures/batch", "投递目录")
	db := fs.String("db", os.Getenv("QC_STATE_DB"), "本地状态库路径")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *batch == "" || *taskID == "" || *operator == "" {
		return fmt.Errorf("必须指定 --batch、--task 与 --operator")
	}
	statePath := *db
	if strings.TrimSpace(statePath) == "" {
		statePath = "data/state.db"
	}
	if err := os.MkdirAll(filepath.Dir(statePath), 0o755); err != nil {
		return err
	}
	res, err := app.RunReplay(app.ReplayOptions{Batch: *batch, Fixtures: *fixtures})
	if err != nil {
		return err
	}
	ids := []string{}
	for _, f := range res.Findings {
		if f.TaskID == *taskID && f.ReviewStatus == model.ReviewPending {
			ids = append(ids, f.FindingID)
		}
	}
	if len(ids) == 0 {
		return fmt.Errorf("检查单 %s 没有待人工确认的结论", *taskID)
	}
	provider, err := app.NewRuntimeProvider(*batch, *fixtures, statePath)
	if err != nil {
		return err
	}
	defer provider.Close()
	result := provider.Confirm(ui.ConfirmRequest{FindingIDs: ids, Confirmed: true, ConfirmedBy: *operator})
	if result.ErrorCode != "" {
		return fmt.Errorf("%s：%s", result.ErrorCode, result.Message)
	}
	fmt.Printf("写回完成：批次 %s · 检查单 %s · 回执 %s（重复提交：%v）\n",
		*batch, *taskID, result.ReceiptID, result.Duplicate)
	return nil
}

func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	addr := fs.String("addr", "127.0.0.1:0", "监听地址（只绑回环）")
	batch := fs.String("batch", "示例批次", "本机快照批次")
	fixtures := fs.String("fixtures", "tests/fixtures/batch", "投递目录")
	demo := fs.Bool("demo", false, "用内置演示快照（不接本地状态库与出站客户端）")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var provider ui.Provider
	if *demo {
		p, err := ui.NewDemoProvider()
		if err != nil {
			return err
		}
		provider = p
	} else {
		statePath := os.Getenv("QC_STATE_DB")
		if strings.TrimSpace(statePath) == "" {
			statePath = "data/state.db"
		}
		if err := os.MkdirAll(filepath.Dir(statePath), 0o755); err != nil {
			return err
		}
		p, err := app.NewRuntimeProvider(*batch, *fixtures, statePath)
		if err != nil {
			return err
		}
		defer p.Close()
		provider = p
	}
	handler, err := ui.HandlerWithProvider(provider)
	if err != nil {
		return err
	}
	ln, actual, err := ui.Listen(*addr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	fmt.Printf("本机单页已就绪：http://%s/\n", actual)
	fmt.Println("界面资源已打进二进制（web/ + design-system/tokens.css）；按 Ctrl+C 退出。")
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func runBench(args []string) error {
	fs := flag.NewFlagSet("bench", flag.ContinueOnError)
	root := fs.String("root", ".", "项目根目录")
	if err := fs.Parse(args); err != nil {
		return err
	}
	set, err := bench.GenerateReports(*root)
	if err != nil {
		return err
	}
	fmt.Printf("对拍报告已生成：%s、%s、%s、%s\n",
		set.MatrixJSON, set.MatrixMD, set.ErrorsMD, set.SupervisionMD)
	return nil
}

func runDoctor(args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	fmt.Println(app.DescribeConfig())
	fmt.Println("本地状态库：默认 data/state.db（可用 QC_STATE_DB 覆盖），文件不存在时首次写回自动创建。")
	fmt.Println("模型网关：未配置 OPENAI_BASE_URL / OPENAI_MODEL 时为规则模式，不产出缺陷结论、不写回。")
	fmt.Println("条款库：已内嵌 CS2024.1；原文一致性守门命令见 README「验收与自检」。")
	return nil
}

func runGenDemo(args []string) error {
	fs := flag.NewFlagSet("gen-demo", flag.ContinueOnError)
	out := fs.String("out", ".", "输出根目录（默认项目根目录）")
	if err := fs.Parse(args); err != nil {
		return err
	}
	// 固定种子、离线、逐字节一致的生成逻辑集中在 scripts/gen_demo_batch.go；
	// 这里以子进程调用同一份脚本，避免复制一份会漂移的生成器。
	cmd := exec.Command("go", "run", "./scripts/gen_demo_batch.go", "-out", *out)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Dir = "."
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("生成演示与压力集失败：%w", err)
	}
	return nil
}
