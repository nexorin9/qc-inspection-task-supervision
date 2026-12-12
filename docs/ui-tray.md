# 本机界面接口与托盘生命周期

本文件是 `web/` 与 `internal/ui/` 的交付契约。界面只监听回环地址，不对外开端口；
界面资源由根目录 `assets.go` 用 `go:embed` 打进二进制，运行期不读磁盘。

## 一、JSON 接口清单

| 方法 | 路径 | 用途 | 权限 |
|---|---|---|---|
| GET | `/api/snapshot` | 本批只读快照（检查单 / 结论 / 审计链 / 催办草稿 / 条款原文） | 只读，写方法返回 405 |
| POST | `/api/confirm` | 人工确认闸门；确认后一次幂等写回并返回回执号 | 唯一写接口，受闸门约束 |
| GET | `/api/export` | 下载《本批督查进度表》xlsx | 只读，返回 `Content-Disposition: attachment` |
| GET | `/demo-snapshot.json` | 离线时回落的本地缓存（随 `web/` 一起 embed） | 静态只读 |

其余路径（`/`、`/styles.css`、`/app.js`、`/states.html`、`/design-system/tokens.css`）
由只读静态处理器提供，只接受 GET / HEAD，其余方法返回 405。

总集成通过 `ui.HandlerWithProvider(p)` 注入接了 engine/store 的 `ui.Provider`；
未注入时默认使用内置演示数据源（不破坏 `go:embed` 与 `cmd/serve`）。

### 1.1 `GET /api/snapshot`

响应 200，`application/json; charset=utf-8`，字段：

```json
{
  "batch_no": "示例批次",
  "catalog_version": "CS2021.1",
  "generated_at": "2026-11-21T08:40:00+08:00",
  "connection": "online | offline | rule-mode",
  "clauses": {"CS18-01-1": {"system": "首诊负责制度", "level": "基本要求", "basis": "…", "text": "…"}},
  "tasks": [{"task_id": "ZD-示例-02", "dept_name": "重症医学科", "state": "已逾期",
             "overdue_days": 3, "clause_refs": ["CS18-07-1"], "finding_ids": ["F-…"],
             "next": "已到期未处理 · 质控科", "revision": 1}],
  "findings": [{"finding_id": "F-…", "clause_ref": "CS18-07-1", "clause_text": "…",
                "evidence_refs": ["…:行4"], "evidence_lines": [4],
                "model_meta": {"model": "…", "prompt_hash": "…"},
                "review_status": "待人工确认", "confirmed_by": "", "receipt_id": ""}],
  "audits": [{"time": "…", "actor": "…", "action": "…", "from": "…", "to": "…", "detail": "…"}],
  "urge_drafts": [{"batch_no": "…", "dept_name": "…", "task_ids": ["…"],
                   "max_overdue_days": 3, "text": "【催办】…"}]
}
```

`connection` 为 `offline` 时前端展示「离线 · 显示本地缓存」横幅。

### 1.2 `POST /api/confirm` 人工确认闸门

请求体：

```json
{"finding_ids": ["F-…"], "confirmed": true, "confirmed_by": "E1024", "idempotency_key": "…"}
```

闸门规则（前后端同规格，服务端为最终裁决）：

1. `confirmed` 必须为 `true`：结论一律「待人工确认」，未勾选不得写回，返回 `QC_GATE_001` / 422；
2. `confirmed_by` 非空：缺工号返回 `QC_GATE_002` / 422；
3. 结论必须存在且仍为 `待人工确认`，否则 `QC_GATE_003` / 422；
4. **幂等键命中先于状态校验**：重复投递同一把键返回原回执（`duplicate: true`），不产生第二份结果；
   前端键取「排序后的 finding_ids + 工号」，也可显式传 `idempotency_key`。

