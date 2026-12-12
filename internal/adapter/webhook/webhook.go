// Package webhook 实现院内集成平台的入站事件推送接收。
//
// 默认关闭：只有显式设置 QC_WEBHOOK_ENABLED=true 且配置 QC_WEBHOOK_SECRET
// 才监听。验签、时间戳防重放、事件 ID 去重、乱序重排与字段缺失隔离
// 都在本包内完成，安全事件单独记录供审计。
package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"qc-inspection-task-supervision/internal/model"
)

// 稳定错误码。
const (
	ErrorCodeConfig        = "WH_CONFIG_MISSING"
	ErrorCodeDisabled      = "WH_DISABLED"
	ErrorCodeSignature     = "WH_SIGNATURE_INVALID"
	ErrorCodeReplay        = "WH_TIMESTAMP_SKEW"
	ErrorCodeDuplicate     = "WH_DUPLICATE"
	ErrorCodeUnprocessable = "WH_UNPROCESSABLE"
	ErrorCodeBody          = "WH_BAD_BODY"
)

// WebhookError 是可判型的稳定错误。
type WebhookError struct {
	Code    string
	Message string
}

func (e *WebhookError) Error() string { return e.Code + ": " + e.Message }

func CodeOf(err error) string {
	if err == nil {
		return ""
	}
	var we *WebhookError
	if errors.As(err, &we) {
		return we.Code
	}
	return ErrorCodeBody
}

// Config 是入站配置。
type Config struct {
	Secret          string
	Enabled         bool
	TimestampWindow time.Duration
}

// ConfigFromEnv 从环境读取配置。默认关闭；显式开启但未配置密钥是配置错误。
func ConfigFromEnv() (Config, error) {
	secret := strings.TrimSpace(os.Getenv("QC_WEBHOOK_SECRET"))
	enabled := strings.EqualFold(strings.TrimSpace(os.Getenv("QC_WEBHOOK_ENABLED")), "true")
	cfg := Config{Secret: secret, Enabled: enabled, TimestampWindow: 5 * time.Minute}
	if enabled && secret == "" {
		return Config{}, &WebhookError{Code: ErrorCodeConfig, Message: "已启用入站监听但缺少 QC_WEBHOOK_SECRET"}
	}
	if v := strings.TrimSpace(os.Getenv("QC_WEBHOOK_TIMESTAMP_WINDOW_SECONDS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.TimestampWindow = time.Duration(n) * time.Second
		}
	}
	return cfg, nil
}

// Event 是入站事件，字段与内部 TaskEvent 对齐以便直接推进状态机。
type Event struct {
	EventID     string            `json:"event_id"`
	Seq         int               `json:"seq"`
	Topic       string            `json:"topic"`
	BatchNo     string            `json:"batch_no"`
	TaskID      string            `json:"task_id"`
	OccurredAt  time.Time         `json:"occurred_at"`
	Revision    int               `json:"revision"`
	Actor       model.Actor       `json:"actor"`
	Payload     map[string]string `json:"payload,omitempty"`
	Fingerprint string            `json:"fingerprint,omitempty"`
}

// ToTaskEvent 转换成内部领域事件；幂等键由内容指纹派生，重复投递不会二次推进。
func (e Event) ToTaskEvent() model.TaskEvent {
	ev := model.TaskEvent{
		EventID: e.EventID, BatchNo: e.BatchNo, TaskID: e.TaskID, Seq: e.Seq,
		Topic: e.Topic, OccurredAt: e.OccurredAt, Actor: e.Actor,
		Revision: e.Revision, Payload: e.Payload, Fingerprint: e.Fingerprint,
	}
	ev.IdempotencyKey = model.EventIdempotencyKey(ev)
	return ev
}

// SecurityEvent 是一条安全审计条目（只增不改）。
type SecurityEvent struct {
	Type       string    `json:"type"`
	EventID    string    `json:"event_id,omitempty"`
	Detail     string    `json:"detail,omitempty"`
	OccurredAt time.Time `json:"occurred_at"`
}

