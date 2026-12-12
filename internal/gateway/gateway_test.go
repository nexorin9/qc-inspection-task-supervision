package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"qc-inspection-task-supervision/internal/model"
)

// chatServer 是一个 OpenAI-compatible httptest 替身，仅用于测试。
func chatServer(t *testing.T, respond func(attempt int, req ChatRequest) (int, string)) *httptest.Server {
	t.Helper()
	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(atomic.AddInt32(&attempts, 1))
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("路径错误：%s", r.URL.Path)
		}
		var req ChatRequest
		json.NewDecoder(r.Body).Decode(&req)
		code, content := respond(n, req)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		if code >= 200 && code < 300 {
			payload, _ := json.Marshal(map[string]any{
				"choices": []any{map[string]any{"message": map[string]any{"content": content}}},
			})
			w.Write(payload)
		} else {
			w.Write([]byte(`{"error":"` + content + `"}`))
		}
	}))
	return srv
}

func testClient(base string) *Client {
	c := New(Config{
		BaseURL: base, Model: "test-model", APIKey: "k",
		Timeout: 2 * time.Second, ConnectTimeout: time.Second, MaxRetries: 2,
	})
	c.sleep = func(time.Duration) {}
	c.baseBackoff = time.Millisecond
	return c
}

func summarizeInput() SummarizeInput {
	return SummarizeInput{
		BatchNo: "B1", TaskID: "T1", Revision: 1,
		Findings: []model.Finding{
			{DefectType: "记录不全", Quote: "记录缺签名", ClauseRef: "6.2"},
			{DefectType: "记录缺失签字", Quote: "未见责任人签字", ClauseRef: "6.2"},
			{DefectType: "登记不完整", Quote: "登记项留白", ClauseRef: "6.2"},
		},
	}
}

func goodSummary() string {
	return `{"items":[
      {"defect_type":"记录不全","quote":"记录缺签名","clause_ref":"6.2"},
      {"defect_type":"记录缺失签字","quote":"未见责任人签字","clause_ref":"6.2"},
      {"defect_type":"登记不完整","quote":"登记项留白","clause_ref":"6.2"}
    ]}`
}

func TestConfigFromEnv_MissingBaseOrModel(t *testing.T) {
	t.Setenv("OPENAI_BASE_URL", "")
	t.Setenv("OPENAI_MODEL", "")
	if _, err := ConfigFromEnv(); err == nil {
		t.Fatalf("缺配置应报错")
	} else if ge, ok := err.(*GatewayError); !ok || ge.Code != ErrorCodeConfig || !strings.Contains(err.Error(), "OPENAI_BASE_URL") {
		t.Fatalf("缺 base_url 应明确配置错误码，得到 %v", err)
	}
	t.Setenv("OPENAI_BASE_URL", "https://llm.example.org/v1")
	if _, err := ConfigFromEnv(); err == nil || !strings.Contains(err.Error(), "OPENAI_MODEL") {
		t.Fatalf("缺 model 应明确配置错误，得到 %v", err)
	}
	t.Setenv("OPENAI_MODEL", "m1")
	t.Setenv("OPENAI_TIMEOUT_SECONDS", "9")
	t.Setenv("OPENAI_MAX_RETRIES", "4")
	t.Setenv("OPENAI_CONNECT_TIMEOUT_SECONDS", "2")
	cfg, err := ConfigFromEnv()
	if err != nil || cfg.Timeout != 9*time.Second || cfg.MaxRetries != 4 || cfg.ConnectTimeout != 2*time.Second {
		t.Fatalf("配置读取失败：%+v %v", cfg, err)
	}
}

// 情形一：成功，且三措辞归并保留三条 quote。
func TestSummarizeFindings_SuccessKeepsThreeQuotes(t *testing.T) {
	var gotReq ChatRequest
	srv := chatServer(t, func(_ int, req ChatRequest) (int, string) {
		gotReq = req
		return 200, goodSummary()
	})
	defer srv.Close()
	c := testClient(srv.URL)
	res, err := c.SummarizeFindings(context.Background(), summarizeInput())
	if err != nil || !res.ShouldAdvance() || res.Conclusion == nil {
		t.Fatalf("成功应产出结论：%+v %v", res, err)
	}
	if len(res.Conclusion.Items) != 3 {
		t.Fatalf("三措辞应保留三条：%+v", res.Conclusion.Items)
	}
	quotes := map[string]bool{}
	for _, it := range res.Conclusion.Items {
		quotes[it.Quote] = true
	}
	for _, q := range []string{"记录缺签名", "未见责任人签字", "登记项留白"} {
		if !quotes[q] {
			t.Fatalf("原话 %q 未被保留：%+v", q, quotes)
		}
	}
	// 请求结构：messages / response_format.schema / max_tokens。
	if len(gotReq.Messages) != 2 || gotReq.ResponseFormat == nil ||
		gotReq.ResponseFormat.JSONSchema == nil || len(gotReq.ResponseFormat.JSONSchema.Schema) == 0 ||
		len(gotReq.Schema) == 0 || gotReq.MaxTokens == 0 {
		t.Fatalf("请求结构缺失：%+v", gotReq)
	}
	if gotReq.ResponseFormat.Type != "json_schema" {
		t.Fatalf("response_format.type 错误：%s", gotReq.ResponseFormat.Type)
	}
	// 审计元数据齐全。
	m := res.Meta
	if m.Model != "test-model" || m.BaseURLHost == "" || m.PromptHash == "" ||
		m.SchemaHash == "" || m.ResultStatus != StatusOK {
		t.Fatalf("ModelMeta 不完整：%+v", m)
	}
	traces := c.Traces()
	if len(traces) != 1 || traces[0].PromptHash != m.PromptHash || traces[0].SchemaHash != m.SchemaHash {
		t.Fatalf("TraceSink 未记录：%+v", traces)
	}
}

