package policy

import (
	"errors"
	"testing"
	"time"
)

func cn() *time.Location { return time.FixedZone("CST", 8*3600) }

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.ParseInLocation("2006-01-02 15:04", s, cn())
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestDefaultRegistersTwoCalendars(t *testing.T) {
	r := Default()
	for _, v := range []string{"NATURAL/DOWNLOAD", "WORKDAY/DISPATCH"} {
		if r.Bound("b-" + v) != "" {
			t.Fatal("未绑定的批次不应有口径")
		}
		if err := r.Bind("b-"+v, v); err != nil {
			t.Fatalf("默认登记的版本 %s 应可绑定：%v", v, err)
		}
		if got := r.Bound("b-" + v); got != v {
			t.Fatalf("绑定回读期望 %s，实际 %s", v, got)
		}
	}
	versions := r.RegisteredVersions()
	if len(versions) < 2 {
		t.Fatalf("默认至少登记两套口径，实际 %d", len(versions))
	}
}

func TestRegisterRejectsDuplicateAndInvalid(t *testing.T) {
	r := Default()
	if err := r.Register("NATURAL/DOWNLOAD", Policy{Calendar: CalendarNatural}); !errors.Is(err, ErrVersionExists) {
		t.Fatalf("重复登记应报 ErrVersionExists，实际 %v", err)
	}
	if err := r.Register("", Policy{Calendar: CalendarNatural}); !errors.Is(err, ErrVersionNotRegistered) {
		t.Fatalf("空版本应报 ErrVersionNotRegistered，实际 %v", err)
	}
	if err := r.Register("BAD", Policy{Calendar: "LUNAR"}); !errors.Is(err, ErrInvalidCalendar) {
		t.Fatalf("非法日历应报 ErrInvalidCalendar，实际 %v", err)
	}
	if err := r.Register("BADDATE", Policy{Calendar: CalendarWorkday, Holidays: []string{"2026/11/20"}}); !errors.Is(err, ErrInvalidDate) {
		t.Fatalf("非法日期应报 ErrInvalidDate，实际 %v", err)
	}
}

func TestBindUnknownVersionAndIdempotent(t *testing.T) {
	r := Default()
	if err := r.Bind("批次甲", "NOT-EXIST"); !errors.Is(err, ErrVersionNotRegistered) {
		t.Fatalf("绑定未登记版本应报错，实际 %v", err)
	}
	if err := r.Bind("批次甲", "NATURAL/DOWNLOAD"); err != nil {
		t.Fatal(err)
	}
	if err := r.Bind("批次甲", "NATURAL/DOWNLOAD"); err != nil {
		t.Fatalf("同版本重复绑定应幂等：%v", err)
	}
	if err := r.Bind("批次甲", "WORKDAY/OTHER"); err == nil {
		t.Fatal("历史批次改绑应被拒绝")
	}
}

func TestNaturalOverdueDays(t *testing.T) {
	r := Default()
	if err := r.Bind("批次自然", "NATURAL/DOWNLOAD"); err != nil {
		t.Fatal(err)
	}
	deadline := mustTime(t, "2026-11-20 18:00")
	got, err := r.OverdueDays("批次自然", deadline, mustTime(t, "2026-11-21 09:00"))
	if err != nil || got != 1 {
		t.Fatalf("跨天 1 日期望 1 天，实际 %d / %v", got, err)
	}
	got, err = r.OverdueDays("批次自然", deadline, mustTime(t, "2026-11-20 20:00"))
	if err != nil || got != 0 {
		t.Fatalf("当天未跨日期望 0 天，实际 %d / %v", got, err)
	}
	got, err = r.OverdueDays("批次自然", deadline, deadline)
	if err != nil || got != 0 {
		t.Fatalf("等于截止日期望 0 天，实际 %d / %v", got, err)
	}
}

func TestWorkdayRequiresHolidayTable(t *testing.T) {
	r := Default()
	if err := r.Bind("批次工作", "WORKDAY/DISPATCH"); err != nil {
		t.Fatal(err)
	}
	deadline := mustTime(t, "2026-11-20 18:00")
	_, err := r.OverdueDays("批次工作", deadline, mustTime(t, "2026-11-25 09:00"))
	if !errors.Is(err, ErrWorkdayNotRegistered) {
		t.Fatalf("工作日口径缺节假日表应明确报错，实际 %v", err)
	}
}

