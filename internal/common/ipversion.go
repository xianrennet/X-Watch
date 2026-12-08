package common

import "strings"

// 拨测地址族。空串表示自动（由目标字面量与系统解析决定），兼容旧任务。
const (
	IPVersionAuto = ""
	IPVersionIPv4 = "ipv4"
	IPVersionIPv6 = "ipv6"
)

// NormalizeIPVersion 把前端 / API 传入的地址族写法统一为 ipv4 / ipv6 / 空串。
// 接受 "4"/"v4"/"ipv4"、"6"/"v6"/"ipv6" 与 "auto"，其余一律按自动处理。
func NormalizeIPVersion(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "4", "v4", "ipv4":
		return IPVersionIPv4
	case "6", "v6", "ipv6":
		return IPVersionIPv6
	default:
		return IPVersionAuto
	}
}
