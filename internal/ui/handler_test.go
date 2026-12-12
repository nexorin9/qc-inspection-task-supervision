package ui

import (
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	assets "qc-inspection-task-supervision"
)

// 裸色值：与 cf_ui_ref.py 的体检口径一致（#RRGGBB / #RGB）。
var bareHexRe = regexp.MustCompile(`#[0-9a-fA-F]{6}\b|#[0-9a-fA-F]{3}\b`)

// emoji：与 cf_ui_ref.py 的体检口径一致（禁 emoji 当图标）。
var emojiRe = regexp.MustCompile("[\U0001F300-\U0001FAFF\U00002600-\U000027BF\U0001F1E6-\U0001F1FF\U00002B00-\U00002BFF]")

// px 字号：字号一律走 rem 令牌，不用 px。
var pxFontRe = regexp.MustCompile(`font-size\s*:\s*\d+px`)

func webFile(t *testing.T, name string) string {
	t.Helper()
	web, err := assets.Web()
	if err != nil {
		t.Fatalf("装载界面资源失败：%v", err)
	}
	f, err := web.Open(name)
	if err != nil {
		t.Fatalf("打开界面资源 %s 失败：%v", name, err)
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	if err != nil {
		t.Fatalf("读取界面资源 %s 失败：%v", name, err)
	}
	return string(b)
}

func get(t *testing.T, path string) (int, string, string) {
	t.Helper()
	handler, err := Handler()
	if err != nil {
		t.Fatalf("构造处理器失败：%v", err)
	}
	req := httptest.NewRequest(http.MethodGet, path, nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec.Code, rec.Header().Get("Content-Type"), rec.Body.String()
}

func TestHandlerServesIndexPage(t *testing.T) {
	code, ctype, body := get(t, "/")
	if code != http.StatusOK {
		t.Fatalf("首页状态码 = %d，期望 200", code)
	}
	if !strings.Contains(ctype, "text/html") {
		t.Fatalf("首页 Content-Type = %q，期望 text/html", ctype)
	}
	for _, want := range []string{"本批还欠着的检查单", "task-rows", "drawer", "nav"} {
		if !strings.Contains(body, want) {
			t.Errorf("首页缺少结构块 %q", want)
		}
	}
}

func TestHandlerServesDesignTokens(t *testing.T) {
	code, ctype, body := get(t, "/design-system/tokens.css")
	if code != http.StatusOK {
		t.Fatalf("令牌状态码 = %d，期望 200", code)
	}
	if !strings.Contains(ctype, "text/css") {
		t.Fatalf("令牌 Content-Type = %q，期望 text/css", ctype)
	}
	if !strings.Contains(body, "--color-primary") {
		t.Error("令牌内容里没有 --color-primary")
	}
}

func TestHandlerServesStaticAssets(t *testing.T) {
	for _, path := range []string{"/styles.css", "/app.js"} {
		code, _, body := get(t, path)
		if code != http.StatusOK {
			t.Errorf("%s 状态码 = %d，期望 200", path, code)
		}
		if len(body) == 0 {
			t.Errorf("%s 内容为空", path)
		}
	}
}

func TestHandlerRejectsWriteMethods(t *testing.T) {
	handler, err := Handler()
	if err != nil {
		t.Fatalf("构造处理器失败：%v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("x"))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST / 状态码 = %d，期望 405（界面资源只读）", rec.Code)
	}
}

// 界面资源里不得出现裸色值：改色只能改令牌文件。
func TestWebAssetsHaveNoBareColorValues(t *testing.T) {
	for _, name := range []string{"index.html", "styles.css", "app.js"} {
		body := webFile(t, name)
		if hits := bareHexRe.FindAllString(body, -1); len(hits) > 0 {
			t.Errorf("%s 里有 %d 处裸色值 %v（应全部走 design-system/tokens.css）", name, len(hits), hits[:min(len(hits), 5)])
		}
	}
}

// 禁 emoji 当图标。
func TestWebAssetsHaveNoEmoji(t *testing.T) {
	for _, name := range []string{"index.html", "styles.css", "app.js"} {
		body := webFile(t, name)
		if hits := emojiRe.FindAllString(body, -1); len(hits) > 0 {
			t.Errorf("%s 里有 %d 处 emoji %v（图标须用 Lucide 内联 SVG）", name, len(hits), hits[:min(len(hits), 5)])
		}
	}
}

// 字号一律 rem 令牌，不写 px 字号。
func TestWebStylesUseRemFontSizes(t *testing.T) {
	body := webFile(t, "styles.css")
	if hits := pxFontRe.FindAllString(body, -1); len(hits) > 0 {
		t.Errorf("styles.css 里有 %d 处 px 字号 %v（应走 --text-* 令牌）", len(hits), hits[:min(len(hits), 5)])
	}
}

// 七态齐备：默认 / 悬停 / 按下 / 焦点可见 / 禁用 / 加载 / 空与错，各有可截图的样例块。
// 样例板独立成页（states.html），主界面（index.html）只保留上下文里的空 / 错 / 加载三态。
func TestSkeletonCoversSevenStates(t *testing.T) {
	states := webFile(t, "states.html")
	css := webFile(t, "styles.css")

	for _, want := range []string{"1 · 默认", "2 · 悬停", "3 · 按下", "4 · 焦点可见", "5 · 禁用", "6 · 加载", "7 · 空与错"} {
		if !strings.Contains(states, want) {
			t.Errorf("样例板缺少状态块 %q", want)
		}
	}
	for _, want := range []string{
		".is-hover",           // 悬停
		".is-pressed",         // 按下
		".is-focus",           // 焦点可见
		":disabled",           // 禁用
		".skeleton",           // 加载
		".placeholder",        // 空
		".placeholder--error", // 错
		":focus-visible",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("样式里缺少状态实现 %q", want)
		}
	}
}

// 主界面骨架四块结构齐备：左导航 / 页头 / 主表 / 详情抽屉。
func TestSkeletonHasFourStructuralBlocks(t *testing.T) {
	html := webFile(t, "index.html")
	for _, want := range []string{
		`class="sidebar"`,     // 左导航
		`class="page-header"`, // 页头
		`id="task-table"`,     // 主表
		`id="drawer"`,         // 详情抽屉
	} {
		if !strings.Contains(html, want) {
			t.Errorf("主界面缺少结构块 %q", want)
		}
	}
}

// 样例板页可独立访问（整页截图用）。
func TestStatesPageIsServed(t *testing.T) {
	code, ctype, body := get(t, "/states.html")
	if code != http.StatusOK {
		t.Fatalf("样例板页状态码 = %d，期望 200", code)
	}
	if !strings.Contains(ctype, "text/html") {
		t.Fatalf("样例板页 Content-Type = %q，期望 text/html", ctype)
	}
	if !strings.Contains(body, "七态样例板") {
		t.Error("样例板页内容不对")
	}
}

// 四视口断点写死：1440 / 1024 / 768 / 390。
func TestSkeletonDeclaresFourViewports(t *testing.T) {
	css := webFile(t, "styles.css")
	for _, want := range []string{"1440px", "1024px", "768px", "390px"} {
		if !strings.Contains(css, want) {
			t.Errorf("样式里缺少断点 %q", want)
		}
	}
}

// 动效只留三处：按钮按下 / 抽屉进出 / 视图切换。
// 降级块（prefers-reduced-motion）里的 transition:none 不计入动效位置。
func TestSkeletonMotionLimitedToThreePlaces(t *testing.T) {
	css := webFile(t, "styles.css")
	head := css
	if i := strings.Index(css, "@media (prefers-reduced-motion: reduce)"); i >= 0 {
		head = css[:i]
	}

	decls := regexp.MustCompile(`transition:[^;}]+`).FindAllString(head, -1)
	if len(decls) != 3 {
		t.Fatalf("动效位置 = %d 处 %v，期望 3 处（按钮按下 / 抽屉进出 / 视图切换）", len(decls), decls)
	}
	for _, d := range decls {
		if strings.Contains(d, "--dur-2") {
			t.Errorf("动效 %q 用了 --dur-2，动效时长只应取 --dur-1 / --dur-3 / --dur-4", d)
		}
		if !strings.Contains(d, "var(--dur-") {
			t.Errorf("动效 %q 的时长没有走令牌", d)
		}
	}
}

// 焦点可见与动效降级必须存在。
func TestSkeletonHasFocusAndReducedMotion(t *testing.T) {
	css := webFile(t, "styles.css")
	if !strings.Contains(css, ":focus-visible") {
		t.Error("样式里没有 focus-visible 规则")
	}
	if !strings.Contains(css, "prefers-reduced-motion") {
		t.Error("样式里没有 prefers-reduced-motion 降级块")
	}
}

// 表格是主界面：粘性表头 + 行悬停 + 数值右对齐等宽。
func TestSkeletonTableHasStickyHeaderAndTabularNumbers(t *testing.T) {
	css := webFile(t, "styles.css")
	for _, want := range []string{"position: sticky", "tabular-nums", ".col-overdue"} {
		if !strings.Contains(css, want) {
			t.Errorf("表格样式缺少 %q", want)
		}
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
