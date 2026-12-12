package webhook

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

var fixedNow = time.Date(2026, 12, 1, 10, 1, 0, 0, time.UTC)
var fixedTS = strconv.FormatInt(fixedNow.Unix(), 10)

func sign(secret, ts string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(ts + "."))
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

func makeRequest(t *testing.T, secret string, ev Event, ts string, now time.Time, tamper bool) *http.Request {
	t.Helper()
	body, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	if tamper {
		body = []byte(strings.ReplaceAll(string(body), ev.TaskID, ev.TaskID+"X"))
	}
	r := httptest.NewRequest(http.MethodPost, "/internal/inspection-events", bytes.NewReader(body))
	r.Header.Set(timestampHeader, ts)
	r.Header.Set(signatureHeader, sign(secret, ts, body))
	return r
}

func validEvent(seq int) Event {
	return Event{
		EventID: "EVT-1", Seq: seq, Topic: "/inspection/report",
		BatchNo: "B1", TaskID: "T1", OccurredAt: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
		Revision: 1,
	}
}

func enabledHandler(t *testing.T) (*Handler, *MemorySecuritySink) {
	t.Helper()
	sink := &MemorySecuritySink{}
	h, err := NewHandler(Config{Secret: "sec", Enabled: true, TimestampWindow: 5 * time.Minute}, sink)
	if err != nil {
		t.Fatal(err)
	}
	h.SetClock(func() time.Time { return fixedNow })
	return h, sink
}

func TestConfigFromEnv_DefaultOff(t *testing.T) {
	t.Setenv("QC_WEBHOOK_SECRET", "")
	t.Setenv("QC_WEBHOOK_ENABLED", "")
	cfg, err := ConfigFromEnv()
	if err != nil || cfg.Enabled {
		t.Fatalf("默认应关闭：%+v %v", cfg, err)
	}
	h, _ := NewHandler(cfg, nil)
	if h.Enabled() {
		t.Fatalf("无密钥时监听不应开启")
	}

	t.Setenv("QC_WEBHOOK_ENABLED", "true")
	if _, err := ConfigFromEnv(); CodeOf(err) != ErrorCodeConfig {
		t.Fatalf("显式开启但缺密钥应报配置错误，得到 %v", err)
	}

	t.Setenv("QC_WEBHOOK_SECRET", "sec")
	cfg, err = ConfigFromEnv()
	if err != nil || !cfg.Enabled {
		t.Fatalf("显式开启且有密钥应启用：%+v %v", cfg, err)
	}
}

func TestDefaultOffRejectsEverything(t *testing.T) {
	h, _ := NewHandler(Config{Secret: "sec", Enabled: false}, nil)
	r := makeRequest(t, "sec", validEvent(1), fixedTS, time.Now(), false)
	_, err := h.Accept(r)
	if CodeOf(err) != ErrorCodeDisabled {
		t.Fatalf("默认关闭应拒绝：%v", err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("默认关闭应返回 503，得到 %d", rec.Code)
	}
}

func TestSignatureMismatch(t *testing.T) {
	h, sink := enabledHandler(t)
	// 签名用 sec 生成，但服务端密钥换成别的。
	h.cfg.Secret = "attacker"
	r := makeRequest(t, "sec", validEvent(1), fixedTS, time.Now(), false)
	_, err := h.Accept(r)
	if CodeOf(err) != ErrorCodeSignature {
		t.Fatalf("签名不符应报 %s，得到 %v", ErrorCodeSignature, err)
	}
	events := sink.Events()
	if len(events) != 1 || events[0].Type != "signature_invalid" {
		t.Fatalf("应记录安全事件：%+v", events)
	}
}

func TestTimestampReplayWindow(t *testing.T) {
	h, sink := enabledHandler(t)
	// 时间戳远早于当前时间（>5 分钟窗口）。
	r := makeRequest(t, "sec", validEvent(1), "1700000000", time.Now(), false)
	_, err := h.Accept(r)
	if CodeOf(err) != ErrorCodeReplay {
		t.Fatalf("重放应报 %s，得到 %v", ErrorCodeReplay, err)
	}
	events := sink.Events()
	if len(events) != 1 || events[0].Type != "replay_rejected" {
		t.Fatalf("应记录重放安全事件：%+v", events)
	}
}

func TestDuplicateDelivery(t *testing.T) {
	h, sink := enabledHandler(t)
	ts := fixedTS
	r1 := makeRequest(t, "sec", validEvent(1), ts, time.Now(), false)
	got1, err := h.Accept(r1)
	if err != nil || len(got1) != 1 {
		t.Fatalf("首次投递应成功：%+v %v", got1, err)
	}
	ev2 := validEvent(2)
	ev2.EventID = "EVT-1" // 同一事件 ID，seq 不同也不得二次推进
	r2 := makeRequest(t, "sec", ev2, ts, time.Now(), false)
	_, err = h.Accept(r2)
	if CodeOf(err) != ErrorCodeDuplicate {
		t.Fatalf("重复投递应报 %s，得到 %v", ErrorCodeDuplicate, err)
	}
	// HTTP 层重复投递按幂等成功返回 202，但不会进入重排器。
	// 用新的请求体重放同一事件 ID（请求体只能读一次）。
	r2again := makeRequest(t, "sec", ev2, ts, time.Now(), false)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r2again)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("重复投递 HTTP 应 202，得到 %d", rec.Code)
	}
	found := false
	for _, e := range sink.Events() {
		if e.Type == "duplicate" {
			found = true
		}
	}
	if !found {
		t.Fatalf("应记录重复投递安全事件")
	}
}