// 情形二：429 退避重试后成功。
func TestSummarizeFindings_429Retry(t *testing.T) {
	srv := chatServer(t, func(n int, _ ChatRequest) (int, string) {
		if n < 3 {
			return 429, "slow down"
		}
		return 200, goodSummary()
	})
	defer srv.Close()
	c := testClient(srv.URL)
	res, _ := c.SummarizeFindings(context.Background(), summarizeInput())
	if !res.ShouldAdvance() || res.Meta.RetryCount != 2 {
		t.Fatalf("429 应重试 2 次后成功：%+v", res)
	}
}

// 情形三：500 退避重试后成功。
func TestSummarizeFindings_500Retry(t *testing.T) {
	srv := chatServer(t, func(n int, _ ChatRequest) (int, string) {
		if n < 2 {
			return 500, "boom"
		}
		return 200, goodSummary()
	})
	defer srv.Close()
	c := testClient(srv.URL)
	res, _ := c.SummarizeFindings(context.Background(), summarizeInput())
	if !res.ShouldAdvance() || res.Meta.RetryCount != 1 {
		t.Fatalf("500 应重试 1 次后成功：%+v", res)
	}
}

// 情形四：总超时。
func TestSummarizeFindings_Timeout(t *testing.T) {
	srv := chatServer(t, func(_ int, _ ChatRequest) (int, string) {
		time.Sleep(120 * time.Millisecond)
		return 200, goodSummary()
	})
	defer srv.Close()
	c := testClient(srv.URL)
	c.cfg.Timeout = 30 * time.Millisecond
	c.httpClient.Timeout = 30 * time.Millisecond
	res, _ := c.SummarizeFindings(context.Background(), summarizeInput())
	if res.Conclusion != nil || res.ShouldAdvance() || res.Meta.ResultStatus != StatusTimeout {
		t.Fatalf("总超时应降级不产出结论：%+v", res)
	}
}

// 情形五：不可达（连接失败立即降级，不重试）。
func TestSummarizeFindings_Unreachable(t *testing.T) {
	srv := chatServer(t, func(_ int, _ ChatRequest) (int, string) { return 200, goodSummary() })
	url := srv.URL
	srv.Close() // 关闭后连接必然被拒绝
	c := testClient(url)
	start := time.Now()
	res, _ := c.SummarizeFindings(context.Background(), summarizeInput())
	if res.Conclusion != nil || res.Meta.ResultStatus != StatusUnreachable || res.Meta.RetryCount != 0 {
		t.Fatalf("不可达应立即降级：%+v", res)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("连接失败不应重试/长等待")
	}
}

// 情形六：schema 不合法，重试 1 次后降级 schema_error。
func TestSummarizeFindings_SchemaError(t *testing.T) {
	srv := chatServer(t, func(_ int, _ ChatRequest) (int, string) {
		return 200, `{"items":[{"quote":"记录缺签名"}]}` // 缺 defect_type/clause_ref
	})
	defer srv.Close()
	c := testClient(srv.URL)
	res, _ := c.SummarizeFindings(context.Background(), summarizeInput())
	if res.Conclusion != nil || res.Meta.ResultStatus != StatusSchemaError || res.Meta.RetryCount != 1 {
		t.Fatalf("schema 不合法应重试 1 次后降级：%+v", res)
	}
}

// 其余 4xx 不重试。
func TestSummarizeFindings_Other4xxNoRetry(t *testing.T) {
	srv := chatServer(t, func(_ int, _ ChatRequest) (int, string) { return 401, "unauthorized" })
	defer srv.Close()
	c := testClient(srv.URL)
	res, _ := c.SummarizeFindings(context.Background(), summarizeInput())
	if res.Meta.ResultStatus != StatusClientError || res.Meta.RetryCount != 0 {
		t.Fatalf("401 不应重试：%+v", res)
	}
}

