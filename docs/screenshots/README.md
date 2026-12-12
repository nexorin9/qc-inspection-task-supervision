# 截图采集说明（真实运行，非设计稿）

本目录的截图全部由本机真实渲染产生：界面截图来自真实运行的 `qc-supervisor serve`
进程 + 本机 Chrome 无头模式；终端与导出片段来自真实命令 stdout 与真实 xlsx 文件。
没有用 PIL / 绘图工具画过任何界面，也没有把概念图改写成实测图。

## 一、截图前门槛：gold-matrix 三项达标

来源：`reports/gold-matrix.json`（生成时间 2026-12-10T07:21:14+08:00），
`final` 档共 130 条人工真值：

| 指标 | 门槛 | 实测 | 结论 |
|---|---:|---:|---|
| precision | ≥ 0.90 | 0.9762（TP 123 / FP 3） | 达标 |
| recall | ≥ 0.85 | 1.0000（FN 0） | 达标 |
| 拒判率 | ≤ 5% | 3.08%（拒判 4/130） | 达标 |

截图在三项全绿之后才采集；`first` 基线档 precision 0.8231 未达标，未用它作为截图依据。

## 二、采集方式

```bash
# 1) 真实服务进程（只监听回环）
go run ./cmd/qc-supervisor serve --batch 示例批次
# 输出：本机单页已就绪：http://127.0.0.1:<端口>/

# 2) 本机 Chrome 无头渲染（Chrome 159.0.8154.58）
"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" \
  --headless=new --disable-gpu --no-sandbox --hide-scrollbars \
  --virtual-time-budget=5000 --window-size=1440,900 \
  --screenshot=docs/screenshots/ui-main-1440.png "http://127.0.0.1:<端口>/"
```

界面状态用页面上的演示开关驱动（开关只切换 UI 状态，数据仍来自本机 JSON 接口）：
`?demo=empty` / `?demo=error` / `?demo=skeleton` / `?demo=loading` / `?demo=offline`。

## 三、文件清单

| 文件 | 内容 | 采集来源 |
|---|---|---|
| `ui-main-1440.png` | 1440 主屏满数据：8 行主表、粘性表头、超期天数 16px 唯一放大、证据抽屉（clause_ref / 条款原文 / 证据行号 / model_meta） | 真实 serve + Chrome |
| `ui-main-1024.png` | 1024 档：抽屉改覆盖层，主表占满 | 真实 serve + Chrome |
| `ui-main-768.png` | 768 档：左导航折叠为图标条，条款列让位 | 真实 serve + Chrome |
| `ui-main-390.png` | 390 档：主表卡片化，超期天数前置且仍放大 | 真实 serve + Chrome |
| `ui-empty.png` | 空态：「本批还没有拉取检查单」+ 主按钮 | `?demo=empty` 真实渲染 |
| `ui-error.png` | 错态：`QC_401` + 「质控系统返回 401，令牌可能已过期」+「重新授权」 | `?demo=error` 真实渲染 |
| `ui-loading.png` | 加载态：骨架 + 进度条 +「正在拉取本批检查单」 | `?demo=loading` 真实渲染 |
| `ui-skeleton.png` | 加载态：<2s 的纯骨架屏 | `?demo=skeleton` 真实渲染 |
| `ui-offline.png` | 离线态：「离线 · 显示本地缓存」 | `?demo=offline` 真实渲染 |
| `cli-replay-batch.png` | 终端真实输出：`replay` 与 `doctor` 子命令 stdout | 真命令 stdout 逐字呈现 |
| `xlsx-progress-table.png` | 导出《本批督查进度表》真实片段：七列 + 催办草稿工作表 | 真 xlsx 解出的行逐字呈现 |

## 四、终端与导出片段的诚实说明

本环境不允许 GUI 自动化（`osascript` 访问 System Events 返回权限违例 -10004），
无法对真实 Terminal 窗口调用 `screencapture`。因此 `cli-replay-batch.png` 与
`xlsx-progress-table.png` 采用如下方式：

1. 真实执行命令并把 stdout 原样写入文本（未增删、未改写）；
2. 真实调用本机接口 `GET /api/export` 得到 xlsx，用 `zipfile` 读取真实单元格文本；
3. 用 Chrome 无头把上述**逐字文本**放进等宽查看页截图。

这两张图呈现的是真实命令输出与真实文件内容的逐字渲染，
**不是**伪造的终端窗口外观，也不是设计稿；截图时使用的临时 HTML 查看页在截图后已删除。

README 的「概念 / 实测对照」小节由总集成引用上述文件；本目录不修改 README。

## 五、限制

- 截图来自本机回环服务与 Chrome 无头，不等同于院内 Windows 工作站上的内嵌 WebView 像素级一致；
- 演示快照的判定时点是固定的 `2026-11-21 09:00`，而真实 `replay` 默认取当前时间，
  因此导出片段里的超期天数会比主屏演示数据大，两者均为真实输出，未做对齐修饰；
- 本环境 `connection` 为 `offline`（医院侧系统不可达），界面按设计展示离线缓存横幅。
