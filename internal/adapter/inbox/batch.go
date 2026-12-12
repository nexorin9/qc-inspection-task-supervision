package inbox

import (
	"encoding/csv"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// loadReportCSVInBatches 流式分批解析超大 CSV。
// 每读满 batchSize 条数据行就交给与整次解析共用的 buildReportRows，
// 并传入全局行号偏移，因此结果与 LoadReports 的整次解析严格相等，
// 但不会一次性把全部记录表留在内存里。
func loadReportCSVInBatches(path string, batchSize int) ([]ReportRow, []DirtyRow, error) {
	if batchSize <= 0 {
		batchSize = 500
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("读取 %s 失败：%w", filepath.Base(path), err)
	}
	text, encoding, err := decodeText(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("%s：%w", filepath.Base(path), err)
	}
	if err := VerifyRoundTrip(text, encoding); err != nil {
		return nil, nil, fmt.Errorf("%s 生僻字校验失败：%w", filepath.Base(path), err)
	}

	name := filepath.Base(path)
	reader := csv.NewReader(strings.NewReader(text))
	header, err := reader.Read()
	if err != nil {
		if err == io.EOF {
			return nil, nil, fmt.Errorf("%s 没有数据行", name)
		}
		return nil, nil, fmt.Errorf("%s 解析失败：%w", name, err)
	}

	var rows []ReportRow
	var dirty []DirtyRow
	batch := make([][]string, 0, batchSize+1)
	batch = append(batch, header)
	batchStartLine := 2 // 当前批次首条数据行在原文件里的行号

	flush := func() error {
		if len(batch) <= 1 {
			return nil
		}
		r, d, err := buildReportRows(batch, name, encoding, batchStartLine)
		if err != nil {
			return err
		}
		rows = append(rows, r...)
		dirty = append(dirty, d...)
		batchStartLine += len(batch) - 1 // 推进到下一批次的全局行号
		batch = batch[:1]                // 保留表头，复用底层数组
		return nil
	}

	for {
		rec, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("%s 解析失败：%w", name, err)
		}
		batch = append(batch, rec)
		if len(batch)-1 >= batchSize {
			if err := flush(); err != nil {
				return nil, nil, err
			}
		}
	}
	if err := flush(); err != nil {
		return nil, nil, err
	}
	return rows, dirty, nil
}

// LoadReportsBatched 是 LoadReports 的「超大文件分批解析」版本。
// batchSize 为每个批次的数据行数；结果与 LoadReports 相同。
func LoadReportsBatched(dir string, batchSize int) (*LoadedReports, error) {
	return LoadReportsWithOptions(dir, batchSize)
}
