//go:build !windows

package watchdog

import (
	"os"
	"path/filepath"
	"syscall"
)

// acquire 用 flock 实现单实例：守护进程退出后文件锁自动释放。
// 锁文件放在程序目录（专用安装目录），避免 /tmp 被清理后残留状态。
func acquire(name, dir string) (func(), bool, error) {
	path := lockPath(name, dir)
	if dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, false, err
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if err == syscall.EWOULDBLOCK {
			return nil, false, nil
		}
		return nil, false, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, true, nil
}

// terminate 先发 SIGTERM 让子进程优雅退出（它会落盘配置、关闭连接）。
func terminate(p *os.Process) error {
	return p.Signal(syscall.SIGTERM)
}

// lockPath 单实例锁文件路径。
func lockPath(name, dir string) string {
	if dir == "" {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "."+name+".watchdog.lock")
}
