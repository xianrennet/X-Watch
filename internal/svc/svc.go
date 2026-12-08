// Package svc 提供「一键注册为系统服务」与「卸载自身」的跨平台实现。
// Linux 使用 systemd 单元，Windows 使用计划任务（开机启动、SYSTEM 权限）。
// Author: xianrennet@qq.com
package svc

import (
	"path/filepath"
	"strings"
)

// Spec 描述一个待注册/卸载服务的程序。
type Spec struct {
	Name     string   // Linux systemd 单元名（不含 .service），如 x-watch-agent
	Display  string   // 服务描述
	Exe      string   // 可执行文件绝对路径
	Args     []string // 启动参数（不含 -install-service / -uninstall）
	Dir      string   // 工作目录（Linux WorkingDirectory）
	WinTask  string   // Windows 计划任务名，如 XWatchAgent
	DataDir  string   // 数据/安装目录（仅在专用目录时随卸载清理）
	Extra    []string // 卸载时一并删除的额外文件（idfile、日志等）
	Watchdog bool     // 是否以 ‑watchdog 模式（守护进程）启动：崩溃自动重启
}

// launchArgs 返回实际写入服务的启动参数：需要守护时在最前面加 -watchdog，
// 由程序自身作为守护进程拉起并监控真正的业务子进程。
// systemd / procd 本身已具备自动重启能力，不重复套一层（见各平台实现）。
func launchArgs(s Spec) []string {
	if !s.Watchdog {
		return s.Args
	}
	return append([]string{"-watchdog"}, s.Args...)
}

// Healthy 判断平台是否支持服务注册（容器等环境可能无 systemd）。
func Healthy() bool { return platformOK() }

// safeDataDir 判断数据目录是否可用于删除（禁止根目录、盘符根、相对当前目录等危险路径）。
func safeDataDir(d string) bool {
	d = strings.TrimSpace(d)
	switch d {
	case "", ".", "..", "/", `\`, "~":
		return false
	}
	if len(d) == 2 && d[1] == ':' { // C:
		return false
	}
	if len(d) == 3 && d[1] == ':' && (d[2] == '/' || d[2] == '\\') { // C:\  C:/
		return false
	}
	return len(d) > 3
}

// safeAppDir 判断目录是否可以整目录递归删除。
// 只有自身或其父目录名称为 x-watch* 的专用安装/数据目录才允许，
// 避免 -idfile / -data 指向家目录等位置时误删无关文件。
func safeAppDir(d string) bool {
	if !safeDataDir(d) {
		return false
	}
	clean := filepath.Clean(d)
	if hasXPrefix(filepath.Base(clean)) {
		return true
	}
	return hasXPrefix(filepath.Base(filepath.Dir(clean)))
}

func hasXPrefix(name string) bool {
	n := strings.ToLower(name)
	return strings.HasPrefix(n, "x-watch") || strings.HasPrefix(n, "xwatch")
}
