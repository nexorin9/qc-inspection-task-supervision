package qcsystem

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"qc-inspection-task-supervision/internal/model"
)

// Config 是出站客户端配置，全部由环境变量构造，不提供任何默认端点。
type Config struct {
	BaseURL    string
	Token      string
	Timeout    time.Duration
	MaxRetries int
}

// ConfigFromEnv 从环境读取配置。base_url 与 token 缺失都返回稳定的配置错误码。
// 产品代码不内置任何默认端点，未配置时直接报配置错误。
func ConfigFromEnv() (Config, error) {
	base := strings.TrimSpace(os.Getenv("QC_SYSTEM_BASE_URL"))
	token := strings.TrimSpace(os.Getenv("QC_SYSTEM_TOKEN"))
	if base == "" {
		return Config{}, &ClientError{Code: ErrorCodeConfig, Message: "缺少配置 QC_SYSTEM_BASE_URL"}
	}
	if token == "" {
		return Config{}, &ClientError{Code: ErrorCodeConfig, Message: "缺少配置 QC_SYSTEM_TOKEN"}
	}
	if _, err := url.Parse(base); err != nil {
		return Config{}, &ClientError{Code: ErrorCodeConfig, Message: "QC_SYSTEM_BASE_URL 不是合法 URL", Detail: err.Error()}
	}
	cfg := Config{
		BaseURL:    strings.TrimRight(base, "/"),
		Token:      token,
		Timeout:    10 * time.Second,
		MaxRetries: 3,
	}
	if v := strings.TrimSpace(os.Getenv("QC_SYSTEM_TIMEOUT_SECONDS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.Timeout = time.Duration(n) * time.Second
		}
	}
	if v := strings.TrimSpace(os.Getenv("QC_SYSTEM_MAX_RETRIES")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			cfg.MaxRetries = n
		}
	}
	return cfg, nil
}

// ReceiptSink 由总集成注入，把写回回执与幂等键绑定落库。
// 这里只声明接口，由总集成接到实际仓储，避免循环依赖。
type ReceiptSink interface {
	// SaveReceipt 保存回执；同一幂等键重复保存必须幂等。
	SaveReceipt(ctx context.Context, receipt model.Receipt) error
	// ReceiptByIdempotencyKey 按幂等键查既有回执，用于重放直接返回原回执。
	ReceiptByIdempotencyKey(ctx context.Context, key string) (*model.Receipt, bool)
}

// TaskSink 由总集成注入，承载从对端拉到的定义。
// 只提供 Upsert（增量/覆盖同批次任务），没有 Clear 语义——
// 因此离线态对本地数据天然是「不清空、不改动」。
type TaskSink interface {
	UpsertBatchTasks(ctx context.Context, tasks []model.InspectionTask) error
}

// Client 是院内质控系统出站客户端。
type Client struct {
	cfg Config

	httpClient *http.Client
	// sleep 可注入以让退避在测试里瞬时完成；生产为 time.Sleep。
	sleep func(time.Duration)
	// baseBackoff 是指数退避基数。
	baseBackoff time.Duration

	receiptSink ReceiptSink
	taskSink    TaskSink
}

// New 用配置构造客户端。
func New(cfg Config) (*Client, error) {
	if strings.TrimSpace(cfg.BaseURL) == "" {
		return nil, &ClientError{Code: ErrorCodeConfig, Message: "缺少配置 BaseURL"}
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 10 * time.Second
	}
	if cfg.MaxRetries < 0 {
		cfg.MaxRetries = 0
	}
	return &Client{
		cfg:         cfg,
		httpClient:  &http.Client{Timeout: cfg.Timeout},
		sleep:       time.Sleep,
		baseBackoff: 100 * time.Millisecond,
	}, nil
}

// NewFromEnv 从环境构造客户端。
func NewFromEnv() (*Client, error) {
	cfg, err := ConfigFromEnv()
	if err != nil {
		return nil, err
	}
	return New(cfg)
}

// SetReceiptSink 注入回执仓储。
func (c *Client) SetReceiptSink(s ReceiptSink) { c.receiptSink = s }

// SetTaskSink 注入任务定义仓储。
func (c *Client) SetTaskSink(s TaskSink) { c.taskSink = s }

// SetHTTPClient 供测试注入自定义 Transport（生产无需调用）。
func (c *Client) SetHTTPClient(h *http.Client) { c.httpClient = h }

