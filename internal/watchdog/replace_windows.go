//go:build windows

package watchdog

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
	"unsafe"
)

var wProcMoveFileExW = wKernel32.NewProc("MoveFileExW")

const moveFileDelayUntilReboot = 0x4

// ReplaceRunningExe 用 newPath 替换正在运行的可执行文件。
//
// Windows 不允许覆盖正在运行的镜像，但允许给运行中的 exe 改名，所以走经典的两步：
// 自身 rename 成 .old → 新文件 rename 到原路径 → .old 登记「重启后删除」。
// 该函数由被守护的 Agent 在进程内调用，完成后直接退出，守护进程会拉起新镜像。
func ReplaceRunningExe(exe, newPath string) error {
	old := exe + OldSuffix
	// 上一次升级的 .old 可能仍被仍在运行的旧守护进程占用，删不掉就换个唯一名字，
	// 否则改名会因为目标已存在而失败，导致升级卡死。
	if err := os.Remove(old); err != nil {
		old = fmt.Sprintf("%s%s.%d", exe, OldSuffix, time.Now().UnixNano())
	}

	if err := os.Rename(exe, old); err != nil {
		return fmt.Errorf("重命名运行中的程序失败: %w", err)
	}
	if err := os.Rename(newPath, exe); err != nil {
		// 回滚：把旧镜像改回去，保持节点可用（升级下次再试）
		_ = os.Rename(old, exe)
		return fmt.Errorf("新版本就位失败: %w", err)
	}
	DeleteOnReboot(old) // 本进程仍在使用该镜像，退出后才能删，登记重启清理兜底
	return nil
}

// CleanupStale 清理上一次自升级留下的旧镜像与半截下载文件。
func CleanupStale(exe string) {
	// .old 与 .old.<时间戳>：能删就删，删不掉（仍被旧守护进程占用）登记重启清理。
	if matches, err := filepath.Glob(exe + OldSuffix + "*"); err == nil {
		for _, p := range matches {
			if err := os.Remove(p); err != nil {
				DeleteOnReboot(p)
			}
		}
	}
	// .new 是下载中的半成品：进程重新启动时一定没被使用，直接丢弃，
	// 免得下次升级把过期文件当成新版本换上去。
	_ = os.Remove(exe + NewSuffix)
	_ = os.Remove(exe + NewSuffix + ".part")
}

// DeleteOnReboot 登记「系统重启时删除」，用于清理仍被占用的旧镜像。
func DeleteOnReboot(path string) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return
	}
	_, _, _ = wProcMoveFileExW.Call(uintptr(unsafe.Pointer(p)), 0, uintptr(moveFileDelayUntilReboot))
}
