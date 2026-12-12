package bench

import (
	"fmt"
	"runtime"
	"sort"
	"time"

	"qc-inspection-task-supervision/internal/clause"
)

// 人工基线口径：spec.md「惊艳点」给出的本周 40 余张检查单约 90 分钟/周，
// 含翻群消息、抄 Excel、人工翻找逾期；本产品对同一批金标准事件序列计时。
const humanBaselineMinutes = 90.0

// BenchResult 是一组真实计时结果。
type BenchResult struct {
	SampleCount          int           `json:"sample_count"`
	Iterations           int           `json:"iterations"`
	MedianBatchDuration  time.Duration `json:"median_batch_duration"`
	MedianPerCase        time.Duration `json:"median_per_case"`
	HumanBaselineMinutes float64       `json:"human_baseline_minutes"`
	Speedup              float64       `json:"speedup"`
	UnderTenSeconds      bool          `json:"under_ten_seconds"`
	Environment          string        `json:"environment"`
	Method               string        `json:"method"`
}

// BenchmarkSupervision 用真实计时函数测量产品对整批金标准的处理耗时。
//
// 计时只覆盖金标准事件序列的重放与判定（与人工基线的「本周这批单谁没交、
// 卡在哪一步、超期几天」同一口径），不含进程启动与报告落盘。
func BenchmarkSupervision(idx *Index, iterations int) (*BenchResult, error) {
	if iterations <= 0 {
		iterations = 21
	}
	cat, err := clause.Load()
	if err != nil {
		return nil, err
	}
	cases := idx.Cases()
	if len(cases) == 0 {
		return nil, fmt.Errorf("金标准为空，无法计时")
	}
	// 预热：排除首次装载与代码路径冷启动的影响。
	for _, c := range cases {
		_ = runCase(cat, c, ProfileFinal)
	}

	durations := make([]time.Duration, 0, iterations)
	for i := 0; i < iterations; i++ {
		start := time.Now()
		for _, c := range cases {
			_ = runCase(cat, c, ProfileFinal)
		}
		durations = append(durations, time.Since(start))
	}
	sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
	median := durations[len(durations)/2]

	seconds := median.Seconds()
	return &BenchResult{
		SampleCount:          len(cases),
		Iterations:           iterations,
		MedianBatchDuration:  median,
		MedianPerCase:        median / time.Duration(len(cases)),
		HumanBaselineMinutes: humanBaselineMinutes,
		Speedup:              (humanBaselineMinutes * 60) / seconds,
		UnderTenSeconds:      seconds < 10,
		Environment: fmt.Sprintf("Go %s / %s-%s / %d 逻辑核",
			runtime.Version(), runtime.GOOS, runtime.GOARCH, runtime.NumCPU()),
		Method: "time.Now()/time.Since() 计时；预热 1 遍后取 " + fmt.Sprintf("%d", iterations) +
			" 遍整批重放耗时的中位数；人工基线 90 分钟/周引自 spec.md 惊艳点口径，非实测。",
	}, nil
}