// request 执行一次带鉴权与幂等头的请求，并对可重试错误做指数退避。
// 返回原始响应体；调用方负责按端点语义解析 404/401 等。
func (c *Client) request(ctx context.Context, method, path string, query url.Values, body []byte, idempotencyKey string) ([]byte, int, error) {
	u := strings.TrimRight(c.cfg.BaseURL, "/") + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}

	var lastErr *ClientError
	for attempt := 0; attempt <= c.cfg.MaxRetries; attempt++ {
		var reader io.Reader
		if body != nil {
			reader = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, u, reader)
		if err != nil {
			return nil, 0, &ClientError{Code: ErrorCodeConfig, Message: "构造请求失败", Detail: err.Error()}
		}
		req.Header.Set("Authorization", "Bearer "+c.cfg.Token)
		req.Header.Set("Accept", "application/json")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if idempotencyKey != "" {
			req.Header.Set("Idempotency-Key", idempotencyKey)
		}

		resp, err := c.httpClient.Do(req)
		if err != nil {
			lastErr = classifyTransportError(err)
			if !lastErr.Retryable || attempt == c.cfg.MaxRetries {
				return nil, 0, lastErr
			}
			c.sleep(backoff(c.baseBackoff, attempt))
			continue
		}

		status := resp.StatusCode
		respBody, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil {
			lastErr = &ClientError{Code: ErrorCodeBadResponse, Message: "读取对端响应失败", Detail: readErr.Error()}
			if !lastErr.Retryable || attempt == c.cfg.MaxRetries {
				return nil, status, lastErr
			}
			c.sleep(backoff(c.baseBackoff, attempt))
			continue
		}

		if status >= 200 && status < 300 {
			return respBody, status, nil
		}

		lastErr = classifyStatus(status, respBody)
		if !lastErr.Retryable || attempt == c.cfg.MaxRetries {
			return respBody, status, lastErr
		}
		c.sleep(backoff(c.baseBackoff, attempt))
	}
	if lastErr == nil {
		lastErr = &ClientError{Code: ErrorCodeUnreachable, Message: "无法连接院内质控系统"}
	}
	return nil, 0, lastErr
}

func backoff(base time.Duration, attempt int) time.Duration {
	b := base
	for i := 0; i < attempt; i++ {
		b *= 2
	}
	return b
}

func classifyTransportError(err error) *ClientError {
	msg := err.Error()
	if ctxDeadlineExceeded(err) || strings.Contains(msg, "timeout") || strings.Contains(msg, "deadline exceeded") {
		return &ClientError{Code: ErrorCodeTimeout, Message: "请求院内质控系统超时", Detail: msg, Retryable: true}
	}
	return &ClientError{Code: ErrorCodeUnreachable, Message: "无法连接院内质控系统", Detail: msg, Retryable: true}
}

func ctxDeadlineExceeded(err error) bool {
	return err == context.DeadlineExceeded
}

// classifyStatus 把 HTTP 状态映射到稳定错误码。
// 除 404 外的 4xx 不重试；429 与 5xx 可重试。
func classifyStatus(status int, body []byte) *ClientError {
	detail := strings.TrimSpace(string(body))
	switch {
	case status == http.StatusUnauthorized:
		return &ClientError{Code: ErrorCodeUnauthorized, Message: "凭证无效或无写权限，仅可读取本地缓存", Detail: detail, ReadOnly: true}
	case status == http.StatusForbidden:
		return &ClientError{Code: ErrorCodeUnauthorized, Message: "凭证无访问权限，仅可读取本地缓存", Detail: detail, ReadOnly: true}
	case status == http.StatusNotFound:
		// 具体「批次不存在」语义由 GET 端点改写，这里先给通用 404。
		return &ClientError{Code: ErrorCodeNotFound, Message: "对端资源不存在", Detail: detail}
	case status == http.StatusTooManyRequests:
		return &ClientError{Code: ErrorCodeRateLimited, Message: "对端限流", Detail: detail, Retryable: true}
	case status >= 500:
		return &ClientError{Code: ErrorCodeServer, Message: "院内质控系统服务错误", Detail: detail, Retryable: true}
	default:
		return &ClientError{Code: ErrorCodeBadResponse, Message: fmt.Sprintf("对端返回异常状态码 %d", status), Detail: detail}
	}
}

// PaginationMode 是分页方式。
type PaginationMode string

const (
	PaginationAuto   PaginationMode = "auto"
	PaginationPage   PaginationMode = "page"
	PaginationCursor PaginationMode = "cursor"
)

