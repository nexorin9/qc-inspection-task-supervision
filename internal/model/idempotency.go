package model

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"time"
)

// IdempotencyKey 是写回幂等键：sha256(batch_no|task_id|revision)。
//
// 同一批次同一张单的同一次执行（revision 相同）永远得到同一个键，
// 因此重放只会命中既有结果并返回既有回执号，不会产生第二份结论。
// 该值同时作为出站请求头 Idempotency-Key 的取值。
func IdempotencyKey(batchNo, taskID string, revision int) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%d", batchNo, taskID, revision)))
	return hex.EncodeToString(sum[:])
}

// EventIdempotencyKey 是事件级幂等键：内容相同的重复投递必须得到同一个键，
// 使「重复回报」被识别为同一次投递而不是第二次推进。
//
// 指纹优先取事件的 Fingerprint（事件语义内容）；未给定时回落到 payload 的
// 规范化串（键排序后拼接），保证与 payload 顺序无关。
func EventIdempotencyKey(ev TaskEvent) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s|%s|%s|%s|", ev.BatchNo, ev.TaskID, ev.Topic, ev.OccurredAt.UTC().Format(time.RFC3339))
	if ev.Fingerprint != "" {
		b.WriteString(ev.Fingerprint)
	} else {
		keys := make([]string, 0, len(ev.Payload))
		for k := range ev.Payload {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(&b, "%s=%s;", k, ev.Payload[k])
		}
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}
