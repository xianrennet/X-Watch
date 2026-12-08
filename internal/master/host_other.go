//go:build !linux && !windows

package master

// 其它平台（macOS / BSD 等）只提供基础标识，资源使用率留空由前端显示「—」。

import (
	"runtime"
	"time"
)

func hostOS() (string, string)               { return runtime.GOOS, "" }
func hostCPUModel() string                   { return runtime.GOARCH }
func hostMemory() (uint64, uint64)           { return 0, 0 }
func hostDisk() (uint64, uint64)             { return 0, 0 }
func hostCPUPercent(d time.Duration) float64 { return 0 }
func hostLoad() string                       { return "" }
func hostUptimeSec() uint64                  { return 0 }
func hostNetBytes() (uint64, uint64, uint64) { return 0, 0, 0 }
