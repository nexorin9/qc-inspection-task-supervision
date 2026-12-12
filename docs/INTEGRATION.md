# 院内系统对接契约（INTEGRATION）

本文是质控检查任务督办系统与院内各对端的**正式对接契约**：URL、请求头、请求/响应体、稳定错误码、幂等键算法、示例报文、字段映射与四路数据的统一内部结构。本文描述的是**真实对接方式**；测试代码里的 `httptest` 替身只用于单元测试，不是最终对接手段。

## 1. 四路形态总览

| 形态 | 对端 | 方向 | 实现包 | 凭据/配置来源 |
|------|------|------|--------|---------------|
| 形态① | 院内质控系统 REST 接口 | 读 + 写 | `internal/adapter/qcsystem` | `QC_SYSTEM_BASE_URL` / `QC_SYSTEM_TOKEN` |
| 形态② | 科室回报投递目录（xlsx/csv） | 读 | `internal/adapter/inbox` | `QC_INBOX_DIR` |
| 形态③ | 院内只读数据库视图 | 读 | `internal/adapter/sqldata` | `QC_SQL_DSN` / `QC_SQL_DRIVER` / `QC_SQL_QUERY_TIMEOUT_SECONDS` |
| 形态④ | 集成平台事件推送 | 收 | `internal/adapter/webhook` | `QC_WEBHOOK_SECRET` / `QC_WEBHOOK_ENABLED` |

模型调用走唯一出口 `internal/gateway`（OpenAI-compatible），不与上述四路混用。所有配置都从环境变量读取，产品代码不内置默认端点、默认 DSN 或硬编码令牌。

## 2. 四路统一内部结构映射

四路来源最终都归一到 `internal/model` 的统一结构，后续状态机、判定与导出只依赖内部结构：

| 来源 | 归一目标 | 关键归一动作 |
|------|----------|--------------|
| 形态① 检查单定义 | `model.InspectionTask` | snake_case/camelCase 字段兼容；null/空串/缺字段归一为零值；检查项按复合键 `batch_no + task_id` 归并 |
| 形态① 结论写回 | `model.Finding` → 回执 `model.Receipt` | 出站按字段白名单组装；回执号与幂等键绑定；重放直接返回既有回执 |
| 形态② 定义表 | `model.InspectionTask` | 一行=一个检查项；脏行进 `DirtyRow`（带文件名+行号）；多版本取最大并告警 |
| 形态② 回报表 | `inbox.ReportRow` | 编码探测（BOM/UTF-8/GB18030/GBK/UTF-16）；生僻字逐字符往返；脏行/缺列清单；失败文件入待人工处理队列 |
| 形态③ SQL 视图 | `sqldata.Result{Columns, Rows}` | 只接受单条 SELECT/WITH；列改名报「缺失列 + 实际可用列」；值按字符串归一（nil→空串、[]byte→string、time→RFC3339） |
| 形态④ 事件推送 | `model.TaskEvent` | HMAC 验签 + 时间戳窗口 + 事件 ID 去重；按 seq+occurred_at 重排；缺字段入不可处理队列；幂等键由内容指纹派生 |
| 网关结构化输出 | `model.ModelMeta` + 结论结构 | 每次调用记录 model/base_url host/prompt_hash/schema_hash/latency_ms/retry_count/result_status |

统一约束：结论一律先落 `ReviewPending`（待人工确认），模型与规则都不得直接写回或推进状态；审计链只增不改。

## 3. 形态①：院内质控系统 REST 接口

### 3.1 端点与鉴权

| 方法 | 路径 | 用途 |
|------|------|------|
| GET | `/api/v1/inspection-tasks?batch_no=<批次号>` | 读检查单定义 |
| POST | `/api/v1/inspection-results` | 写回检查结论 |
| PATCH | `/api/v1/inspection-tasks/{task_id}/status` | 写回检查单状态 |

所有请求头：

```
Authorization: Bearer $QC_SYSTEM_TOKEN
Accept: application/json
Content-Type: application/json        # 仅写请求
Idempotency-Key: <sha256 幂等键>        # 仅写请求
```

`$QC_SYSTEM_BASE_URL` 为对端根地址（如院内正式域名），由部署方注入；未配置时出站客户端返回 `QC_CONFIG_MISSING`，不发起任何请求。