// LoadTasks 按 batch_no 拉取检查单定义。
// mode 决定分页方式：page 用页码、cursor 用游标、auto 先按页码取第一页再根据
// 响应是否带 next_cursor 自动切换。成功后才 Upsert 到本地仓储，离线/超时
// 直接返回错误且绝不触碰本地仓储（不清空、不覆盖）。
func (c *Client) LoadTasks(ctx context.Context, batch string, mode PaginationMode, pageSize int) ([]model.InspectionTask, error) {
	if strings.TrimSpace(batch) == "" {
		return nil, &ClientError{Code: ErrorCodeValidation, Message: "batch_no 不能为空"}
	}
	if pageSize <= 0 {
		pageSize = 100
	}
	switch mode {
	case PaginationPage:
		return c.loadTasksByPage(ctx, batch, pageSize)
	case PaginationCursor:
		return c.loadTasksByCursor(ctx, batch, pageSize)
	case PaginationAuto, "":
		return c.loadTasksAuto(ctx, batch, pageSize)
	default:
		return nil, &ClientError{Code: ErrorCodeValidation, Message: "未知分页方式：" + string(mode)}
	}
}

func (c *Client) fetchPage(ctx context.Context, query url.Values, pageSize int) (taskPage, error) {
	body, _, err := c.request(ctx, http.MethodGet, "/api/v1/inspection-tasks", query, nil, "")
	if err != nil {
		if ce, ok := err.(*ClientError); ok && ce.Code == ErrorCodeNotFound {
			// GET 批次端点的 404 有专门语义与文案。
			return taskPage{}, &ClientError{
				Code:    ErrorCodeBatchNotFound,
				Message: "该批次在本系统不存在",
				Detail:  query.Get("batch_no"),
			}
		}
		return taskPage{}, err
	}
	return parseTaskPage(body, pageSize)
}

func (c *Client) loadTasksByPage(ctx context.Context, batch string, pageSize int) ([]model.InspectionTask, error) {
	var all []model.InspectionTask
	for page := 1; ; page++ {
		q := url.Values{}
		q.Set("batch_no", batch)
		q.Set("page", strconv.Itoa(page))
		q.Set("page_size", strconv.Itoa(pageSize))
		p, err := c.fetchPage(ctx, q, pageSize)
		if err != nil {
			return nil, err
		}
		all = append(all, p.Tasks...)
		if !p.HasMore || len(p.Tasks) == 0 {
			break
		}
	}
	return c.upsert(ctx, all)
}

func (c *Client) loadTasksByCursor(ctx context.Context, batch string, pageSize int) ([]model.InspectionTask, error) {
	var all []model.InspectionTask
	cursor := ""
	for {
		q := url.Values{}
		q.Set("batch_no", batch)
		q.Set("limit", strconv.Itoa(pageSize))
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		p, err := c.fetchPage(ctx, q, pageSize)
		if err != nil {
			return nil, err
		}
		all = append(all, p.Tasks...)
		if p.NextCursor == "" || len(p.Tasks) == 0 {
			break
		}
		if p.NextCursor == cursor {
			// 游标不再前进，避免死循环。
			break
		}
		cursor = p.NextCursor
	}
	return c.upsert(ctx, all)
}

func (c *Client) loadTasksAuto(ctx context.Context, batch string, pageSize int) ([]model.InspectionTask, error) {
	q := url.Values{}
	q.Set("batch_no", batch)
	q.Set("page", "1")
	q.Set("page_size", strconv.Itoa(pageSize))
	first, err := c.fetchPage(ctx, q, pageSize)
	if err != nil {
		return nil, err
	}
	all := append([]model.InspectionTask(nil), first.Tasks...)
	if first.NextCursor != "" {
		cursor := first.NextCursor
		for cursor != "" {
			cq := url.Values{}
			cq.Set("batch_no", batch)
			cq.Set("limit", strconv.Itoa(pageSize))
			cq.Set("cursor", cursor)
			p, err := c.fetchPage(ctx, cq, pageSize)
			if err != nil {
				return nil, err
			}
			all = append(all, p.Tasks...)
			if p.NextCursor == "" || p.NextCursor == cursor || len(p.Tasks) == 0 {
				break
			}
			cursor = p.NextCursor
		}
	} else {
		for page := 2; first.HasMore; page++ {
			pq := url.Values{}
			pq.Set("batch_no", batch)
			pq.Set("page", strconv.Itoa(page))
			pq.Set("page_size", strconv.Itoa(pageSize))
			p, err := c.fetchPage(ctx, pq, pageSize)
			if err != nil {
				return nil, err
			}
			all = append(all, p.Tasks...)
			if !p.HasMore || len(p.Tasks) == 0 {
				break
			}
		}
	}
	return c.upsert(ctx, all)
}

