// Package policy 登记可版本化的院内时限口径。
//
// 口径差异（自然日 / 工作日、逾期起算日、回报完成定义）逐院不同、逐版不同，
// 不能写死在状态机里；本包把它们登记成 Policy，并按 batch_no 绑定版本，
// 历史批次始终按绑定版本计算，不随全局登记变化而漂移。
package policy

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// 时限日历的稳定取值。
const (
	CalendarNatural = "NATURAL"
	CalendarWorkday = "WORKDAY"
)

// 逾期起算日的稳定取值。
const (
	AnchorDownload = "DOWNLOAD"
	AnchorDispatch = "DISPATCH"
)

// 完成定义的稳定取值。
const (
	CompletionSubmitted = "SUBMITTED"
	CompletionReviewed  = "REVIEWED"
)

// Policy 是一套可登记的院内口径。
//
// Holidays 与 MakeupDays 使用 "2006-01-02" 格式；工作日口径缺节假日表时
// 拒绝计算，不按自然日糊弄。
type Policy struct {
	Calendar             string
	OverdueAnchor        string
	CompletionDefinition string
	Holidays             []string
	MakeupDays           []string
}

// 稳定错误码。
var (
	ErrVersionNotRegistered = errors.New("口径版本未登记")
	ErrVersionExists        = errors.New("口径版本已登记")
	ErrBatchNotBound        = errors.New("批次口径未绑定")
	ErrWorkdayNotRegistered = errors.New("工作日口径未登记节假日表")
	ErrInvalidCalendar      = errors.New("时限口径取值非法")
	ErrInvalidDate          = errors.New("节假日/调休日期格式非法")
)

// Registry 是口径登记中心，并发安全。
type Registry struct {
	mu       sync.RWMutex
	policies map[string]Policy
	bindings map[string]string
}

// Default 返回登记好两套默认口径的登记中心：
//
//   - NATURAL/DOWNLOAD：自然日口径，按下发日起算，材料提交即完成；
//   - WORKDAY/DISPATCH：工作日口径，按派发起算，复核通过才算完成。
//
// 同时登记短别名 NATURAL / WORKDAY，便于历史批次直接绑定。
func Default() *Registry {
	r := &Registry{policies: map[string]Policy{}, bindings: map[string]string{}}
	_ = r.Register("NATURAL/DOWNLOAD", Policy{
		Calendar:             CalendarNatural,
		OverdueAnchor:        AnchorDownload,
		CompletionDefinition: CompletionSubmitted,
	})
	_ = r.Register("WORKDAY/DISPATCH", Policy{
		Calendar:             CalendarWorkday,
		OverdueAnchor:        AnchorDispatch,
		CompletionDefinition: CompletionReviewed,
	})
	_ = r.Register("NATURAL", Policy{
		Calendar:             CalendarNatural,
		OverdueAnchor:        AnchorDownload,
		CompletionDefinition: CompletionSubmitted,
	})
	_ = r.Register("WORKDAY", Policy{
		Calendar:             CalendarWorkday,
		OverdueAnchor:        AnchorDispatch,
		CompletionDefinition: CompletionReviewed,
	})
	return r
}

// Register 登记一个口径版本。版本名为空或重复登记均返回错误。
func (r *Registry) Register(version string, p Policy) error {
	version = strings.TrimSpace(version)
	if version == "" {
		return fmt.Errorf("%w：版本名为空", ErrVersionNotRegistered)
	}
	if p.Calendar != CalendarNatural && p.Calendar != CalendarWorkday {
		return fmt.Errorf("%w：%q", ErrInvalidCalendar, p.Calendar)
	}
	for _, d := range append(append([]string{}, p.Holidays...), p.MakeupDays...) {
		if _, err := time.Parse("2006-01-02", d); err != nil {
			return fmt.Errorf("%w：%q", ErrInvalidDate, d)
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.policies == nil {
		r.policies = map[string]Policy{}
	}
	if _, exists := r.policies[version]; exists {
		return fmt.Errorf("%w：%s", ErrVersionExists, version)
	}
	p.Holidays = append([]string{}, p.Holidays...)
	p.MakeupDays = append([]string{}, p.MakeupDays...)
	r.policies[version] = p
	return nil
}

// Bind 把一个批次绑定到已登记口径版本。重复绑定同版本幂等，绑定到不同版本返回错误。
func (r *Registry) Bind(batchNo, version string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.bindings == nil {
		r.bindings = map[string]string{}
	}
	if _, ok := r.policies[version]; !ok {
		return fmt.Errorf("%w：%s", ErrVersionNotRegistered, version)
	}
	if old, ok := r.bindings[batchNo]; ok && old != version {
		return fmt.Errorf("批次 %s 已绑定口径 %s，拒绝改绑 %s（历史结论按原口径保留）", batchNo, old, version)
	}
	r.bindings[batchNo] = version
	return nil
}

// Bound 返回批次绑定的口径版本；未绑定返回空串。
func (r *Registry) Bound(batchNo string) string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.bindings[batchNo]
}

// OverdueDays 按批次绑定的口径计算逾期天数。
//
// 截止日当天不算逾期，跨过一个计一天；工作日口径扣除节假日并把调休日记为工作日。
func (r *Registry) OverdueDays(batchNo string, deadline, now time.Time) (int, error) {
	version := r.Bound(batchNo)
	if version == "" {
		return 0, fmt.Errorf("%w：%s", ErrBatchNotBound, batchNo)
	}
	r.mu.RLock()
	p, ok := r.policies[version]
	r.mu.RUnlock()
	if !ok {
		return 0, fmt.Errorf("%w：%s", ErrVersionNotRegistered, version)
	}
	if deadline.IsZero() || now.IsZero() || !now.After(deadline) {
		return 0, nil
	}
	loc := deadline.Location()
	if loc == nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	dl := deadline.In(loc)
	nl := now.In(loc)
	start := dateAt(dl)
	end := dateAt(nl)
	if !end.After(start) {
		return 0, nil
	}
	switch p.Calendar {
	case CalendarNatural:
		return naturalDays(start, end), nil
	case CalendarWorkday:
		if len(p.Holidays) == 0 {
			return 0, fmt.Errorf("%w：版本 %s", ErrWorkdayNotRegistered, version)
		}
		return workdayDays(start, end, p), nil
	default:
		return 0, fmt.Errorf("%w：%q", ErrInvalidCalendar, p.Calendar)
	}
}

// CompareVersions 按字典升序比较两个版本名，返回 -1 / 0 / 1。
func CompareVersions(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

// dateAt 取某时区的当日 00:00。
func dateAt(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}

// naturalDays 计算 end 比 start 晚多少个自然日（不含 start 当天）。
func naturalDays(start, end time.Time) int {
	return int(end.Sub(start).Hours() / 24)
}

// workdayDays 计算 (start, end] 区间内的工作日天数。
func workdayDays(start, end time.Time, p Policy) int {
	holidays := map[string]bool{}
	for _, d := range p.Holidays {
		holidays[d] = true
	}
	makeups := map[string]bool{}
	for _, d := range p.MakeupDays {
		makeups[d] = true
	}
	total := 0
	for d := start.AddDate(0, 0, 1); !d.After(end); d = d.AddDate(0, 0, 1) {
		key := d.Format("2006-01-02")
		if holidays[key] {
			continue
		}
		wd := d.Weekday()
		if (wd == time.Saturday || wd == time.Sunday) && !makeups[key] {
			continue
		}
		total++
	}
	return total
}

// RegisteredVersions 返回已登记版本（升序），便于运维核对。
func (r *Registry) RegisteredVersions() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.policies))
	for v := range r.policies {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}
