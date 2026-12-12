// Package gateway 是唯一的模型调用出口：单一 OpenAI-compatible 网关。
//
// 只使用 net/http，不引入任何厂商 SDK。配置全部来自环境变量；未配置
// base_url/model 时运行在规则模式——不产出结论、不推进状态、不写回。
package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"qc-inspection-task-supervision/internal/model"
)

// 结果状态常量，写入 ModelMeta.ResultStatus，供上层决定是否推进状态。
const (
	StatusOK             = "ok"
	StatusSchemaError    = "schema_error"
	StatusTimeout        = "timeout"
	StatusConnectTimeout = "connect_timeout"
	StatusUnreachable    = "unreachable"
	StatusClientError    = "client_error"
	StatusServerError    = "server_error"
	StatusRateLimited    = "rate_limited"
	StatusRuleMode       = "rule_mode"
	StatusDuplicate      = "duplicate"
	StatusConfigError    = "config_error"
)

// 稳定错误码。
const (
	ErrorCodeConfig = "GW_CONFIG_MISSING"
)

// GatewayError 是配置类错误。
type GatewayError struct {
	Code    string
	Message string
}

func (e *GatewayError) Error() string { return e.Code + ": " + e.Message }

// Config 全部由环境变量构造，无内置端点/密钥。
type Config struct {
	BaseURL        string
	APIKey         string
	Model          string
	Timeout        time.Duration
	ConnectTimeout time.Duration
	MaxRetries     int
}

// ConfigFromEnv 从环境读取配置。
// 缺 OPENAI_BASE_URL 或 OPENAI_MODEL 返回明确的配置错误码（进入规则模式）。
func ConfigFromEnv() (Config, error) {
	base := strings.TrimSpace(os.Getenv("OPENAI_BASE_URL"))
	modelName := strings.TrimSpace(os.Getenv("OPENAI_MODEL"))
	cfg := Config{
		BaseURL:        base,
		APIKey:         strings.TrimSpace(os.Getenv("OPENAI_API_KEY")),
		Model:          modelName,
		Timeout:        30 * time.Second,
		ConnectTimeout: 5 * time.Second,
		MaxRetries:     2,
	}
	if cfg.BaseURL == "" {
		return cfg, &GatewayError{Code: ErrorCodeConfig, Message: "缺少配置 OPENAI_BASE_URL，运行在规则模式"}
	}
	if cfg.Model == "" {
		return cfg, &GatewayError{Code: ErrorCodeConfig, Message: "缺少配置 OPENAI_MODEL，运行在规则模式"}
	}
	if _, err := url.Parse(cfg.BaseURL); err != nil {
		return cfg, &GatewayError{Code: ErrorCodeConfig, Message: "OPENAI_BASE_URL 不是合法 URL"}
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	if v := strings.TrimSpace(os.Getenv("OPENAI_TIMEOUT_SECONDS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.Timeout = time.Duration(n) * time.Second
		}
	}
	if v := strings.TrimSpace(os.Getenv("OPENAI_CONNECT_TIMEOUT_SECONDS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.ConnectTimeout = time.Duration(n) * time.Second
		}
	}
	if v := strings.TrimSpace(os.Getenv("OPENAI_MAX_RETRIES")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			cfg.MaxRetries = n
		}
	}
	return cfg, nil
}

// TraceSink 由总集成注入，记录每次模型调用的审计元数据（不含凭据与完整请求体）。
type TraceSink interface {
	Record(ctx context.Context, meta model.ModelMeta) error
}

// BackfillGuard 由总集成注入，保证「恢复后补跑」不重复产出结论。
// Seen 返回 true 表示同一键已有结论，网关将直接返回 StatusDuplicate 且不产出结论。
type BackfillGuard interface {
	Seen(ctx context.Context, key string) (bool, error)
	Mark(ctx context.Context, key string) error
}

type memoryTrace struct{ metas []model.ModelMeta }

func (s *memoryTrace) Record(_ context.Context, m model.ModelMeta) error {
	s.metas = append(s.metas, m)
	return nil
}
func (s *memoryTrace) Metas() []model.ModelMeta { return append([]model.ModelMeta(nil), s.metas...) }

type memoryGuard struct{ seen map[string]bool }

func (g *memoryGuard) Seen(_ context.Context, k string) (bool, error) { return g.seen[k], nil }
func (g *memoryGuard) Mark(_ context.Context, k string) error {
	if g.seen == nil {
		g.seen = map[string]bool{}
	}
	g.seen[k] = true
	return nil
}