### 3.2 分页

支持两种分页，按对端能力选择：

- **页码**：请求 `page`（从 1 起）与 `page_size`；响应 `has_more` 或 `total` 判定是否继续。
- **游标**：请求 `limit` 与 `cursor`；响应 `next_cursor` 非空且游标前进时继续。
- **自动**：先按页码请求第一页；响应带 `next_cursor` 时切到游标分页。

响应对象兼容 `items` / `tasks`，字段兼容 `snake_case` / `camelCase`；`null`、空串、缺失字段一律归一为零值，不抛错、不整批丢弃。

### 3.3 写回请求体（逐字段白名单）

`POST /api/v1/inspection-results`：

```json
{
  "batch_no": "B2026-12",
  "task_id": "T001",
  "revision": 3,
  "idempotency_key": "<sha256(B2026-12|T001|3)>",
  "findings": [
    {
      "finding_id": "F0001",
      "batch_no": "B2026-12",
      "task_id": "T001",
      "check_item_code": "C01",
      "defect_type": "记录缺失",
      "quote": "未见责任人签字",
      "clause_ref": "6.2",
      "clause_basis": "本院质控条款库 v3",
      "catalog_version": "v3",
      "evidence_refs": ["ev/2026/12/001"],
      "evidence_lines": [12, 18]
    }
  ]
}
```

白名单规则（缺一即拒，报出具体字段路径）：

1. `findings` 五项必填：`finding_id`、`batch_no`、`task_id`、`check_item_code`、`defect_type`。
2. `evidence_refs` 非空，且每个引用非空。
3. 只允许上列字段出站；内部字段（`review_status`、`confirmed_by`、`model_meta`、`receipt_id` 等）不得进入请求体。

`PATCH /api/v1/inspection-tasks/{task_id}/status`：

```json
{"status": "已关闭", "idempotency_key": "<sha256(batch|task|revision)>"}
```

### 3.4 响应与回执

写回成功响应示例：

```json
{"receipt_id": "RC-2026-000123"}
```

回执号写入 `model.Receipt.ReceiptID`，并与 `IdempotencyKey` 绑定；对端未返回 `receipt_id` 时以幂等键兜底。仓储由总集成通过 `qcsystem.ReceiptSink` 接口注入。

### 3.5 错误码

| 错误码 | 触发 | 处理 |
|--------|------|------|
| `QC_CONFIG_MISSING` | 缺 base_url/token | 不发起请求，提示配置 |
| `QC_BATCH_NOT_FOUND` | GET 批次返回 404 | 文案固定为「该批次在本系统不存在」 |
| `QC_UNAUTHORIZED` | 401/403 | 标记只读，仅读本地缓存，不清空数据 |
| `QC_NOT_FOUND` | 其它 404 | 提示对端资源不存在 |
| `QC_RATE_LIMITED` | 429 | 指数退避重试 |
| `QC_SERVER_ERROR` | 5xx | 指数退避重试 |
| `QC_TIMEOUT` | 请求超时 | 指数退避重试；离线不清空本地数据 |
| `QC_UNREACHABLE` | 连接失败/不可达 | 指数退避重试；离线不清空本地数据 |
| `QC_VALIDATION` | 出站请求体校验失败 | 报出缺失字段路径 |
| `QC_BAD_RESPONSE` | 响应不合法或其它 4xx | 不重试 |
| `QC_SINK_ERROR` | 回执/任务写回本地仓储失败 | 提示集成层检查仓储 |

离线语义：`LoadTasks` 只在成功后才 `Upsert` 到本地仓储；失败时不调用任何清空/覆盖接口，本地数据原样保留。

## 4. 幂等键算法

写回幂等键（同时作为 HTTP 头 `Idempotency-Key` 的值）：

```
IdempotencyKey(batch_no, task_id, revision) = hex(sha256(batch_no + "|" + task_id + "|" + revision))
```

- 同一批次、同一任务、同一修订版本永远得到同一个键。
- 重放时先按幂等键查既有回执：命中则直接返回原回执，不再发第二次写请求、不产生第二条结论。
- 分隔竖线为 ASCII `|`（0x7C），revision 为十进制整数字符串。

