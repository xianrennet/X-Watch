package master

import (
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/transform"
)

// toUTF8 把可能以 GBK/GB18030 编码传入的文本转成 UTF-8。
//
// 场景：Windows CMD、部分 SSH 客户端或旧版终端按 GBK 传参时，
// 节点名等中文字段会是一串无效 UTF-8 字节，直接入库会在页面上显示为乱码。
// 已是合法 UTF-8 时原样返回；转换失败则剔除非法字节，避免污染 JSON 输出。
func toUTF8(s string) string {
	if s == "" || utf8.ValidString(s) {
		return s
	}
	if out, _, err := transform.String(simplifiedchinese.GBK.NewDecoder(), s); err == nil && utf8.ValidString(out) {
		return out
	}
	if out, _, err := transform.String(simplifiedchinese.GB18030.NewDecoder(), s); err == nil && utf8.ValidString(out) {
		return out
	}
	return strings.ToValidUTF8(s, "")
}
