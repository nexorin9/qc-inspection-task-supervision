// Package sqldata 提供院内只读数据库视图的取数适配。
//
// 全程只读：执行入口只接受单条 SELECT/WITH 查询，写语句与多语句一律拦截。
// 连接参数全部来自环境变量，产品代码不提供任何默认 DSN（尤其不连本地库）。
package sqldata

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite" // 注册 "sqlite" 驱动，不引入任何厂商 SDK。
)

// 稳定错误码。
const (
	ErrorCodeConfig        = "SQL_CONFIG_MISSING"
	ErrorCodeWriteBlocked  = "SQL_WRITE_BLOCKED"
	ErrorCodeMultiStmt     = "SQL_MULTI_STATEMENT"
	ErrorCodePermission    = "SQL_PERMISSION_DENIED"
	ErrorCodeUnreachable   = "SQL_UNREACHABLE"
	ErrorCodeTimeout       = "SQL_TIMEOUT"
	ErrorCodeMissingColumn = "SQL_MISSING_COLUMN"
	ErrorCodeQuery         = "SQL_QUERY_ERROR"
)

// SqlError 是可判型的稳定错误。
type SqlError struct {
	Code      string
	Message   string
	Detail    string
	Missing   []string // 缺失的列名
	Available []string // 实际可用列名
}

func (e *SqlError) Error() string {
	if len(e.Missing) > 0 {
		return fmt.Sprintf("%s: %s（缺失列：%s；实际可用列：%s）", e.Code, e.Message,
			strings.Join(e.Missing, "、"), strings.Join(e.Available, "、"))
	}
	if e.Detail == "" {
		return e.Code + ": " + e.Message
	}
	return fmt.Sprintf("%s: %s（%s）", e.Code, e.Message, e.Detail)
}

func CodeOf(err error) string {
	if err == nil {
		return ""
	}
	var se *SqlError
	if errors.As(err, &se) {
		return se.Code
	}
	return ErrorCodeQuery
}

// Config 是连接配置，全部由环境变量构造。
type Config struct {
	Driver       string
	DSN          string
	QueryTimeout time.Duration
}

// ConfigFromEnv 从环境读取配置。DSN 必须显式给出（QC_SQL_DSN），
// 否则返回配置错误——产品默认绝不连接任何本地库。
func ConfigFromEnv() (Config, error) {
	dsn := strings.TrimSpace(os.Getenv("QC_SQL_DSN"))
	if dsn == "" {
		return Config{}, &SqlError{Code: ErrorCodeConfig, Message: "缺少配置 QC_SQL_DSN，只读数据库访问保持关闭"}
	}
	driver := strings.TrimSpace(os.Getenv("QC_SQL_DRIVER"))
	if driver == "" {
		driver = "sqlite"
	}
	cfg := Config{Driver: driver, DSN: dsn, QueryTimeout: 10 * time.Second}
	if v := strings.TrimSpace(os.Getenv("QC_SQL_QUERY_TIMEOUT_SECONDS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.QueryTimeout = time.Duration(n) * time.Second
		}
	}
	return cfg, nil
}

// Client 是只读 SQL 客户端。
type Client struct {
	cfg Config
	db  *sql.DB
}

// New 用配置构造客户端（sql.Open 惰性连接，不主动探测）。
func New(cfg Config) (*Client, error) {
	if strings.TrimSpace(cfg.DSN) == "" {
		return nil, &SqlError{Code: ErrorCodeConfig, Message: "缺少 DSN"}
	}
	if strings.TrimSpace(cfg.Driver) == "" {
		cfg.Driver = "sqlite"
	}
	if cfg.QueryTimeout <= 0 {
		cfg.QueryTimeout = 10 * time.Second
	}
	db, err := sql.Open(cfg.Driver, cfg.DSN)
	if err != nil {
		return nil, &SqlError{Code: ErrorCodeConfig, Message: "打开数据库失败", Detail: err.Error()}
	}
	return NewWithDB(cfg, db), nil
}

// NewFromEnv 从环境构造客户端。
func NewFromEnv() (*Client, error) {
	cfg, err := ConfigFromEnv()
	if err != nil {
		return nil, err
	}
	return New(cfg)
}