事件级幂等键（形态④）：由 `batch_no|task_id|topic|occurred_at(UTC,RFC3339)|fingerprint` 的 sha256 派生；未给 fingerprint 时用 payload 键排序后的规范化串。内容相同的重复投递得到同一个键，因此「重复回报」只推进一次状态。

## 5. 形态③：只读数据库视图

### 5.1 连接配置

- `QC_SQL_DSN`：必须显式配置（如只读账号的 `host=... dbname=...`），**产品默认不连任何本地库**。
- `QC_SQL_DRIVER`：驱动名，默认 `sqlite`（已内嵌 modernc sqlite，不引厂商 SDK）。
- `QC_SQL_QUERY_TIMEOUT_SECONDS`：查询超时，默认 10 秒。

### 5.2 只读约束

执行入口 `QueryReadonly(ctx, query, expectedColumns)` 只接受**单条 SELECT / WITH**：

- 写语句（INSERT/UPDATE/DELETE/DROP/CREATE/ALTER/PRAGMA/WITH…INSERT 等）一律拦截为 `SQL_WRITE_BLOCKED`。
- 分号分隔的多语句一律拦截为 `SQL_MULTI_STATEMENT`（末尾单个分号允许）。
- 注释与字符串字面量里的关键字/分号不参与语句结构判定。

### 5.3 字段映射表（SQL 视图 → 内部结构）

| SQL 视图列（建议） | 内部结构 | 说明 |
|--------------------|----------|------|
| `batch_no` | `InspectionTask.BatchNo` / `Finding.BatchNo` | 批次命名空间 |
| `task_id` | `InspectionTask.TaskID` / `Finding.TaskID` | 与批次组成复合键 |
| `check_item_code` | `Finding.CheckItemCode` | 检查项编码 |
| `defect_type` | `Finding.DefectType` | 缺陷类别 |
| `quote` | `Finding.Quote` | 原话引用 |
| `evidence_ref` / `evidence_refs` | `Finding.EvidenceRefs` | 证据引用 |
| `clause_ref` | `Finding.ClauseRef` | 条款出处 |
| `catalog_version` | `Finding.CatalogVersion` | 口径版本 |
| `status` | `InspectionTask` 状态输入 | 只读取，不写回 |

列改名时返回 `SQL_MISSING_COLUMN`，错误中同时给出**缺失列名**与**实际可用列名**，便于对端核对视图定义。

### 5.4 错误码

| 错误码 | 触发 | 与别的错误的区别 |
|--------|------|------------------|
| `SQL_CONFIG_MISSING` | 未配置 DSN | 默认关闭，不连本地库 |
| `SQL_WRITE_BLOCKED` | 写语句 | 语句白名单拦截，未触达数据库 |
| `SQL_MULTI_STATEMENT` | 多语句 | 同上 |
| `SQL_PERMISSION_DENIED` | 只读账号无权限 | 网络通但被拒绝，区别于不可达 |
| `SQL_UNREACHABLE` | 网络不通/连接失败 | 与无权限分码 |
| `SQL_TIMEOUT` | 查询超时 | 超时可配 |
| `SQL_MISSING_COLUMN` | 必需列缺失 | 列出缺失列与实际列 |
| `SQL_QUERY_ERROR` | 其它查询/扫描错误 | 兜底 |

## 6. 形态④：集成平台事件推送

### 6.1 验签与防重放

- 默认关闭：只有 `QC_WEBHOOK_ENABLED=true` 且配置 `QC_WEBHOOK_SECRET` 才监听。
- 请求头：`X-QC-Timestamp`（Unix 秒）、`X-QC-Signature`（`sha256=<hex>` 或纯 hex）。
- 签名内容：`<unix秒>.<原始请求体>`，算法 HMAC-SHA256：
  `hex(HMAC_SHA256(secret, timestamp + "." + body))`。
- 时间戳窗口默认 5 分钟（可用 `QC_WEBHOOK_TIMESTAMP_WINDOW_SECONDS` 配置），超出即视为重放。

### 6.2 字段映射表（事件 JSON → model.TaskEvent）