// 双端点可替换：换 base_url 后请求打到第二个端点。
func TestDualEndpointReplaceable(t *testing.T) {
	one := chatServer(t, func(_ int, _ ChatRequest) (int, string) { return 200, goodSummary() })
	defer one.Close()
	two := chatServer(t, func(_ int, _ ChatRequest) (int, string) {
		return 200, `{"items":[{"defect_type":"X","quote":"记录缺签名","clause_ref":"6.2"}]}`
	})
	defer two.Close()

	c := testClient(one.URL)
	first, _ := c.SummarizeFindings(context.Background(), summarizeInput())
	if len(first.Conclusion.Items) != 3 {
		t.Fatalf("端点一应返回三条")
	}
	c.SetBaseURL(two.URL)
	second, _ := c.SummarizeFindings(context.Background(), summarizeInput())
	if len(second.Conclusion.Items) != 1 || second.Meta.BaseURLHost != baseURLHost(two.URL) {
		t.Fatalf("端点二未生效：%+v", second)
	}
}

// 三例结构化输出：证据充分 / 不足 / 类别不符且缺口具体。
func TestJudgeEvidenceSufficiency_StructuredOutputs(t *testing.T) {
	cases := []struct {
		name  string
		body  string
		check func(*testing.T, JudgeResult)
	}{
		{
			name: "充分",
			body: `{"sufficient":true,"category_matched":true,"gaps":[],"reason":"台账与签字齐全"}`,
			check: func(t *testing.T, r JudgeResult) {
				if !r.ShouldAdvance() || !r.Conclusion.Sufficient || !r.Conclusion.CategoryMatched {
					t.Fatalf("应判定充分：%+v", r)
				}
			},
		},
		{
			name: "不足",
			body: `{"sufficient":false,"category_matched":true,"gaps":["缺 2026-11-30 夜班台账","缺责任人签字原话"],"reason":"关键证据缺失"}`,
			check: func(t *testing.T, r JudgeResult) {
				if r.Conclusion.Sufficient || len(r.Conclusion.Gaps) != 2 ||
					!strings.Contains(r.Conclusion.Gaps[0], "夜班台账") {
					t.Fatalf("应给出具体缺口：%+v", r.Conclusion)
				}
			},
		},
		{
			name: "类别不符",
			body: `{"sufficient":true,"category_matched":false,"gaps":["期望类别为记录缺失，实际证据指向流程延误"],"reason":"类别不符"}`,
			check: func(t *testing.T, r JudgeResult) {
				if r.Conclusion.CategoryMatched || len(r.Conclusion.Gaps) == 0 ||
					!strings.Contains(r.Conclusion.Gaps[0], "流程延误") {
					t.Fatalf("类别不符应给具体缺口：%+v", r.Conclusion)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := chatServer(t, func(_ int, _ ChatRequest) (int, string) { return 200, tc.body })
			defer srv.Close()
			c := testClient(srv.URL)
			res, err := c.JudgeEvidenceSufficiency(context.Background(), EvidenceInput{
				BatchNo: "B1", TaskID: "T1", Revision: 1, CheckItemCode: "C1",
				DefectType: "记录缺失", ClauseText: "应完整记录", ExpectedCategory: "记录缺失",
				EvidenceRefs: []string{"ev/1"}, Quotes: []string{"未见签字"},
			})
			if err != nil {
				t.Fatal(err)
			}
			tc.check(t, res)
		})
	}
}

// 规则模式：未配置 base_url 时不产出结论、不推进状态、不写回；
// 恢复后可补跑，且同一调用键不重复产出。
func TestRuleModeNoConclusionAndBackfill(t *testing.T) {
	c := New(Config{Model: "test-model"}) // base_url 为空 → 规则模式
	if c.Enabled() {
		t.Fatalf("缺 base_url 应为规则模式")
	}
	res, _ := c.SummarizeFindings(context.Background(), summarizeInput())
	if res.Conclusion != nil || res.ShouldAdvance() || res.Meta.ResultStatus != StatusRuleMode {
		t.Fatalf("规则模式不得产出结论：%+v", res)
	}
	guard := &memoryGuard{}
	c.SetBackfillGuard(guard)

	srv := chatServer(t, func(_ int, _ ChatRequest) (int, string) { return 200, goodSummary() })
	defer srv.Close()
	c.SetBaseURL(srv.URL) // 恢复后可补跑
	first, _ := c.SummarizeFindings(context.Background(), summarizeInput())
	if !first.ShouldAdvance() {
		t.Fatalf("恢复后应可补跑：%+v", first)
	}
	second, _ := c.SummarizeFindings(context.Background(), summarizeInput())
	if second.Conclusion != nil || second.ShouldAdvance() || second.Meta.ResultStatus != StatusDuplicate {
		t.Fatalf("补跑不得重复产出：%+v", second)
	}
}

type timeoutError struct{}

func (timeoutError) Error() string   { return "dial tcp 10.0.0.1:443: i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

func TestClassifyTransport_ConnectVsTotalTimeout(t *testing.T) {
	if got := classifyTransport(timeoutError{}); got != StatusConnectTimeout {
		t.Fatalf("dial 超时应归类连接超时，得到 %s", got)
	}
	if got := classifyTransport(context.DeadlineExceeded); got != StatusTimeout {
		t.Fatalf("context 超时应归类总超时，得到 %s", got)
	}
	if got := classifyTransport(&net.OpError{Op: "dial", Err: fmt.Errorf("connection refused")}); got != StatusUnreachable {
		t.Fatalf("连接失败应归类不可达，得到 %s", got)
	}
}