func TestNaturalAndWorkdayDifferForSameDeadline(t *testing.T) {
	r := Default()
	if err := r.Bind("批次自然2", "NATURAL/DOWNLOAD"); err != nil {
		t.Fatal(err)
	}
	// 登记一套带节假日表的工作日口径。
	if err := r.Register("WORKDAY/TEST", Policy{
		Calendar:      CalendarWorkday,
		OverdueAnchor: AnchorDispatch,
		Holidays:      []string{"2026-11-25"},
		MakeupDays:    []string{},
	}); err != nil {
		t.Fatal(err)
	}
	if err := r.Bind("批次工作2", "WORKDAY/TEST"); err != nil {
		t.Fatal(err)
	}
	deadline := mustTime(t, "2026-11-20 18:00")
	now := mustTime(t, "2026-11-25 18:00")
	natural, err := r.OverdueDays("批次自然2", deadline, now)
	if err != nil {
		t.Fatal(err)
	}
	workday, err := r.OverdueDays("批次工作2", deadline, now)
	if err != nil {
		t.Fatal(err)
	}
	if natural != 5 {
		t.Fatalf("自然日跨 5 天期望 5，实际 %d", natural)
	}
	if workday >= natural {
		t.Fatalf("工作日扣除周末与节假日后应小于自然日：工作日 %d vs 自然日 %d", workday, natural)
	}
}

func TestMakeupDayCountsAsWorkday(t *testing.T) {
	r := Default()
	if err := r.Register("WORKDAY/MAKEUP", Policy{
		Calendar:   CalendarWorkday,
		Holidays:   []string{"2026-11-25"},
		MakeupDays: []string{"2026-11-21"}, // 周六调休上班
	}); err != nil {
		t.Fatal(err)
	}
	if err := r.Bind("批次调休", "WORKDAY/MAKEUP"); err != nil {
		t.Fatal(err)
	}
	deadline := mustTime(t, "2026-11-20 18:00")
	_, err := r.OverdueDays("批次调休", deadline, mustTime(t, "2026-11-23 18:00"))
	if err != nil {
		t.Fatalf("调休登记后应可计算：%v", err)
	}
}

func TestHistoryNotAffectedByNewVersion(t *testing.T) {
	r := Default()
	if err := r.Bind("老批次", "NATURAL/DOWNLOAD"); err != nil {
		t.Fatal(err)
	}
	deadline := mustTime(t, "2026-11-20 18:00")
	now := mustTime(t, "2026-11-25 18:00")
	before, err := r.OverdueDays("老批次", deadline, now)
	if err != nil {
		t.Fatal(err)
	}
	// 升级全局登记不影响老批次绑定。
	if err := r.Register("NATURAL/DOWNLOAD-V2", Policy{Calendar: CalendarNatural}); err != nil {
		t.Fatal(err)
	}
	after, err := r.OverdueDays("老批次", deadline, now)
	if err != nil || after != before {
		t.Fatalf("历史批次结果不应漂移：%d → %d / %v", before, after, err)
	}
}

func TestOverdueDaysUnboundReturnsError(t *testing.T) {
	r := Default()
	_, err := r.OverdueDays("未绑定批次", mustTime(t, "2026-11-20 18:00"), mustTime(t, "2026-11-25 18:00"))
	if !errors.Is(err, ErrBatchNotBound) {
		t.Fatalf("未绑定批次应报 ErrBatchNotBound，实际 %v", err)
	}
}

func TestCompareVersions(t *testing.T) {
	if CompareVersions("v1", "v2") != -1 {
		t.Fatal("v1 < v2 应返回 -1")
	}
	if CompareVersions("v2", "v1") != 1 {
		t.Fatal("v2 > v1 应返回 1")
	}
	if CompareVersions("v1", "v1") != 0 {
		t.Fatal("相等应返回 0")
	}
}
