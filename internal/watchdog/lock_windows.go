//go:build windows

package watchdog

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

var (
	wKernel32         = syscall.NewLazyDLL("kernel32.dll")
	wProcCreateMutexW = wKernel32.NewProc("CreateMutexW")
)

const wErrorAlreadyExists = 183

// acquire 用命名互斥量实现单实例：进程退出（含崩溃）后内核自动释放，不会留下僵尸锁。
// 不加 Global\ 前缀，避免非管理员账号没有 SeCreateGlobalPrivilege 时创建失败；
// 计划任务以 SYSTEM 身份运行，本身只有一个会话，Local 语义已足够。
func acquire(name, _ string) (func(), bool, error) {
	obj := "x-watch-watchdog-" + name
	p, err := syscall.UTF16PtrFromString(obj)
	if err != nil {
		return nil, false, err
	}
	h, _, callErr := wProcCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(p)))
	if h == 0 {
		return nil, false, fmt.Errorf("CreateMutexW: %v", callErr)
	}
	if errno, ok := callErr.(syscall.Errno); ok && errno == wErrorAlreadyExists {
		_ = syscall.CloseHandle(syscall.Handle(h))
		return nil, false, nil
	}
	return func() { _ = syscall.CloseHandle(syscall.Handle(h)) }, true, nil
}

// terminate 结束子进程（Windows 没有可用的优雅中断信号，直接终止）。
func terminate(p *os.Process) error {
	return p.Kill()
}

// lockPath 仅用于日志排查：Windows 下没有锁文件。
func lockPath(name, dir string) string {
	return filepath.Join(dir, "."+name+".watchdog.lock")
}
