package inbox

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// QuarantinedFile 是一个读取失败、进入「待人工处理」队列的文件。
type QuarantinedFile struct {
	File   string `json:"file"`
	Reason string `json:"reason"`
}

var versionPattern = regexp.MustCompile(`(?i)[-_ ]?v([0-9]+)(?:\.[0-9]+)*(?:\D|$)`)

// fileVersion 从文件名解析版本号（...-v1.csv → "v1"）。
func fileVersion(name string) string {
	m := versionPattern.FindStringSubmatch(name)
	if len(m) < 2 {
		return ""
	}
	return "v" + m[1]
}

// versionNumber 取版本里的数值，便于按数值取最大而不是字典序。
func versionNumber(v string) int {
	if m := versionPattern.FindStringSubmatch(v); len(m) >= 2 {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	// 口径版本可能是「2026.1」「第3版」等形式：回落取首个数字串。
	if m := regexp.MustCompile(`[0-9]+`).FindString(v); m != "" {
		n, _ := strconv.Atoi(m)
		return n
	}
	return 0
}

// MaxVersion 从若干版本号里取数值最大者。
func MaxVersion(versions []string) string {
	best := ""
	bestN := -1
	for _, v := range versions {
		if n := versionNumber(v); n > bestN {
			best, bestN = v, n
		}
	}
	return best
}

// WarnOnMultipleVersions 在出现多个版本号时给出告警：取最大版本并提示人工复核。
func WarnOnMultipleVersions(versions map[string]bool) string {
	list := make([]string, 0, len(versions))
	for v := range versions {
		if v != "" {
			list = append(list, v)
		}
	}
	if len(list) <= 1 {
		return ""
	}
	sort.Slice(list, func(i, j int) bool { return versionNumber(list[i]) < versionNumber(list[j]) })
	return fmt.Sprintf("检测到多个版本号（%s），已取最大版本 %s 参与判定，其余版本请人工复核",
		strings.Join(list, "、"), MaxVersion(list))
}
