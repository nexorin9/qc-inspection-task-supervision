// Package ui 的托盘层：用纯 Go 描述常驻小工具的生命周期。
//
// 这里不引入任何 GUI / 系统托盘依赖：真正的托盘图标由外部 OS adapter 注入，
// 本文件只负责「菜单长什么样、最小化/关闭/退出的状态机、破坏性操作的确认闸」。
// 这样在 CI 与无桌面的排障环境里，同一套生命周期也能被测试与复用。
package ui

import (
	"fmt"
	"sync"
)

// MenuAction 是托盘菜单项的稳定标识（不随翻译文案变化）。
type MenuAction string

const (
	MenuOpenMain       MenuAction = "open_main"
	MenuScanNow        MenuAction = "scan_now"
	MenuExportProgress MenuAction = "export_progress"
	MenuQuit           MenuAction = "quit"
)

// MenuItem 是托盘菜单的一项；Label 已带文字，不靠图标颜色表意。
type MenuItem struct {
	Action  MenuAction `json:"action"`
	Label   string     `json:"label"`
	Enabled bool       `json:"enabled"`
}

// DefaultMenu 返回四项托盘菜单（顺序固定）。
func DefaultMenu() []MenuItem {
	return []MenuItem{
		{Action: MenuOpenMain, Label: "打开主屏", Enabled: true},
		{Action: MenuScanNow, Label: "立即扫描", Enabled: true},
		{Action: MenuExportProgress, Label: "导出本批进度表", Enabled: true},
		{Action: MenuQuit, Label: "退出", Enabled: true},
	}
}

// LifecycleEvent 是生命周期事件，供 adapter 记审计与总集成接线。
type LifecycleEvent string

const (
	LifecycleMinimize   LifecycleEvent = "minimize_to_tray"
	LifecycleBackground LifecycleEvent = "close_to_background"
	LifecycleForeground LifecycleEvent = "open_main"
	LifecycleQuit       LifecycleEvent = "quit"
)

// DestructiveOp 是需要二次确认的操作名。
type DestructiveOp string

const (
	DestructiveWithdraw     DestructiveOp = "撤回检查单"
	DestructiveBatchConfirm DestructiveOp = "批量确认写回"
	DestructiveClearCache   DestructiveOp = "清空本批缓存"
	DestructiveQuit         DestructiveOp = "退出程序"
)

// Adapter 是托盘层需要的全部 OS 能力。
//
// 任何实现（Cocoa / Win32 / Qt / 无头Recorder）都从外部注入；
// 本包只调用这些语义方法，不知道窗口句柄或事件循环。
type Adapter interface {
	ShowWindow() error
	HideWindow() error
	MinimizeToTray() error
	SetMenu(items []MenuItem) error
	Notify(message string) error
	Quit() error
}

// ConfirmFunc 弹出二次确认，只有用户显式同意才返回 true。
type ConfirmFunc func(op DestructiveOp, scope string) bool

// TrayApp 是托盘生命周期状态机（并发安全）。
type TrayApp struct {
	mu       sync.Mutex
	adapter  Adapter
	confirm  ConfirmFunc
	menu     []MenuItem
	inTray   bool
	backgrnd bool
	stopped  bool
	events   []LifecycleEvent
	onScan   func() error
	onExport func() error
}

// NewTray 组装托盘状态机。confirm 为 nil 时一律不确认（安全默认）。
func NewTray(adapter Adapter, confirm ConfirmFunc) *TrayApp {
	if adapter == nil {
		adapter = NoopAdapter{}
	}
	menu := DefaultMenu()
	_ = adapter.SetMenu(menu)
	return &TrayApp{adapter: adapter, confirm: confirm, menu: menu}
}

// SetHandlers 注入「立即扫描」与「导出本批进度表」的执行体。
func (a *TrayApp) SetHandlers(onScan, onExport func() error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.onScan, a.onExport = onScan, onExport
}

// Menu 返回菜单项副本。
func (a *TrayApp) Menu() []MenuItem {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]MenuItem{}, a.menu...)
}

// Minimize 最小化到托盘：窗口隐藏但进程继续跑批。
func (a *TrayApp) Minimize() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stopped {
		return fmt.Errorf("托盘已退出，不能再次最小化")
	}
	if err := a.adapter.MinimizeToTray(); err != nil {
		return err
	}
	if err := a.adapter.HideWindow(); err != nil {
		return err
	}
	a.inTray = true
	a.events = append(a.events, LifecycleMinimize)
	return nil
}

