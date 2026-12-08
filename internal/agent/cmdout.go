// Package agent 命令输出编码处理。
package agent

import (
	"runtime"

	"golang.org/x/text/encoding/simplifiedchinese"
)

// decodeOutput 将子进程输出统一转为 UTF-8。
// 中文 Windows 的控制台命令（ping/pathping）输出为 GBK 编码，直接存储会乱码。
func decodeOutput(b []byte) string {
	if runtime.GOOS != "windows" {
		return string(b)
	}
	out, err := simplifiedchinese.GBK.NewDecoder().Bytes(b)
	if err != nil {
		return string(b)
	}
	return string(out)
}
