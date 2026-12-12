package engine

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"qc-inspection-task-supervision/internal/model"
)

// LogEntry 是带源文件行号的事件日志条目。
type LogEntry struct {
	Line  int
	Event model.TaskEvent
}

// IntegrityIssue 是事件日志完整性问题，带行号与事件 id 便于定位。
type IntegrityIssue struct {
	Line    int
	EventID string
	Code    string
	Message string
}

func (i IntegrityIssue) String() string {
	return fmt.Sprintf("第 %d 行 · 事件 %s · %s：%s", i.Line, i.EventID, i.Code, i.Message)
}

// 完整性校验稳定错误码。
const (
	IssueSeqNotContinuous = "SEQ_NOT_CONTINUOUS"
	IssueTimeInversion    = "TIME_INVERSION"
	IssueDuplicateIdemKey = "IDEMPOTENCY_DUPLICATE"
	IssueInvalidTopic     = "TOPIC_INVALID"
)

// ParseLog 逐行解析 JSON 事件日志，保留原始行号；空行忽略。
func ParseLog(data []byte) ([]LogEntry, error) {
	var out []LogEntry
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 0, 4096), 8*1024*1024)
	line := 0
	for scanner.Scan() {
		line++
		raw := strings.TrimSpace(scanner.Text())
		if raw == "" {
			continue
		}
		var ev model.TaskEvent
		if err := json.Unmarshal([]byte(raw), &ev); err != nil {
			return nil, fmt.Errorf("事件日志第 %d 行解析失败：%w", line, err)
		}
		out = append(out, LogEntry{Line: line, Event: ev})
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// ValidateLog 校验四项：seq 连续、时间单调、幂等键唯一、topic 合法。
func ValidateLog(entries []LogEntry) []IntegrityIssue {
	var issues []IntegrityIssue
	seenKeys := map[string]int{}
	lastSeq := map[string]int{}
	lastTime := map[string]time.Time{}

	add := func(e LogEntry, code, msg string) {
		issues = append(issues, IntegrityIssue{
			Line: e.Line, EventID: e.Event.EventID, Code: code, Message: msg,
		})
	}

	for _, entry := range entries {
		ev := entry.Event
		key := ev.BatchNo + "|" + ev.TaskID

		if ev.IdempotencyKey != "" {
			if firstLine, dup := seenKeys[ev.IdempotencyKey]; dup {
				add(entry, IssueDuplicateIdemKey,
					fmt.Sprintf("幂等键与第 %d 行事件重复", firstLine))
			} else {
				seenKeys[ev.IdempotencyKey] = entry.Line
			}
		}
		if GetTopic(ev) == TopicUnknown {
			add(entry, IssueInvalidTopic, fmt.Sprintf("topic %q 非法", ev.Topic))
		}
		if prev, ok := lastSeq[key]; ok {
			if ev.Seq != prev+1 {
				add(entry, IssueSeqNotContinuous,
					fmt.Sprintf("序号应连续为 %d，实际 %d", prev+1, ev.Seq))
			}
		} else if ev.Seq != 1 {
			add(entry, IssueSeqNotContinuous, fmt.Sprintf("首个序号应为 1，实际 %d", ev.Seq))
		}
		if prev, ok := lastTime[key]; ok && ev.OccurredAt.Before(prev) {
			add(entry, IssueTimeInversion,
				fmt.Sprintf("发生时间早于前一事件 %s", prev.Format(time.RFC3339)))
		}
		lastSeq[key] = ev.Seq
		lastTime[key] = ev.OccurredAt
	}
	return issues
}

// Replay 走同一套事件总线与状态机重放日志，返回终态表与完整性问题。
//
// 重放只调用 Engine.Apply，不写回 QC 系统、不生成回执、不做任何出站请求。
func Replay(e *Engine, entries []LogEntry) ([]TaskState, []IntegrityIssue) {
	issues := ValidateLog(entries)
	for _, entry := range entries {
		// 重放与在线推进同路径；校验问题只报告，不私自改写事件。
		_ = e.Apply(entry.Event)
	}
	return e.TaskStates(), issues
}

// ReplayFile 从文件读取事件日志并重放。
func ReplayFile(e *Engine, path string) ([]TaskState, []IntegrityIssue, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	entries, err := ParseLog(data)
	if err != nil {
		return nil, nil, err
	}
	states, issues := Replay(e, entries)
	return states, issues, nil
}