// Close 关闭窗口转后台，不是退出。
func (a *TrayApp) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stopped {
		return nil
	}
	if err := a.adapter.HideWindow(); err != nil {
		return err
	}
	a.inTray = true
	a.backgrnd = true
	a.events = append(a.events, LifecycleBackground)
	return a.adapter.Notify("已转入后台，批次调度继续运行；可在托盘里打开主屏或退出。")
}

// OpenMain 从托盘/后台打开主屏。
func (a *TrayApp) OpenMain() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stopped {
		return fmt.Errorf("托盘已退出，不能打开主屏")
	}
	if err := a.adapter.ShowWindow(); err != nil {
		return err
	}
	a.inTray = false
	a.backgrnd = false
	a.events = append(a.events, LifecycleForeground)
	return nil
}

// ConfirmDestructive 执行破坏性操作前必须调用的确认闸。
// 未显式确认（或 confirm 为 nil）一律返回 false，调用方不得继续执行。
func (a *TrayApp) ConfirmDestructive(op DestructiveOp, scope string) bool {
	if a.confirm == nil {
		return false
	}
	return a.confirm(op, scope)
}

// RequestQuit 退出必须走显式确认；未确认时不调用 adapter.Quit()。
func (a *TrayApp) RequestQuit() error {
	if !a.ConfirmDestructive(DestructiveQuit, "本窗口及后台批次调度") {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stopped {
		return nil
	}
	if err := a.adapter.Quit(); err != nil {
		return err
	}
	a.stopped = true
	a.events = append(a.events, LifecycleQuit)
	return nil
}

// Dispatch 处理一次托盘菜单点击。退出走二次确认，不会绕过闸门。
func (a *TrayApp) Dispatch(action MenuAction) error {
	switch action {
	case MenuOpenMain:
		return a.OpenMain()
	case MenuQuit:
		return a.RequestQuit()
	case MenuScanNow, MenuExportProgress:
		a.mu.Lock()
		fn := a.onScan
		if action == MenuExportProgress {
			fn = a.onExport
		}
		label := "立即扫描"
		if action == MenuExportProgress {
			label = "导出本批进度表"
		}
		a.mu.Unlock()
		if fn == nil {
			return a.notify(fmt.Sprintf("%s：尚未注入执行体。", label))
		}
		if err := fn(); err != nil {
			return err
		}
		return a.notify(label + "：已完成。")
	default:
		return fmt.Errorf("未知托盘菜单动作 %q", action)
	}
}

func (a *TrayApp) notify(message string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.adapter.Notify(message)
}

// InTray / InBackground / Stopped 供测试与状态栏查询。
func (a *TrayApp) InTray() bool       { a.mu.Lock(); defer a.mu.Unlock(); return a.inTray }
func (a *TrayApp) InBackground() bool { a.mu.Lock(); defer a.mu.Unlock(); return a.backgrnd }
func (a *TrayApp) Stopped() bool      { a.mu.Lock(); defer a.mu.Unlock(); return a.stopped }
func (a *TrayApp) Events() []LifecycleEvent {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]LifecycleEvent{}, a.events...)
}

// NoopAdapter 是空实现，用于无桌面的 CLI / 测试环境。
type NoopAdapter struct{}

func (NoopAdapter) ShowWindow() error        { return nil }
func (NoopAdapter) HideWindow() error        { return nil }
func (NoopAdapter) MinimizeToTray() error    { return nil }
func (NoopAdapter) SetMenu([]MenuItem) error { return nil }
func (NoopAdapter) Notify(string) error      { return nil }
func (NoopAdapter) Quit() error              { return nil }

// RecordingAdapter 记录所有 OS 调用，便于测试断言与总集成排障。
type RecordingAdapter struct {
	mu       sync.Mutex
	calls    []string
	menu     []MenuItem
	messages []string
}

func (a *RecordingAdapter) record(call string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, call)
}

func (a *RecordingAdapter) ShowWindow() error     { a.record("show"); return nil }
func (a *RecordingAdapter) HideWindow() error     { a.record("hide"); return nil }
func (a *RecordingAdapter) MinimizeToTray() error { a.record("minimize"); return nil }
func (a *RecordingAdapter) SetMenu(items []MenuItem) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.menu = append([]MenuItem{}, items...)
	return nil
}
func (a *RecordingAdapter) Notify(msg string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.messages = append(a.messages, msg)
	return nil
}
func (a *RecordingAdapter) Quit() error { a.record("quit"); return nil }

func (a *RecordingAdapter) Calls() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string{}, a.calls...)
}
func (a *RecordingAdapter) Menu() []MenuItem {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]MenuItem{}, a.menu...)
}
func (a *RecordingAdapter) Messages() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string{}, a.messages...)
}
func (a *RecordingAdapter) HasCall(call string) bool {
	for _, c := range a.Calls() {
		if c == call {
			return true
		}
	}
	return false
}