func TestOutOfOrderReorder(t *testing.T) {
	r := NewReorderer()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	mk := func(seq int, delta int) Event {
		ev := validEvent(seq)
		ev.EventID = "E-" + string(rune('0'+seq))
		ev.OccurredAt = base.Add(time.Duration(delta) * time.Second)
		return ev
	}
	// 到达顺序 3,1,2；应按 1,2,3 交付。
	if got := r.Add(mk(3, 30)); len(got) != 0 {
		t.Fatalf("seq=3 先到应缓冲：%+v", got)
	}
	if got := r.Add(mk(1, 10)); len(got) != 1 || got[0].Seq != 1 {
		t.Fatalf("seq=1 到达应交付 1：%+v", got)
	}
	got := r.Add(mk(2, 20))
	if len(got) != 2 || got[0].Seq != 2 || got[1].Seq != 3 {
		t.Fatalf("seq=2 到达后应按序交付 2,3：%+v", got)
	}
	if r.Pending() != 0 {
		t.Fatalf("缓冲应清空，pending=%d", r.Pending())
	}
	// 迟到的旧事件不得再推进。
	if got := r.Add(mk(1, 5)); len(got) != 0 {
		t.Fatalf("迟到旧事件应丢弃：%+v", got)
	}
	// 纯排序函数同 seq 按 occurred_at。
	sorted := SortEvents([]Event{mk(2, 20), mk(2, 10), mk(1, 0)})
	if sorted[0].Seq != 1 || sorted[1].OccurredAt.After(sorted[2].OccurredAt) {
		t.Fatalf("SortEvents 顺序错误：%+v", sorted)
	}
}

func TestMissingFieldsToUnprocessableQueue(t *testing.T) {
	h, sink := enabledHandler(t)
	ev := validEvent(1)
	ev.TaskID = "" // 缺检查单号
	r := makeRequest(t, "sec", ev, fixedTS, time.Now(), false)
	_, err := h.Accept(r)
	if CodeOf(err) != ErrorCodeUnprocessable || !strings.Contains(err.Error(), "task_id") {
		t.Fatalf("字段缺失应报不可处理：%v", err)
	}
	q := h.Unprocessable()
	if len(q) != 1 || q[0].Event.TaskID != "" || !strings.Contains(q[0].Reason, "task_id") {
		t.Fatalf("应入不可处理队列：%+v", q)
	}
	// 同一事件 ID 的坏事件不得占用去重名额，补正后仍可处理。
	ev.TaskID = "T1"
	r = makeRequest(t, "sec", ev, fixedTS, time.Now(), false)
	got, err := h.Accept(r)
	if err != nil || len(got) != 1 {
		t.Fatalf("补正后应可处理：%+v %v", got, err)
	}
	found := false
	for _, e := range sink.Events() {
		if e.Type == "unprocessable" {
			found = true
		}
	}
	if !found {
		t.Fatalf("应记录不可处理安全事件")
	}
}

func TestToTaskEventIdempotencyStable(t *testing.T) {
	ev := validEvent(1)
	a := ev.ToTaskEvent()
	ev.Fingerprint = "F-1"
	b := ev.ToTaskEvent()
	if a.IdempotencyKey == "" || a.IdempotencyKey == b.IdempotencyKey {
		t.Fatalf("事件幂等键应由内容派生且随内容变化：%s %s", a.IdempotencyKey, b.IdempotencyKey)
	}
}
