// Command gen 跑首轮与终版对拍，并把四份报告写入 reports/。
//
//	go run ./internal/bench/gen
package main

import (
	"fmt"
	"os"

	"qc-inspection-task-supervision/internal/bench"
)

func main() {
	root, err := bench.FindProjectRoot()
	if err != nil {
		fmt.Fprintln(os.Stderr, "错误：", err)
		os.Exit(1)
	}
	set, err := bench.GenerateReports(root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "错误：", err)
		os.Exit(1)
	}
	for _, p := range []string{set.MatrixJSON, set.MatrixMD, set.ErrorsMD, set.SupervisionMD} {
		fmt.Println("已生成", p)
	}
}
