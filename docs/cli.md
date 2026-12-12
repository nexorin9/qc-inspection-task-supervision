# 命令行速查

命令行入口是同一套内核的运维与排障通道。日常使用以桌面窗口为主；没有 WebView 的机器可用下列子命令完成跑批、排障与导出。

## 通用约定

- 时间统一按东八区解释；固定 `--now` 可复现同一份台账。
- 所有外部凭据只从环境变量读取，详见 `.env.example`。
- 输出目录默认 `out/`；该目录属于运行期产物，不随源码发布。

## `replay`：读批次与回报，重放状态机

```bash
go run ./cmd/qc-supervisor replay --batch 示例批次 \
  --fixtures tests/fixtures/batch --now 2026-11-21T09:00:00+08:00
```

生成 `verdicts.csv` / `tasks.csv` / `audit.csv` / `dirty-rows.csv`。同一固定输入下四份台账逐字节一致。

## `serve`：起本机单页服务

```bash
go run ./cmd/qc-supervisor serve --addr 127.0.0.1:0
```

只监听回环地址，供桌面窗口内嵌 WebView 加载；不对外开端口。

## `export`：导出《本批督查进度表》

```bash
go run ./cmd/qc-supervisor export --batch 示例批次 --out out/progress.xlsx
```

导出行至少包含批次号、检查单号、科室、状态、超期天数、条款出处与回执号。

## `submit`：人工确认后幂等写回

```bash
go run ./cmd/qc-supervisor submit --batch 示例批次 --task ZD-示例-01 --operator E1024
```

写回前执行 G2 硬校验；缺证据行号、操作人、提交时间或条款出处即拒写。同一 `batch_no + task_id + revision` 重复提交返回同一回执号。

## `bench`：金标准对拍与 benchmark

```bash
go run ./cmd/qc-supervisor bench --gold tests/gold/index.json --reports reports
```

输出 `gold-matrix.json` / `gold-matrix.md` / `gold-errors.md` / `bench-supervision.md`。金标准与压力集物理隔离，压力集不参与准确率声称。

## `doctor`：环境自检

```bash
go run ./cmd/qc-supervisor doctor
```

逐项检查条款库、本地状态库、出站配置与模型配置；缺模型配置时明确显示「规则模式」。

## `gen-demo`：离线生成演示批次与压力集

```bash
go run ./scripts/gen_demo_batch.go
```

固定随机种子，产出 `examples/demo-batch/` 与 `tests/stress/`；不写 `tests/gold/`，重复执行产物逐字节一致。
