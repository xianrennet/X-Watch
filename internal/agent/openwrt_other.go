//go:build !linux

package agent

// 非 Linux 平台不存在 OpenWrt，提供空实现保证 probe / selfinstall 等通用代码可编译。
func isOpenWrt() bool { return false }
