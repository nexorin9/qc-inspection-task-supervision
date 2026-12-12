package scheduler

import (
	"errors"
	"sync"
	"testing"
	"time"

	"qc-inspection-task-supervision/internal/engine"
	"qc-inspection-task-supervision/internal/model"
)

type staticSource struct {
	batches []Batch
}

func (s *staticSource) PendingBatches() []Batch { return append([]Batch{}, s.batches...) }

type countingHandler struct {
	mu      sync.Mutex
	called  []string
	block   chan struct{}
	entered chan string
}

func (h *countingHandler) ProcessBatch(batchNo string, now time.Time) error {
	h.mu.Lock()
	h.called = append(h.called, batchNo)
	h.mu.Unlock()
	if h.entered != nil {
		h.entered <- batchNo
	}
	if h.block != nil {
		<-h.block
	}
	return nil
}

func (h *countingHandler) Count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.called)
}

func TestScanOnceIdempotent(t *testing.T) {
	src := &staticSource{batches: []Batch{{BatchNo: "批次甲", Generation: 1}}}
	h := &countingHandler{}
	s := NewScanner(NewFakeClock(time.Now()), src, h, time.Hour)
	if err := s.ScanOnce(); err != nil {
		t.Fatal(err)
	}
	if err := s.ScanOnce(); err != nil {
		t.Fatal(err)
	}
	if h.Count() != 1 {
		t.Fatalf("重复扫描不得重复建实例，期望 1 次，实际 %d", h.Count())
	}
	// 同批次新 generation 代表有新工作，应再次处理。
	src.batches = []Batch{{BatchNo: "批次甲", Generation: 2}}
	if err := s.ScanOnce(); err != nil {
		t.Fatal(err)
	}
	if h.Count() != 2 {
		t.Fatalf("新一代应被处理，实际 %d 次", h.Count())
	}
}

func TestStartStopWaitsForInFlightBatch(t *testing.T) {
	block := make(chan struct{})
	entered := make(chan string, 1)
	h := &countingHandler{block: block, entered: entered}
	src := &staticSource{batches: []Batch{
		{BatchNo: "批次甲", Generation: 1},
		{BatchNo: "批次乙", Generation: 1},
	}}
	s := NewScanner(NewFakeClock(time.Now()), src, h, 10*time.Millisecond)
	s.Start()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("扫描未触发")
	}
	stopped := make(chan struct{})
	go func() { s.Stop(); close(stopped) }()

	// Stop 已发出，但当前批次仍在飞行中，不应中断。
	if !s.InFlight() {
		t.Fatal("当前批次应处于处理中")
	}
	select {
	case <-stopped:
		t.Fatal("Stop 不应在批次处理完之前返回")
	case <-time.After(30 * time.Millisecond):
	}
	close(block)
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("当前批次处理完后 Stop 应返回")
	}
	if h.Count() != 1 {
		t.Fatalf("停止后只应处理完当前 1 批，实际 %d 批", h.Count())
	}
	if err := s.ScanOnce(); !errors.Is(err, ErrStopped) {
		t.Fatalf("停止后不应再扫描，实际 %v", err)
	}
}

func TestOverdueTimerWithFakeClock(t *testing.T) {
	clock := NewFakeClock(time.Date(2026, 11, 16, 9, 0, 0, 0, time.FixedZone("CST", 8*3600)))
	e := engine.New()
	deadline := time.Date(2026, 11, 20, 18, 0, 0, 0, clock.Now().Location())
	if err := e.LoadTask(model.InspectionTask{
		BatchNo: "批次甲", TaskID: "ZD-T", Deadline: deadline, Revision: 1,
	}); err != nil {
		t.Fatal(err)
	}
	// 派发一次（合法时序）。
	ev := model.TaskEvent{BatchNo: "批次甲", TaskID: "ZD-T", Seq: 1, Topic: engine.TopicDispatch,
		OccurredAt: clock.Now(), Actor: model.Actor{OperatorName: "专员"}, Revision: 1}
	ev.IdempotencyKey = model.EventIdempotencyKey(ev)
	if err := e.Apply(ev); err != nil {
		t.Fatal(err)
	}

	timer := NewOverdueTimer(clock, e)
	clock.Set(deadline.Add(24 * time.Hour))
	if got := timer.Tick(); len(got) != 1 {
		t.Fatalf("到期应产出 1 条事件，实际 %d", len(got))
	}
	if got := timer.Tick(); len(got) != 0 {
		t.Fatalf("重复扫描不应重复产到期事件，实际 %d", len(got))
	}
	if len(timer.Events()) != 1 {
		t.Fatalf("累计到期事件应恒为 1，实际 %d", len(timer.Events()))
	}
}

func TestFakeClockAdvance(t *testing.T) {
	c := NewFakeClock(time.Unix(0, 0))
	c.Advance(5 * time.Second)
	if !c.Now().Equal(time.Unix(5, 0)) {
		t.Fatalf("时钟推进失败：%v", c.Now())
	}
	c.Set(time.Unix(100, 0))
	if !c.Now().Equal(time.Unix(100, 0)) {
		t.Fatalf("时钟设定失败：%v", c.Now())
	}
}

func TestRealClockAvailable(t *testing.T) {
	if RealClock().Now().IsZero() {
		t.Fatal("真实时钟不应返回零值")
	}
}