成功响应 200：`{"receipt_id": "RC-…", "duplicate": false, "confirmed_ids": ["F-…"], "confirmed_at": "…"}`。
失败响应 422：`{"error_code": "QC_GATE_001", "message": "未勾选「已人工复核」，不得写回"}`。

前端行为：写回中按钮禁用并显示「写回中…」；成功后展示回执号；失败展示错误码 +「重试写回」入口。
重试沿用同一幂等键。

### 1.3 `GET /api/export`

返回 xlsx 字节，列头固定为：批次号 / 检查单号 / 科室 / 状态 / 超期天数 / 条款出处 / 回执号。
第二张工作表「催办话术草稿」按 batch + dept 聚合，含超期张数、最久超期天数、涉及单号与可直接复制的话术。

## 二、界面状态契约

| 状态 | 触发 | 表现 |
|---|---|---|
| 加载 | 拉取超过 400ms | 骨架屏（静默占位，不假装有数据） |
| 加载 | 超过 2s | 追加进度条 +「正在拉取本批检查单」 |
| 离线 | 接口不可达 / `connection=offline` |「离线 · 显示本地缓存」横幅 + 缓存数据 |
| 空 | 本批没有检查单 |「本批还没有拉取检查单」+ 主按钮「拉取本批检查单」 |
| 错 | 按错误码给具体文案 | 例：`QC_401` →「质控系统返回 401，令牌可能已过期」+「重新授权」 |
| 写回中 | 提交确认后 | 按钮禁用 +「写回中…」 |
| 写回成功 | 接口 200 | 回执号 + 确认人 |
| 写回失败 | 接口非 200 | 错误码 + 重试入口（幂等，不产生第二份结果） |

演示开关（仅用于状态截图，数据仍来自接口）：`?demo=full|empty|error|skeleton|loading|offline`。

响应式断点固定 1440 / 1024 / 768 / 390；所有可交互元素由设计令牌的 `:focus-visible`
统一给焦点环；`prefers-reduced-motion` 降级块把三处动效（按钮按下 / 抽屉进出 / 视图切换）归零。

## 三、托盘常驻与生命周期（纯 Go 抽象）

`internal/ui/tray.go` 不引入任何 GUI / 系统托盘依赖，只描述语义；OS 层由外部注入 `ui.Adapter`：

```go
type Adapter interface {
    ShowWindow() error
    HideWindow() error
    MinimizeToTray() error
    SetMenu(items []MenuItem) error
    Notify(message string) error
    Quit() error
}
```

托盘菜单（`ui.DefaultMenu()`，顺序固定）：**打开主屏 / 立即扫描 / 导出本批进度表 / 退出**。

生命周期：

- 最小化 → `MinimizeToTray()` + `HideWindow()`，进程继续跑批；
- 关闭窗口 → `Close()` 只 `HideWindow()` 并提示「已转入后台」，**不是退出**；
- 打开主屏 → `ShowWindow()`，退出托盘/后台态；
- 退出 → `Dispatch(MenuQuit)` 必须经 `ConfirmDestructive(DestructiveQuit, …)` 显式确认，
  未确认**不调用** `adapter.Quit()`；`confirm == nil` 时一律拒绝（安全默认）。

破坏性操作（撤回检查单 / 批量确认写回 / 清空本批缓存）共用同一确认闸，
确认文案写明影响范围；前端用原生 `<dialog>` 二次确认，支持 Esc 关闭与关闭后焦点回到触发按钮。

`NoopAdapter` 用于无桌面排障；`RecordingAdapter` 记录 OS 调用序列，供测试断言
「最小化不退出」「未确认不退出」等不变量。

## 四、导出与催办聚合

导出实现在 `internal/export`：`WriteProgressXLSX(io.Writer, Input)` 写出两张工作表；
`AggregateUrges` 按 batch + dept 聚合并生成话术；`StableXLSX` 固定 zip 时间戳与条目顺序，
保证同一输入两次导出逐字节一致（哈希可复现）。