// SecuritySink 由总集成注入，把安全事件落审计链。
type SecuritySink interface {
	Record(ctx context.Context, event SecurityEvent) error
}

// Deduplicator 事件 ID 去重接口。Seen 返回 true 表示已处理过，并原子登记本次。
type Deduplicator interface {
	Seen(ctx context.Context, eventID string) (bool, error)
}

// MemorySecuritySink 是默认内存安全事件记录器。
type MemorySecuritySink struct{ events []SecurityEvent }

func (s *MemorySecuritySink) Record(_ context.Context, e SecurityEvent) error {
	s.events = append(s.events, e)
	return nil
}
func (s *MemorySecuritySink) Events() []SecurityEvent {
	return append([]SecurityEvent(nil), s.events...)
}

type memoryDedup struct{ seen map[string]bool }

func (d *memoryDedup) Seen(_ context.Context, id string) (bool, error) {
	if d.seen[id] {
		return true, nil
	}
	d.seen[id] = true
	return false, nil
}

// Handler 是入站 HTTP 处理器。
type Handler struct {
	cfg      Config
	now      func() time.Time
	security SecuritySink
	dedup    Deduplicator
	orderer  *Reorderer
	unproc   []UnprocessableEvent
}

// UnprocessableEvent 是字段缺失、无法推进的事件。
type UnprocessableEvent struct {
	Reason string          `json:"reason"`
	Raw    json.RawMessage `json:"raw,omitempty"`
	Event  Event           `json:"event,omitempty"`
}

// NewHandler 构造处理器。默认关闭时返回的处理器不监听任何事件。
func NewHandler(cfg Config, security SecuritySink) (*Handler, error) {
	if cfg.TimestampWindow <= 0 {
		cfg.TimestampWindow = 5 * time.Minute
	}
	if security == nil {
		security = &MemorySecuritySink{}
	}
	return &Handler{
		cfg:      cfg,
		now:      time.Now,
		security: security,
		dedup:    &memoryDedup{seen: map[string]bool{}},
		orderer:  NewReorderer(),
	}, nil
}

// SetClock 注入时钟，便于测试时间戳窗口。
func (h *Handler) SetClock(now func() time.Time) { h.now = now }

// SetDeduplicator 注入外部去重仓储（可选，默认内存去重）。
func (h *Handler) SetDeduplicator(d Deduplicator) { h.dedup = d }

// Enabled 返回监听是否开启。
func (h *Handler) Enabled() bool { return h.cfg.Enabled && h.cfg.Secret != "" }

// Unprocessable 返回不可处理事件队列副本。
func (h *Handler) Unprocessable() []UnprocessableEvent {
	return append([]UnprocessableEvent(nil), h.unproc...)
}

const (
	signatureHeader = "X-QC-Signature"
	timestampHeader = "X-QC-Timestamp"
)

// VerifySignature 用 HMAC-SHA256 校验签名。
// 签名内容为 "<unix 秒>.<原始请求体>"，接受 16 进制串或 sha256=<hex> 两种头格式。
func VerifySignature(secret, timestamp string, body []byte, signature string) error {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(timestamp))
	_, _ = mac.Write([]byte("."))
	_, _ = mac.Write(body)
	want := hex.EncodeToString(mac.Sum(nil))
	got := strings.TrimSpace(signature)
	got = strings.TrimPrefix(got, "sha256=")
	if len(got) != len(want) || !hmac.Equal([]byte(strings.ToLower(got)), []byte(want)) {
		return &WebhookError{Code: ErrorCodeSignature, Message: "HMAC-SHA256 验签不通过"}
	}
	return nil
}

