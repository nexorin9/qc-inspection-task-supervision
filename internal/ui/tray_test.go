package ui

import (
	"errors"
	"strings"
	"testing"
)

func TestTrayMenuHasFourRequiredItems(t *testing.T) {
	adapter := &RecordingAdapter{}
	app := NewTray(adapter, nil)
	menu := app.Menu()
	want := []string{"打开主屏", "立即扫描", "导出本批进度表", "退出"}
	if len(menu) != len(want) {
		t.Fatalf("菜单项数 = %d，期望 4：%+v", len(menu), menu)
	}
	for i, label := range want {
		if menu[i].Label != label || !menu[i].Enabled {
			t.Errorf("第 %d 项 = %+v，期望启用状态且文案为 %q", i+1, menu[i], label)
		}
	}
	// 菜单文案里不得有 emoji（图标由 OS 层注入 SVG/原生图标）。
	for _, item := range menu {
		if emojiRe.MatchString(item.Label) {
			t.Errorf("菜单项 %q 含 emoji", item.Label)
		}
	}
}

func TestMinimizeAndCloseKeepProcessAlive(t *testing.T) {
	adapter := &RecordingAdapter{}
	app := NewTray(adapter, nil)

	if err := app.Minimize(); err != nil {
		t.Fatal(err)
	}
	if !app.InTray() || app.InBackground() || app.Stopped() {
		t.Fatalf("最小化后状态不对：托盘 %v 后台 %v 退出 %v", app.InTray(), app.InBackground(), app.Stopped())
	}
	if !adapter.HasCall("minimize") || !adapter.HasCall("hide") || adapter.HasCall("quit") {
		t.Errorf("最小化时 OS 调用序列不对：%v", adapter.Calls())
	}

	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	if !app.InBackground() || !app.InTray() || app.Stopped() {
		t.Fatalf("关闭后应转后台而非退出：%+v", app.Events())
	}
	if adapter.HasCall("quit") {
		t.Error("关闭窗口却调用了 Quit")
	}

	if err := app.OpenMain(); err != nil {
		t.Fatal(err)
	}
	if app.InTray() || app.InBackground() || !adapter.HasCall("show") {
		t.Errorf("打开主屏后状态不对：%+v / %v", app.Events(), adapter.Calls())
	}
}

func TestQuitRequiresExplicitConfirmation(t *testing.T) {
	adapter := &RecordingAdapter{}
	confirmed := false
	app := NewTray(adapter, func(op DestructiveOp, scope string) bool { return confirmed })

	// 未确认：菜单「退出」不得调用 OS Quit。
	if err := app.Dispatch(MenuQuit); err != nil {
		t.Fatal(err)
	}
	if adapter.HasCall("quit") || app.Stopped() {
		t.Fatalf("未确认却退出了：%+v", adapter.Calls())
	}
	if app.ConfirmDestructive(DestructiveWithdraw, "ZD-示例-02") {
		t.Error("确认函数返回 false 时，撤回操作却被认为已确认")
	}

	// 显式确认后才退出。
	confirmed = true
	if err := app.Dispatch(MenuQuit); err != nil {
		t.Fatal(err)
	}
	if !adapter.HasCall("quit") || !app.Stopped() {
		t.Errorf("确认后未退出：%+v", adapter.Calls())
	}
}

func TestDestructiveOpsNeedConfirmEvenWithNilConfirmFunc(t *testing.T) {
	app := NewTray(&RecordingAdapter{}, nil)
	for _, op := range []DestructiveOp{
		DestructiveWithdraw, DestructiveBatchConfirm, DestructiveClearCache,
	} {
		if app.ConfirmDestructive(op, "示例批次") {
			t.Errorf("%s 在无确认函数时不应通过闸门", op)
		}
	}
}

func TestMenuHandlersAreInvoked(t *testing.T) {
	adapter := &RecordingAdapter{}
	app := NewTray(adapter, nil)
	called := map[string]int{}
	app.SetHandlers(
		func() error { called["scan"]++; return nil },
		func() error { called["export"]++; return nil },
	)
	if err := app.Dispatch(MenuScanNow); err != nil {
		t.Fatal(err)
	}
	if err := app.Dispatch(MenuExportProgress); err != nil {
		t.Fatal(err)
	}
	if called["scan"] != 1 || called["export"] != 1 {
		t.Errorf("处理器调用次数不对：%+v", called)
	}
	if len(adapter.Messages()) != 2 {
		t.Errorf("托盘提示条数 = %d，期望 2", len(adapter.Messages()))
	}
}

// OS 适配器报错时不得把状态推进（例如最小化失败不应记为已在托盘）。
func TestAdapterErrorsDoNotAdvanceState(t *testing.T) {
	app := NewTray(failingAdapter{}, func(DestructiveOp, string) bool { return true })
	if err := app.Minimize(); err == nil {
		t.Fatal("最小化失败应返回错误")
	}
	if app.InTray() {
		t.Error("最小化失败却标记为已在托盘")
	}
	if err := app.RequestQuit(); err == nil {
		t.Fatal("退出失败应返回错误")
	}
	if app.Stopped() {
		t.Error("退出失败却标记为已停止")
	}
}

type failingAdapter struct{ NoopAdapter }

func (failingAdapter) MinimizeToTray() error { return errors.New("模拟 OS 失败") }
func (failingAdapter) Quit() error           { return errors.New("模拟 OS 失败") }

// 确认提示文案必须写明影响范围（不是只问「确定吗」）。
func TestConfirmScopeIsDescriptive(t *testing.T) {
	app := NewTray(&RecordingAdapter{}, func(op DestructiveOp, scope string) bool {
		if !strings.Contains(scope, "批次") && !strings.Contains(scope, "后台") {
			t.Errorf("确认范围说明过于笼统：%q", scope)
		}
		return true
	})
	if err := app.RequestQuit(); err != nil {
		t.Fatal(err)
	}
}
