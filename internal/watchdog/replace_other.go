//go:build !windows

package watchdog

import (
	"fmt"
	"os"
	"path/filepath"
)

// ReplaceRunningExe 用新文件替换可执行文件。
// Unix 上 rename 覆盖正在运行的二进制是安全的（旧 inode 仍然有效），
// 因此这一步无需改名，替换后直接退出即可由守护进程拉起新版本。
func ReplaceRunningExe(exe, newPath string) error {
	if err := os.Rename(newPath, exe); err != nil {
		return fmt.Errorf("替换程序文件失败: %w", err)
	}
	return nil
}

// CleanupStale 清理升级残留（.old 镜像与下载中的 .new）。
func CleanupStale(exe string) {
	if matches, err := filepath.Glob(exe + OldSuffix + "*"); err == nil {
		for _, p := range matches {
			_ = os.Remove(p)
		}
	}
	_ = os.Remove(exe + NewSuffix)
	_ = os.Remove(exe + NewSuffix + ".part")
}

// DeleteOnReboot 在 Unix 上不需要（删除运行中文件本身是合法的）。
func DeleteOnReboot(string) {}