// ParseAndVerify 校验时间戳窗口与签名，返回已验签的事件。
func (h *Handler) ParseAndVerify(r *http.Request) (Event, []byte, error) {
	if !h.Enabled() {
		return Event{}, nil, &WebhookError{Code: ErrorCodeDisabled, Message: "入站监听默认关闭，未显式启用"}
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return Event{}, nil, &WebhookError{Code: ErrorCodeBody, Message: "读取请求体失败: " + err.Error()}
	}
	ts := strings.TrimSpace(r.Header.Get(timestampHeader))
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		h.record("timestamp_invalid", "", "时间戳缺失或非法")
		return Event{}, body, &WebhookError{Code: ErrorCodeReplay, Message: "时间戳缺失或非法"}
	}
	delta := h.now().Sub(time.Unix(sec, 0))
	if delta < 0 {
		delta = -delta
	}
	if delta > h.cfg.TimestampWindow {
		h.record("replay_rejected", "", fmt.Sprintf("时间戳偏差 %s 超出窗口 %s", delta, h.cfg.TimestampWindow))
		return Event{}, body, &WebhookError{Code: ErrorCodeReplay, Message: "时间戳超出允许窗口，疑似重放"}
	}
	if err := VerifySignature(h.cfg.Secret, ts, body, r.Header.Get(signatureHeader)); err != nil {
		h.record("signature_invalid", "", "签名不符")
		return Event{}, body, err
	}
	var ev Event
	if err := json.Unmarshal(body, &ev); err != nil {
		return Event{}, body, &WebhookError{Code: ErrorCodeBody, Message: "事件体不是合法 JSON: " + err.Error()}
	}
	return ev, body, nil
}

// validateEvent 校验字段齐全；字段缺失不丢弃，交给调用方入不可处理队列。
func validateEvent(ev Event) error {
	var missing []string
	if strings.TrimSpace(ev.EventID) == "" {
		missing = append(missing, "event_id")
	}
	if ev.Seq <= 0 {
		missing = append(missing, "seq")
	}
	if strings.TrimSpace(ev.Topic) == "" {
		missing = append(missing, "topic")
	}
	if strings.TrimSpace(ev.BatchNo) == "" {
		missing = append(missing, "batch_no")
	}
	if strings.TrimSpace(ev.TaskID) == "" {
		missing = append(missing, "task_id")
	}
	if ev.OccurredAt.IsZero() {
		missing = append(missing, "occurred_at")
	}
	if len(missing) > 0 {
		return &WebhookError{Code: ErrorCodeUnprocessable, Message: "字段缺失：" + strings.Join(missing, "、")}
	}
	return nil
}

// Accept 验签后接收一个事件：字段缺失入队列、事件 ID 去重、乱序进入重排器。
// 返回已就绪（可按序推进）的内部事件列表。
func (h *Handler) Accept(r *http.Request) ([]model.TaskEvent, error) {
	ev, body, err := h.ParseAndVerify(r)
	if err != nil {
		return nil, err
	}
	if err := validateEvent(ev); err != nil {
		h.unproc = append(h.unproc, UnprocessableEvent{Reason: err.Error(), Raw: body, Event: ev})
		h.record("unprocessable", ev.EventID, err.Error())
		return nil, err
	}
	seen, err := h.dedup.Seen(context.Background(), ev.EventID)
	if err != nil {
		return nil, &WebhookError{Code: ErrorCodeBody, Message: "去重仓储失败: " + err.Error()}
	}
	if seen {
		h.record("duplicate", ev.EventID, "事件 ID 重复投递")
		return nil, &WebhookError{Code: ErrorCodeDuplicate, Message: "事件 ID 已处理过"}
	}
	return h.orderer.Add(ev), nil
}

// ServeHTTP 把接收结果映射成 HTTP 状态。
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, err := h.Accept(r)
	switch CodeOf(err) {
	case "":
		w.WriteHeader(http.StatusAccepted)
	case ErrorCodeDisabled:
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
	case ErrorCodeSignature, ErrorCodeReplay:
		http.Error(w, err.Error(), http.StatusUnauthorized)
	case ErrorCodeDuplicate:
		w.WriteHeader(http.StatusAccepted) // 重复投递幂等成功，不再推进。
	case ErrorCodeUnprocessable:
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
	default:
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}

func (h *Handler) record(kind, eventID, detail string) {
	_ = h.security.Record(context.Background(), SecurityEvent{
		Type: kind, EventID: eventID, Detail: detail, OccurredAt: h.now().UTC(),
	})
}
