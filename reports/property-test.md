# 引擎属性测试报告

## 固定参数

- 测试入口：`internal/engine/property_test.go` 的 `TestProperty`
- 固定随机种子：`20261121`（`math/rand.NewSource`）
- 轮数：`2000` 条随机事件序列
- 每轮事件数：`6` 个随机 topic（派发 / 回报 / 回报 / 复核 / 关闭 / 撤回 / 逾期），
  另以 1/4 概率插入一次完全相同的重投；每轮还有一条跨批次同编号事件。
- 复现命令：

```bash
cd qc-inspection-task-supervision
go test ./internal/engine -run TestProperty -count=1 -v
```

种子写死，失败可原样重放；属性测试不依赖真实时钟（另有 `TestPropertyFixedClock` 固定判定时点验证逾期天数可复现）。

## 五个不变量

1. **终态互斥**：不存在「状态推进」审计把已关闭翻转为已逾期；每张单的终态标记不超过一个。
2. **状态只能经事件推进**：同一事件序列分别喂给两个独立 Engine，成功次数相同，终态逐字段相等。
3. **同幂等键只产一份结果**：成功推进次数与「状态推进」审计条数严格相等（重复投递不产生第二条）。
4. **跨批次同编号互不影响**：乙批次只收到自己那条派发事件，终态停留在已派发且回报数为 0。
5. **审计条数只增不减且四要素齐备**：每步之后审计长度单调不减；每条审计含人员、时间、内容、前后状态。

## 运行结果

`go test ./internal/engine/...` 全绿，含 `TestProperty` 的 2000 轮与 `TestPropertyFixedClock` 的 100 次固定时钟复现。