| 事件字段 | 内部结构 | 必需 | 说明 |
|----------|----------|------|------|
| `event_id` | `TaskEvent.EventID` | 是 | 去重键；重复投递直接幂等成功，不再推进 |
| `seq` | `TaskEvent.Seq` | 是 | 重排主键，配合 `occurred_at` 处理乱序 |
| `topic` | `TaskEvent.Topic` | 是 | 须映射到引擎白名单 topic，未知进不可处理队列 |
| `batch_no` | `TaskEvent.BatchNo` | 是 | 批次命名空间 |
| `task_id` | `TaskEvent.TaskID` | 是 | 与批次组成复合键 |
| `occurred_at` | `TaskEvent.OccurredAt` | 是 | 重排次键 |
| `revision` | `TaskEvent.Revision` | 否 | 版本 |
| `fingerprint` | `TaskEvent.Fingerprint` | 否 | 内容指纹，决定事件幂等键 |
| `payload` | `TaskEvent.Payload` | 否 | 附加键值 |

缺字段不丢弃：连同原始报文进入「不可处理事件」队列，并记安全事件；补正后可重新投递。

### 6.3 错误码与安全事件

| 错误码 | 触发 | HTTP | 安全事件类型 |
|--------|------|------|--------------|
| `WH_DISABLED` | 未显式启用 | 503 | — |
| `WH_CONFIG_MISSING` | 启用但缺密钥 | 配置阶段 | — |
| `WH_SIGNATURE_INVALID` | HMAC 不符 | 401 | `signature_invalid` |
| `WH_TIMESTAMP_SKEW` | 时间戳超窗/非法 | 401 | `replay_rejected` |
| `WH_DUPLICATE` | 事件 ID 重复 | 202（幂等成功） | `duplicate` |
| `WH_UNPROCESSABLE` | 字段缺失 | 422 | `unprocessable` |
| `WH_BAD_BODY` | JSON 非法/仓储失败 | 400 | — |

安全事件通过 `webhook.SecuritySink` 接口注入审计链，只增不改。

## 7. 模型网关契约（唯一出口）

- 配置：`OPENAI_BASE_URL` / `OPENAI_API_KEY` / `OPENAI_MODEL` / `OPENAI_TIMEOUT_SECONDS` / `OPENAI_MAX_RETRIES` / `OPENAI_CONNECT_TIMEOUT_SECONDS`。
- 缺 base_url 或 model：返回 `GW_CONFIG_MISSING`，运行在**规则模式**——不产出结论、不推进状态、不写回；恢复后可补跑且靠幂等键不重复。
- 端点：`POST {OPENAI_BASE_URL}/v1/chat/completions`，`Authorization: Bearer $OPENAI_API_KEY`（密钥可选注入）。
- 请求体包含 `model`、`messages`、`response_format`（`json_schema` + `schema`）、顶层 `schema`、`max_tokens`。
- 响应取 `choices[0].message.content`，按 JSON Schema 校验；不合法重试 1 次后降级 `result_status=schema_error`。
- 429/5xx 指数退避；其余 4xx 不重试；连接失败立即降级 `unreachable`；连接超时 `connect_timeout` 与总超时 `timeout` 分码。
- 每次调用通过 `gateway.TraceSink` 记录 `model/base_url host/prompt_hash/schema_hash/latency_ms/retry_count/result_status`。
- `result_status=ok` 且结论非空时 `ShouldAdvance()` 才为真，否则不得推进状态。

## 8. 示例报文（真实对接）

检查单定义读取（真实请求）：

```
GET /api/v1/inspection-tasks?batch_no=B2026-12&page=1&page_size=100 HTTP/1.1
Host: <院内质控系统正式域名>
Authorization: Bearer <QC_SYSTEM_TOKEN>
Accept: application/json
```

事件推送（真实请求）：

```
POST /internal/inspection-events HTTP/1.1
Host: <本系统正式域名>
X-QC-Timestamp: 1764583260
X-QC-Signature: sha256=<HMAC_SHA256(secret, "1764583260.<body>")>
Content-Type: application/json

{"event_id":"E001","seq":1,"topic":"/inspection/report","batch_no":"B2026-12","task_id":"T001","occurred_at":"2026-12-01T10:00:00Z","revision":1}
```

上述示例中的域名均为部署时注入的正式地址；测试替身仅在 `*_test.go` 中出现，不作为对接方式。
