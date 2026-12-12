package export

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"sort"
	"time"
)

// zipEpoch 是重写 zip 条目时使用的固定修改时间（UTC，zip 的 2 秒粒度足够）。
var zipEpoch = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

// stabilizeZip 把 src 里的 xlsx zip 条目按名字排序、统一时间戳后写到 dst。
//
// 除时间戳与条目顺序外不改任何内容：解压后的 XML 与 excelize 原样一致。
func stabilizeZip(src []byte, dst io.Writer) error {
	zr, err := zip.NewReader(bytes.NewReader(src), int64(len(src)))
	if err != nil {
		return fmt.Errorf("读取 xlsx zip 失败：%w", err)
	}
	entries := make([]*zip.File, 0, len(zr.File))
	entries = append(entries, zr.File...)
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })

	zw := zip.NewWriter(dst)
	for _, entry := range entries {
		h := &zip.FileHeader{
			Name:   entry.Name,
			Method: entry.Method,
		}
		h.SetModTime(zipEpoch)
		w, err := zw.CreateHeader(h)
		if err != nil {
			_ = zw.Close()
			return err
		}
		r, err := entry.Open()
		if err != nil {
			_ = zw.Close()
			return err
		}
		if _, err := io.Copy(w, r); err != nil {
			_ = r.Close()
			_ = zw.Close()
			return err
		}
		_ = r.Close()
	}
	return zw.Close()
}
