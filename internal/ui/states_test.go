package ui

import (
	"strings"
	"testing"
)

// 三态文案必须能在主屏骨架里找到（截图断言的同源真值）。
func TestMainScreenCarriesThreeStates(t *testing.T) {
	html := webFile(t, "index.html")
	for _, want := range []string{
		"正在拉取本批检查单",   // 加载 >2s 进度条
		"skeleton",    // 加载 >400ms 骨架
		"离线 · 显示本地缓存", // 离线缓存提示
		"本批还没有拉取检查单",  // 空态
		"QC_401",      // 错态错误码
		"质控系统返回 401，令牌可能已过期", // 错态具体文案
		"重新授权", // 错态下一步动作
	} {
		if !strings.Contains(html, want) {
			t.Errorf("主屏缺少三态文案/结构 %q", want)
		}
	}
}

// 人工确认闸：未勾选不得提交，进行中禁用，成功回执，失败错误码与重试入口。
func TestMainScreenHasConfirmationGate(t *testing.T) {
	html := webFile(t, "index.html")
	js := webFile(t, "app.js")
	for _, want := range []string{
		`id="confirm-check"`, "我已人工复核，确认结论写回",
		`id="btn-confirm"`, `id="btn-retry"`, `id="confirm-result"`,
		"确认人工号", "回执号",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("主屏缺少确认闸结构 %q", want)
		}
	}
	for _, want := range []string{
		"fetch('/api/snapshot'", "fetch('/api/confirm'", "'/api/export'",
		"$('confirm-check').checked", "state.confirmBusy", "showConfirmError",
		"idempotencyKey", "写回中…", "写回失败",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js 缺少确认闸逻辑 %q", want)
		}
	}
}

// 破坏性操作三件套都走同一个二次确认弹窗，未确认不执行。
func TestDestructiveOpsUseConfirmDialog(t *testing.T) {
	html := webFile(t, "index.html")
	js := webFile(t, "app.js")
	for _, want := range []string{
		`id="btn-withdraw"`, "撤回检查单",
		`id="btn-batch-confirm"`, "批量确认写回",
		`id="btn-clear-cache"`, "清空本批缓存",
		`id="confirm-dialog"`, `id="confirm-dialog-cancel"`, `id="confirm-dialog-ok"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("主屏缺少破坏性操作结构 %q", want)
		}
	}
	for _, want := range []string{
		"askDestructive", "showModal", "dialogTrigger.focus", "closeDialog",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js 缺少二次确认逻辑 %q", want)
		}
	}
}

// 前端资源不再写死演示数据：必须从本机 JSON 接口取数，离线时回落到本地缓存文件。
func TestFrontendUsesLocalAPI(t *testing.T) {
	js := webFile(t, "app.js")
	for _, want := range []string{
		"/api/snapshot", "/api/confirm", "/api/export", "/demo-snapshot.json",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js 未接本机接口 %q", want)
		}
	}
	if strings.Contains(js, "var TASKS = [") {
		t.Error("app.js 仍在用写死的 TASKS 演示数组，应改为 /api/snapshot")
	}
}

// 离线缓存文件必须随 web/ 一起被打进二进制，且含证据抽屉需要的字段。
func TestOfflineCacheIsEmbeddedAndComplete(t *testing.T) {
	body := webFile(t, "demo-snapshot.json")
	for _, want := range []string{
		`"clause_ref"`, `"clause_text"`, `"evidence_refs"`, `"evidence_lines"`,
		`"model_meta"`, `"confirmed_by"`, `"confirmed_at"`, `"receipt_id"`,
		`"urge_drafts"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("本地缓存缺少证据抽屉字段 %q", want)
		}
	}

	// 接口可达（缓存是接口失败后的兜底，不是接口本身的替代）。
	code, ctype, body := get(t, "/demo-snapshot.json")
	if code != 200 || !strings.Contains(ctype, "application/json") || len(body) == 0 {
		t.Errorf("本地缓存静态资源不可达：code=%d ctype=%q", code, ctype)
	}
}