// Client 是单一模型网关。
type Client struct {
	cfg         Config
	httpClient  *http.Client
	trace       TraceSink
	guard       BackfillGuard
	memoryTrace *memoryTrace

	sleep       func(time.Duration)
	baseBackoff time.Duration
}

// New 构造网关。未配置 base_url/model 时进入规则模式（Enabled=false），
// 调用方法返回 StatusRuleMode 的结论空缺，不抛异常、不写回。
func New(cfg Config) *Client {
	dialer := &net.Dialer{Timeout: cfg.ConnectTimeout}
	transport := &http.Transport{DialContext: dialer.DialContext}
	hc := &http.Client{Transport: transport, Timeout: cfg.Timeout}
	c := &Client{
		cfg:         cfg,
		httpClient:  hc,
		trace:       &memoryTrace{},
		memoryTrace: &memoryTrace{},
		sleep:       time.Sleep,
		baseBackoff: 100 * time.Millisecond,
	}
	c.trace = c.memoryTrace
	return c
}

// NewFromEnv 从环境构造网关。
func NewFromEnv() (*Client, error) {
	cfg, err := ConfigFromEnv()
	if err != nil {
		return nil, err
	}
	return New(cfg), nil
}

// Enabled 判断是否具备模型调用条件（否则为规则模式）。
func (c *Client) Enabled() bool {
	return strings.TrimSpace(c.cfg.BaseURL) != "" && strings.TrimSpace(c.cfg.Model) != ""
}

// SetBaseURL 替换端点（双端点可替换；生产一般不需要）。
func (c *Client) SetBaseURL(u string) { c.cfg.BaseURL = strings.TrimRight(u, "/") }

// SetTraceSink 注入审计元数据仓储。
func (c *Client) SetTraceSink(t TraceSink) { c.trace = t }

// SetBackfillGuard 注入补跑去重仓储。
func (c *Client) SetBackfillGuard(g BackfillGuard) { c.guard = g }

// SetHTTPClient 注入自定义 HTTP 客户端（测试双端点/故障模拟）。
func (c *Client) SetHTTPClient(h *http.Client) { c.httpClient = h }

// CallKey 是单次模型调用的幂等键：同一批次同一任务同一修订版本只产出一次结论。
func CallKey(batch, task string, revision int) string {
	return model.IdempotencyKey(batch, task, revision)
}

// Message 是 OpenAI-compatible 消息结构。
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// JSONSchemaSpec 随响应格式一起下发的结构化输出约束。
type JSONSchemaSpec struct {
	Name   string          `json:"name"`
	Strict bool            `json:"strict,omitempty"`
	Schema json.RawMessage `json:"schema"`
}

// ResponseFormat 是 response_format 字段。
type ResponseFormat struct {
	Type       string          `json:"type"`
	JSONSchema *JSONSchemaSpec `json:"json_schema,omitempty"`
}

// ChatRequest 是出站请求体：messages / response_format / schema / max_tokens。
type ChatRequest struct {
	Model          string          `json:"model"`
	Messages       []Message       `json:"messages"`
	ResponseFormat *ResponseFormat `json:"response_format,omitempty"`
	Schema         json.RawMessage `json:"schema,omitempty"`
	MaxTokens      int             `json:"max_tokens,omitempty"`
}

type chatResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
		Text string `json:"text"`
	} `json:"choices"`
}

// callOutcome 是一次模型调用的原始结果。
type callOutcome struct {
	Content string
	Status  string
	Meta    model.ModelMeta
}