func (c *Client) upsert(ctx context.Context, tasks []model.InspectionTask) ([]model.InspectionTask, error) {
	if c.taskSink != nil {
		if err := c.taskSink.UpsertBatchTasks(ctx, tasks); err != nil {
			return nil, &ClientError{Code: ErrorCodeSink, Message: "任务定义写回本地仓储失败", Detail: err.Error()}
		}
	}
	return tasks, nil
}

// WriteResults 写回检查结论。先按幂等键查既有回执，命中则直接返回（重放安全）；
// 否则做严格的逐字段白名单校验，再 POST。成功后把回执号与幂等键绑定写入仓储。
func (c *Client) WriteResults(ctx context.Context, batch, taskID string, revision int, findings []model.Finding) (*model.Receipt, error) {
	if strings.TrimSpace(batch) == "" || strings.TrimSpace(taskID) == "" {
		return nil, &ClientError{Code: ErrorCodeValidation, Message: "batch 与 task_id 不能为空"}
	}
	idem := model.IdempotencyKey(batch, taskID, revision)
	if c.receiptSink != nil {
		if existing, ok := c.receiptSink.ReceiptByIdempotencyKey(ctx, idem); ok {
			return existing, nil
		}
	}
	if err := validateFindings(findings); err != nil {
		return nil, err
	}
	req := resultRequest{
		BatchNo:  batch,
		TaskID:   taskID,
		Revision: revision,
		IdemKey:  idem,
		Findings: make([]resultFindingWire, 0, len(findings)),
	}
	for _, f := range findings {
		req.Findings = append(req.Findings, toFindingWire(f))
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, &ClientError{Code: ErrorCodeValidation, Message: "序列化请求体失败", Detail: err.Error()}
	}
	respBody, _, err := c.request(ctx, http.MethodPost, "/api/v1/inspection-results", nil, body, idem)
	if err != nil {
		return nil, err
	}
	receiptID := parseReceiptID(respBody, idem)
	receipt := &model.Receipt{
		ReceiptID:      receiptID,
		IdempotencyKey: idem,
		BatchNo:        batch,
		TaskID:         taskID,
		Revision:       revision,
		AcceptedAt:     time.Now().UTC(),
	}
	if c.receiptSink != nil {
		if err := c.receiptSink.SaveReceipt(ctx, *receipt); err != nil {
			return nil, &ClientError{Code: ErrorCodeSink, Message: "回执写回本地仓储失败", Detail: err.Error()}
		}
	}
	return receipt, nil
}

// statusRequest 是 PATCH 状态的请求体，只包含允许的两个字段。
type statusRequest struct {
	Status         string `json:"status"`
	IdempotencyKey string `json:"idempotency_key"`
}

// UpdateStatus 写回检查单状态。
func (c *Client) UpdateStatus(ctx context.Context, batch, taskID string, revision int, status model.State) (*model.Receipt, error) {
	if strings.TrimSpace(taskID) == "" {
		return nil, &ClientError{Code: ErrorCodeValidation, Message: "task_id 不能为空"}
	}
	idem := model.IdempotencyKey(batch, taskID, revision)
	if c.receiptSink != nil {
		if existing, ok := c.receiptSink.ReceiptByIdempotencyKey(ctx, idem); ok {
			return existing, nil
		}
	}
	body, err := json.Marshal(statusRequest{Status: status.String(), IdempotencyKey: idem})
	if err != nil {
		return nil, &ClientError{Code: ErrorCodeValidation, Message: "序列化请求体失败", Detail: err.Error()}
	}
	path := "/api/v1/inspection-tasks/" + url.PathEscape(taskID) + "/status"
	respBody, _, err := c.request(ctx, http.MethodPatch, path, nil, body, idem)
	if err != nil {
		return nil, err
	}
	receiptID := parseReceiptID(respBody, idem)
	receipt := &model.Receipt{
		ReceiptID:      receiptID,
		IdempotencyKey: idem,
		BatchNo:        batch,
		TaskID:         taskID,
		Revision:       revision,
		AcceptedAt:     time.Now().UTC(),
	}
	if c.receiptSink != nil {
		if err := c.receiptSink.SaveReceipt(ctx, *receipt); err != nil {
			return nil, &ClientError{Code: ErrorCodeSink, Message: "回执写回本地仓储失败", Detail: err.Error()}
		}
	}
	return receipt, nil
}
