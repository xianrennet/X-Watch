//go:build !linux && !windows

package agent

// 其他平台（darwin 等）仅提供基础信息兜底。

import (
	"runtime"

	"x-watch/internal/common"
)

func collectSysInfo() *common.SysInfo {
	return &common.SysInfo{Arch: runtime.GOARCH, OSName: runtime.GOOS, Procs: -1}
}

// collectHardwareExt 非 Linux/Windows 平台不支持硬件扩展指标，留空。
func collectHardwareExt(*common.SysInfo) {}