// call 执行一次模型调用：构造请求、按 429/5xx 退避重试、结构化校验失败重试一次、
// 连接类失败立即降级。每次调用都记录完整的 ModelMeta。
func (c *Client) call(ctx context.Context, system, user string, schema json.RawMessage, maxTokens int, key string) callOutcome {
	started := time.Now()
	host := baseURLHost(c.cfg.BaseURL)
	meta := model.ModelMeta{
		Model: c.cfg.Model, BaseURLHost: host,
		PromptHash: hashString(system + "\n" + user),
		SchemaHash: hashString(string(schema)),
	}
	finish := func(status string, retries int) callOutcome {
		meta.LatencyMS = time.Since(started).Milliseconds()
		meta.RetryCount = retries
		meta.ResultStatus = status
		_ = c.trace.Record(ctx, meta)
		return callOutcome{Status: status, Meta: meta}
	}

	if !c.Enabled() {
		return finish(StatusRuleMode, 0)
	}
	if c.guard != nil {
		seen, err := c.guard.Seen(ctx, key)
		if err != nil {
			return finish(StatusConfigError, 0)
		}
		if seen {
			return finish(StatusDuplicate, 0)
		}
	}

	reqBody := ChatRequest{
		Model: c.cfg.Model,
		Messages: []Message{
			{Role: "system", Content: system},
			{Role: "user", Content: user},
		},
		ResponseFormat: &ResponseFormat{
			Type:       "json_schema",
			JSONSchema: &JSONSchemaSpec{Name: "finding_result", Strict: true, Schema: schema},
		},
		Schema:    schema,
		MaxTokens: maxTokens,
	}
	body, err := json.Marshal(reqBody)
	if err != nil {
		return finish(StatusConfigError, 0)
	}

	retries := 0
	// schemaBad 表示上一次响应结构不合法；结构错误只允许重试 1 次。
	schemaRetried := false
	for {
		if ctx.Err() != nil {
			return finish(StatusTimeout, retries)
		}
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost,
			strings.TrimRight(c.cfg.BaseURL, "/")+"/v1/chat/completions", bytes.NewReader(body))
		if err != nil {
			return finish(StatusConfigError, retries)
		}
		httpReq.Header.Set("Content-Type", "application/json")
		if c.cfg.APIKey != "" {
			httpReq.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
		}

		resp, err := c.httpClient.Do(httpReq)
		if err != nil {
			return finish(classifyTransport(err), retries)
		}
		respBody, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil {
			return finish(StatusUnreachable, retries)
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			content := extractContent(respBody)
			if content == "" {
				if !schemaRetried {
					schemaRetried = true
					retries++
					c.sleep(c.backoff(retries - 1))
					continue
				}
				return finish(StatusSchemaError, retries)
			}
			var obj any
			if json.Unmarshal([]byte(content), &obj) != nil || !ValidateSchema(obj, schema) {
				if !schemaRetried {
					schemaRetried = true
					retries++
					c.sleep(c.backoff(retries - 1))
					continue
				}
				return finish(StatusSchemaError, retries)
			}
			if c.guard != nil {
				_ = c.guard.Mark(ctx, key)
			}
			out := finish(StatusOK, retries)
			out.Content = content
			return out
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			if retries < c.cfg.MaxRetries {
				retries++
				c.sleep(c.backoff(retries - 1))
				continue
			}
			status := StatusServerError
			if resp.StatusCode == http.StatusTooManyRequests {
				status = StatusRateLimited
			}
			return finish(status, retries)
		}
		// 其余 4xx 不重试。
		return finish(StatusClientError, retries)
	}
}

func (c *Client) backoff(attempt int) time.Duration {
	b := c.baseBackoff
	for i := 0; i < attempt; i++ {
		b *= 2
	}
	return b
}

func extractContent(body []byte) string {
	var cr chatResponse
	if json.Unmarshal(body, &cr) != nil || len(cr.Choices) == 0 {
		return ""
	}
	if s := strings.TrimSpace(cr.Choices[0].Message.Content); s != "" {
		return s
	}
	return strings.TrimSpace(cr.Choices[0].Text)
}

// classifyTransport 区分「连接超时」「总超时」「连接失败」。
func classifyTransport(err error) string {
	msg := strings.ToLower(err.Error())
	if errors.Is(err, context.DeadlineExceeded) ||
		strings.Contains(msg, "client.timeout exceeded") ||
		strings.Contains(msg, "context deadline exceeded") {
		return StatusTimeout
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		// DialContext 的超时属于连接超时，区别于整体请求超时。
		if strings.Contains(msg, "dial") || strings.Contains(msg, "connect") {
			return StatusConnectTimeout
		}
		return StatusTimeout
	}
	if strings.Contains(msg, "no such host") || strings.Contains(msg, "connection refused") ||
		strings.Contains(msg, "network is unreachable") || strings.Contains(msg, "connect:") ||
		strings.Contains(msg, "dial") {
		return StatusUnreachable
	}
	return StatusUnreachable
}

func baseURLHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	return u.Host
}

func hashString(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// Traces 返回内存中记录的调用元数据（未注入外部 TraceSink 时可用）。
func (c *Client) Traces() []model.ModelMeta { return c.memoryTrace.Metas() }

// String 便于调试，不输出密钥。
func (c *Client) String() string {
	return fmt.Sprintf("gateway{model=%s, host=%s, enabled=%t}", c.cfg.Model, baseURLHost(c.cfg.BaseURL), c.Enabled())
}
