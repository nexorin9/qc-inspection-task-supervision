package model

import (
	"testing"
	"time"
)

func TestIdempotencyKey(t *testing.T) {
	a := IdempotencyKey("示例批次", "ZD-001", 1)
	b := IdempotencyKey("示例批次", "ZD-001", 1)
	if a != b {
		t.Fatalf("同一三元组应得到同一幂等键：%s != %s", a, b)
	}
	if len(a) != 64 {
		t.Fatalf("幂等键应为 sha256 十六进制（64 字符），实际 %d", len(a))
	}
	c := IdempotencyKey("示例批次", "ZD-001", 2)
	if a == c {
		t.Fatal("revision 不同应得到不同幂等键")
	}
	d := IdempotencyKey("其他批次", "ZD-001", 1)
	if a == d {
		t.Fatal("批次不同应得到不同幂等键")
	}
}

func TestEventIdempotencyKeyDeduplicatesSameContent(t *testing.T) {
	ev := TaskEvent{
		BatchNo: "示例批次",
		TaskID:  "ZD-001",
		Topic:   "/inspection/report",
		Payload: map[string]string{"check_item_code": "CS18-01-1", "quote": "问题描述"},
	}
	ev.OccurredAt = mustTime(t, "2026-11-19T10:12:00+08:00")

	same := ev
	same.Payload = map[string]string{"quote": "问题描述", "check_item_code": "CS18-01-1"}
	if EventIdempotencyKey(ev) != EventIdempotencyKey(same) {
		t.Fatal("内容相同的事件应得到同一事件幂等键（payload 顺序无关）")
	}

	other := ev
	other.OccurredAt = mustTime(t, "2026-11-19T10:13:00+08:00")
	if EventIdempotencyKey(ev) == EventIdempotencyKey(other) {
		t.Fatal("时间不同的回报应得到不同事件幂等键")
	}
}

func TestTransitionWhitelist(t *testing.T) {
	cases := []struct {
		from, to State
		want     bool
	}{
		{StateIssued, StateDispatched, true},
		{StateDispatched, StateExecuting, true},
		{StateExecuting, StatePendingReview, true},
		{StatePendingReview, StateClosed, true},
		{StateDispatched, StateClosed, false},
		{StateClosed, StateOverdue, false},
		{StateWithdrawn, StateExecuting, false},
		{StateWithdrawn, StateDispatched, true},
	}
	for _, c := range cases {
		if got := CanTransition(c.from, c.to); got != c.want {
			t.Errorf("跃迁 %s → %s 期望 %v，实际 %v", c.from, c.to, c.want, got)
		}
	}
}

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("时间解析失败 %s：%v", s, err)
	}
	return v
}
