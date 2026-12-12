package inbox

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
)

// 编码探测结果。
const (
	EncodingUTF8    = "UTF-8"
	EncodingGB18030 = "GB18030"
	EncodingUTF16LE = "UTF-16LE"
	EncodingUTF16BE = "UTF-16BE"
	EncodingUnknown = "UNKNOWN"
)

// DetectEncoding 探测文本编码。
//
// 院内投递目录里的文件编码不统一：Excel 导出多为 UTF-8，科室用 Excel
// 另存的 CSV 常是 GB18030（GBK 是其子集，含生僻字），少数老系统是 UTF-16。
// 探测顺序：BOM → 严格 UTF-8 → GB18030 往返启发式；都不成立时显式报错，
// 不猜着解码，避免把生僻字解成乱码后再流到判定里。
func DetectEncoding(data []byte) (string, error) {
	if len(data) >= 3 && bytes.Equal(data[:3], []byte{0xEF, 0xBB, 0xBF}) {
		return EncodingUTF8, nil
	}
	if len(data) >= 2 {
		if data[0] == 0xFF && data[1] == 0xFE {
			return EncodingUTF16LE, nil
		}
		if data[0] == 0xFE && data[1] == 0xFF {
			return EncodingUTF16BE, nil
		}
	}
	if utf8.Valid(data) {
		return EncodingUTF8, nil
	}
	// GB18030（含 GBK）：解码再编码，字节级往返一致才认定。
	dec := simplifiedchinese.GB18030.NewDecoder()
	decoded, err := dec.Bytes(data)
	if err != nil {
		return EncodingUnknown, fmt.Errorf("编码无法识别，需指定 GB18030/GBK/UTF-8：%w", err)
	}
	enc := simplifiedchinese.GB18030.NewEncoder()
	reencoded, err := enc.Bytes(decoded)
	if err != nil || !bytes.Equal(reencoded, data) {
		return EncodingUnknown, fmt.Errorf("编码无法识别，需指定 GB18030/GBK/UTF-8（往返不一致）")
	}
	return EncodingGB18030, nil
}

// DecodeText 探测并按探测结果解码，返回 (文本, 编码, 错误)。
func DecodeText(data []byte) (string, string, error) {
	enc, err := DetectEncoding(data)
	if err != nil {
		return "", EncodingUnknown, err
	}
	switch enc {
	case EncodingUTF8:
		if len(data) >= 3 && bytes.Equal(data[:3], []byte{0xEF, 0xBB, 0xBF}) {
			data = data[3:]
		}
		return string(data), EncodingUTF8, nil
	case EncodingUTF16LE, EncodingUTF16BE:
		body := data[2:]
		if len(body)%2 != 0 {
			return "", enc, fmt.Errorf("UTF-16 数据长度不是偶数")
		}
		u16 := make([]uint16, 0, len(body)/2)
		for i := 0; i < len(body); i += 2 {
			if enc == EncodingUTF16LE {
				u16 = append(u16, binary.LittleEndian.Uint16(body[i:i+2]))
			} else {
				u16 = append(u16, binary.BigEndian.Uint16(body[i:i+2]))
			}
		}
		return string(utf16.Decode(u16)), enc, nil
	case EncodingGB18030:
		decoded, err := simplifiedchinese.GB18030.NewDecoder().Bytes(data)
		if err != nil {
			return "", enc, err
		}
		return string(decoded), EncodingGB18030, nil
	default:
		return "", enc, fmt.Errorf("不支持的编码 %s", enc)
	}
}

// decodeText 保留既有内部调用点，行为与 DecodeText 一致。
func decodeText(data []byte) (string, string, error) { return DecodeText(data) }

// VerifyRoundTrip 逐字符验证文本在给定编码下能无损往返。
// 生僻字（如「㙇」「𠮷」）GB18030 可表示，GBK 不能；这里按编码器的真实
// 编码结果判断，任一字符往返不一致就明确指出该字符，不让乱码流入判定。
func VerifyRoundTrip(text, enc string) error {
	var encFn, decFn interface {
		Bytes([]byte) ([]byte, error)
	}
	switch enc {
	case EncodingGB18030:
		encFn = simplifiedchinese.GB18030.NewEncoder()
		decFn = simplifiedchinese.GB18030.NewDecoder()
	case EncodingUTF8:
		for i, r := range text {
			if r == utf8.RuneError {
				return fmt.Errorf("第 %d 个字符不是合法 UTF-8", i)
			}
		}
		return nil
	default:
		return nil // UTF-16 等由 DecodeText 的 BOM 路径直接保证。
	}
	for i, r := range text {
		orig := string(r)
		b, err := encFn.Bytes([]byte(orig))
		if err != nil {
			return fmt.Errorf("第 %d 个字符 %q 无法按 %s 编码：%w", i, r, enc, err)
		}
		back, err := decFn.Bytes(b)
		if err != nil || string(back) != orig {
			return fmt.Errorf("第 %d 个字符 %q 在 %s 下无法无损往返", i, r, enc)
		}
	}
	return nil
}
