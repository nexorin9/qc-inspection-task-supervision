// Package qcsystem 实现对院内质控系统的真实 HTTP/JSON 出站读写客户端。
//
// 凭据与端点全部来自环境变量，产品代码不内置任何默认地址或令牌。
// 本包只定义「对接需要的仓储接口」，不依赖具体仓储实现，避免依赖环；
// 由总集成把接口接到实际仓储实现。
package qcsystem

import "fmt"

// 稳定错误码。UI 与审计按码分支，文案可以随时改，码不能变。
const (
	ErrorCodeConfig        = "QC_CONFIG_MISSING"  // 配置缺失（base_url/token）
	ErrorCodeBatchNotFound = "QC_BATCH_NOT_FOUND" // 批次在本系统不存在（404）
	ErrorCodeUnauthorized  = "QC_UNAUTHORIZED"    // 凭证无效或权限不足（401，只读）
	ErrorCodeNotFound      = "QC_NOT_FOUND"       // 其它 404（任务/资源不存在）
	ErrorCodeServer        = "QC_SERVER_ERROR"    // 对端 5xx
	ErrorCodeRateLimited   = "QC_RATE_LIMITED"    // 对端 429
	ErrorCodeTimeout       = "QC_TIMEOUT"         // 请求超时（含总超时）
	ErrorCodeUnreachable   = "QC_UNREACHABLE"     // 连接失败/不可达
	ErrorCodeValidation    = "QC_VALIDATION"      // 出站请求体白名单校验失败
	ErrorCodeBadResponse   = "QC_BAD_RESPONSE"    // 对端响应体不合法
	ErrorCodeSink          = "QC_SINK_ERROR"      // 仓储接口写回失败
)

// ClientError 是可判型的稳定错误。Code 用于分支，Message 用于展示，
// Retryable 表示该错误是否值得指数退避重试，ReadOnly 表示本次调用后
// 客户端应只读取本地缓存、不得再写回。
type ClientError struct {
	Code      string
	Message   string
	Detail    string
	Retryable bool
	ReadOnly  bool
}

func (e *ClientError) Error() string {
	if e.Detail == "" {
		return e.Code + ": " + e.Message
	}
	return fmt.Sprintf("%s: %s（%s）", e.Code, e.Message, e.Detail)
}

// CodeOf 从任意错误里取出稳定错误码；非 ClientError 归类为不可达。
func CodeOf(err error) string {
	if err == nil {
		return ""
	}
	if ce, ok := err.(*ClientError); ok {
		return ce.Code
	}
	return ErrorCodeUnreachable
}

// IsReadOnly 判断一次失败是否应让上层进入只读（本地缓存）模式。
func IsReadOnly(err error) bool {
	ce, ok := err.(*ClientError)
	return ok && ce.ReadOnly
}