// NewWithDB 用注入的 *sql.DB 构造客户端（测试注入自定义 driver 时使用）。
func NewWithDB(cfg Config, db *sql.DB) *Client {
	if cfg.QueryTimeout <= 0 {
		cfg.QueryTimeout = 10 * time.Second
	}
	return &Client{cfg: cfg, db: db}
}

// Close 关闭连接池。
func (c *Client) Close() error { return c.db.Close() }

// Result 是一次只读查询的结构化结果。
type Result struct {
	Columns []string            `json:"columns"`
	Rows    []map[string]string `json:"rows"`
}

// QueryReadonly 执行单条只读查询。
// 1) 先做语句白名单校验（单条 SELECT/WITH，拦截写与多语句）；
// 2) 用带超时的 context 执行；
// 3) 检查必需列：列改名时明确报出缺失列名与实际可用列名；
// 4) 网络不通与无权限分别归类为不同稳定错误码。
func (c *Client) QueryReadonly(ctx context.Context, query string, expectedColumns []string) (*Result, error) {
	if err := ValidateReadOnlyQuery(query); err != nil {
		return nil, err
	}
	qctx, cancel := context.WithTimeout(ctx, c.cfg.QueryTimeout)
	defer cancel()

	rows, err := c.db.QueryContext(qctx, query)
	if err != nil {
		return nil, classifyDriverError(qctx, err)
	}
	defer rows.Close()

	cols, err := rows.Columns()
	if err != nil {
		return nil, &SqlError{Code: ErrorCodeQuery, Message: "读取列名失败", Detail: err.Error()}
	}
	if missing := missingColumns(cols, expectedColumns); len(missing) > 0 {
		return nil, &SqlError{
			Code: ErrorCodeMissingColumn, Message: "查询视图缺少必需列",
			Missing: missing, Available: cols,
		}
	}

	out := &Result{Columns: cols}
	values := make([]any, len(cols))
	dest := make([]any, len(cols))
	for i := range values {
		dest[i] = &values[i]
	}
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return nil, &SqlError{Code: ErrorCodeQuery, Message: "扫描结果行失败", Detail: err.Error()}
		}
		row := make(map[string]string, len(cols))
		for i, col := range cols {
			row[col] = formatValue(values[i])
		}
		out.Rows = append(out.Rows, row)
	}
	if err := rows.Err(); err != nil {
		return nil, classifyDriverError(qctx, err)
	}
	return out, nil
}

func formatValue(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case []byte:
		return string(x)
	case time.Time:
		return x.Format(time.RFC3339)
	default:
		return fmt.Sprint(x)
	}
}

func missingColumns(actual, expected []string) []string {
	set := make(map[string]bool, len(actual))
	for _, c := range actual {
		set[c] = true
	}
	var missing []string
	for _, c := range expected {
		if !set[c] {
			missing = append(missing, c)
		}
	}
	return missing
}

// classifyDriverError 把驱动错误归类：超时 / 无权限 / 网络不可达 / 其它查询错误。
func classifyDriverError(ctx context.Context, err error) error {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return &SqlError{Code: ErrorCodeTimeout, Message: "查询超时", Detail: err.Error()}
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "permission denied"), strings.Contains(msg, "access denied"),
		strings.Contains(msg, "not authorized"), strings.Contains(msg, "insufficient privilege"),
		strings.Contains(msg, "read-only"), strings.Contains(msg, "readonly"),
		strings.Contains(msg, "42501"), strings.Contains(msg, "authorization failed"):
		return &SqlError{Code: ErrorCodePermission, Message: "只读账号无访问权限", Detail: err.Error()}
	case strings.Contains(msg, "i/o timeout"), strings.Contains(msg, "deadline exceeded"),
		strings.Contains(msg, "context canceled"):
		return &SqlError{Code: ErrorCodeTimeout, Message: "查询超时", Detail: err.Error()}
	case strings.Contains(msg, "connect"), strings.Contains(msg, "dial"),
		strings.Contains(msg, "no such host"), strings.Contains(msg, "connection refused"),
		strings.Contains(msg, "connection reset"), strings.Contains(msg, "unreachable"):
		return &SqlError{Code: ErrorCodeUnreachable, Message: "无法连接院内只读数据库", Detail: err.Error()}
	default:
		return &SqlError{Code: ErrorCodeQuery, Message: "查询失败", Detail: err.Error()}
	}
}
