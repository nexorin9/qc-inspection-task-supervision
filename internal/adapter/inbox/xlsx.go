// Package inbox 读院内投递目录里的检查单定义与科室回报（文件投递形态）。
//
// 现场形态：两行表头 + 合并单元格 + 空值 + 脏行 + 混合编码。
// 本包负责把这些「像真的一样」的表读成统一内部结构，
// 脏行不丢弃而是带行号报出来，缺列报缺哪几列而不是整批丢掉。
package inbox

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/xuri/excelize/v2"

	"qc-inspection-task-supervision/internal/model"
)

// DirtyRow 是一条被跳过的脏行，带文件与行号以便回溯。
type DirtyRow = model.DirtyRow

// sheetTable 是一张已解析的表：表头列名 + 数据行。
type sheetTable struct {
	File   string
	Header map[string]int // 列名 → 列序号
	Rows   [][]string     // 数据行（0 基）
	// HeaderLine 是表头在原文件里的行号（1 基），数据行号 = HeaderLine + 1 + i。
	HeaderLine int
}

// openSheet 打开工作簿的第一个工作表并按原始值取行。
func openSheet(path string) ([][]string, error) {
	f, err := excelize.OpenFile(path)
	if err != nil {
		return nil, fmt.Errorf("打开 %s 失败：%w", filepath.Base(path), err)
	}
	defer f.Close()

	list := f.GetSheetList()
	if len(list) == 0 {
		return nil, fmt.Errorf("%s 没有工作表", filepath.Base(path))
	}
	rows, err := f.GetRows(list[0], excelize.Options{RawCellValue: true})
	if err != nil {
		return nil, fmt.Errorf("读取 %s 失败：%w", filepath.Base(path), err)
	}
	return rows, nil
}

// findHeader 找到表头行：包含 keyHeader 的那一行（院内导出表前面常有
// 批次横幅行与合并的分组表头行，表头本身在第二层）。
func findHeader(rows [][]string, keyHeader string) (int, error) {
	for i, row := range rows {
		for _, cell := range row {
			if strings.TrimSpace(cell) == keyHeader {
				return i, nil
			}
		}
	}
	return -1, fmt.Errorf("表里找不到表头列「%s」", keyHeader)
}

// parseTable 解析出表头列映射与数据行。
func parseTable(path string, keyHeader string) (*sheetTable, error) {
	rows, err := openSheet(path)
	if err != nil {
		return nil, err
	}
	hi, err := findHeader(rows, keyHeader)
	if err != nil {
		return nil, fmt.Errorf("%s：%w", filepath.Base(path), err)
	}
	header := make(map[string]int)
	for c, cell := range rows[hi] {
		name := strings.TrimSpace(cell)
		if name == "" {
			continue
		}
		if _, dup := header[name]; dup {
			continue
		}
		header[name] = c
	}
	t := &sheetTable{File: filepath.Base(path), Header: header, HeaderLine: hi + 1}
	for i := hi + 1; i < len(rows); i++ {
		t.Rows = append(t.Rows, rows[i])
	}
	return t, nil
}

// cell 取某行某列的值（越界按空串处理）。
func (t *sheetTable) cell(row []string, col int) string {
	if col < 0 || col >= len(row) {
		return ""
	}
	return strings.TrimSpace(row[col])
}

// hasColumn 判断表里是否有某列。
func (t *sheetTable) hasColumn(name string) bool {
	_, ok := t.Header[name]
	return ok
}

// missingColumns 返回表里缺失的列名清单。
func (t *sheetTable) missingColumns(required []string) []string {
	var missing []string
	for _, c := range required {
		if !t.hasColumn(c) {
			missing = append(missing, c)
		}
	}
	return missing
}

// lineOf 返回数据行在原文件里的行号（1 基）。
func (t *sheetTable) lineOf(index int) int {
	return t.HeaderLine + 1 + index
}

// isBlankRow 判断一行是否整行为空。
func isBlankRow(row []string) bool {
	for _, c := range row {
		if strings.TrimSpace(c) != "" {
			return false
		}
	}
	return true
}

// splitList 把顿号/逗号/分号分隔的清单拆成数组。
func splitList(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	fields := strings.FieldsFunc(s, func(r rune) bool {
		return r == '、' || r == ',' || r == '，' || r == ';' || r == '；' || r == '|'
	})
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if v := strings.TrimSpace(f); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// cnLocation 是院内业务时间的统一时区。
var cnLocation = time.FixedZone("CST", 8*3600)

// parseTime 解析院内常见的时间写法。
func parseTime(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, fmt.Errorf("时间为空")
	}
	layouts := []string{
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
		"2006/01/02 15:04:05",
		"2006/01/02 15:04",
		"2006-01-02",
		"2006/01/02",
	}
	for _, l := range layouts {
		if v, err := time.ParseInLocation(l, s, cnLocation); err == nil {
			return v, nil
		}
	}
	return time.Time{}, fmt.Errorf("无法解析时间 %q", s)
}

// fileExists 判断路径是否存在。
func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}
