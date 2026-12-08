//go:build !windows

package svc

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const unitDir = "/etc/systemd/system"

// isESXiHost 检测 VMware ESXi：VMkernel 上 /etc/vmware-release 与 esxcli 必定存在。
func isESXiHost() bool {
	for _, p := range []string{"/etc/vmware-release", "/etc/vmware/esx.conf", "/usr/bin/esxcli"} {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

// isOpenWrtHost 检测 OpenWrt：/etc/openwrt_release 是官方发行标识，或 procd + /etc/rc.common 同时存在。
func isOpenWrtHost() bool {
	if _, err := os.Stat("/etc/openwrt_release"); err == nil {
		return true
	}
	if _, err := os.Stat("/etc/rc.common"); err == nil {
		if _, err2 := os.Stat("/sbin/procd"); err2 == nil {
			return true
		}
	}
	return false
}

// initSystem 检测本机服务管理器：esxi / openwrt(procd) / systemd / openrc / none。
// 顺序很重要：ESXi 与 OpenWrt 都没有 systemctl，必须先判定。
func initSystem() string {
	if isESXiHost() {
		return "esxi"
	}
	if isOpenWrtHost() {
		return "openwrt"
	}
	if _, err := exec.LookPath("systemctl"); err == nil {
		return "systemd"
	}
	if _, err := exec.LookPath("rc-service"); err == nil {
		return "openrc"
	}
	return "none"
}

func platformOK() bool {
	return initSystem() != "none"
}

func run(name string, args ...string) error {
	c := exec.Command(name, args...)
	c.Stdout, c.Stderr = os.Stdout, os.Stderr
	return c.Run()
}

// shellQuote 单引号包裹并转义内部单引号，避免 token / URL 中的特殊字符被 shell 展开。
func shellQuote(v string) string {
	return "'" + strings.ReplaceAll(v, "'", `'\''`) + "'"
}

// Install 按 init 系统注册服务：ESXi SysV / OpenWrt procd / systemd 单元 / OpenRC init.d 脚本。
func Install(s Spec) error {
	init := initSystem()
	if init == "none" {
		return fmt.Errorf("未检测到受支持的服务管理器（systemd / OpenRC / procd / ESXi chkconfig），容器环境请用 nohup/supervisor 方式运行")
	}
	if init == "esxi" {
		return installESXi(s)
	}
	if init == "openwrt" {
		return installOpenWrt(s)
	}
	exeLine := strconv.Quote(s.Exe)
	for _, a := range s.Args {
		exeLine += " " + strconv.Quote(a)
	}
	if init == "openrc" {
		// Alpine / OpenRC：command_background 没有 respawn，靠 -watchdog 自带守护
		var b strings.Builder
		b.WriteString("#!/sbin/openrc-run\n")
		b.WriteString("name=\"" + s.Display + "\"\n")
		b.WriteString("description=\"" + s.Display + " (monitor node)\"\n")
		b.WriteString("command=" + strconv.Quote(s.Exe) + "\n")
		b.WriteString("command_args=\"")
		parts := []string{}
		for _, a := range launchArgs(s) {
			parts = append(parts, strconv.Quote(a))
		}
		b.WriteString(strings.Join(parts, " ") + "\"\n")
		b.WriteString("pidfile=\"/run/" + s.Name + ".pid\"\n")
		b.WriteString("command_background=\"yes\"\n")
		b.WriteString("depend() {\n  need net\n}\n")
		unit := filepath.Join("/etc/init.d", s.Name)
		if err := os.WriteFile(unit, []byte(b.String()), 0o755); err != nil {
			return fmt.Errorf("写入 %s 失败（需 root）: %w", unit, err)
		}
		if err := run("rc-update", "add", s.Name, "default"); err != nil {
			return fmt.Errorf("rc-update add 失败: %w", err)
		}
		if err := run("rc-service", s.Name, "start"); err != nil {
			return fmt.Errorf("rc-service start 失败: %w", err)
		}
		return nil
	}
	// systemd
	var b strings.Builder
	b.WriteString("[Unit]\n")
	b.WriteString("Description=" + s.Display + "\n")
	b.WriteString("After=network-online.target\nWants=network-online.target\n\n")
	b.WriteString("[Service]\nType=simple\n")
	if s.Dir != "" {
		b.WriteString("WorkingDirectory=" + s.Dir + "\n")
	}
	b.WriteString("ExecStart=" + exeLine + "\n")
	// systemd 自身就是守护进程（Restart=always），不再叠加 -watchdog，避免两层重启互相打断。
	b.WriteString("Restart=always\nRestartSec=5\n\n")
	b.WriteString("[Install]\nWantedBy=multi-user.target\n")

	unit := filepath.Join(unitDir, s.Name+".service")
	if err := os.WriteFile(unit, []byte(b.String()), 0o644); err != nil {
		return fmt.Errorf("写入 %s 失败（需 root）: %w", unit, err)
	}
	if err := run("systemctl", "daemon-reload"); err != nil {
		return fmt.Errorf("systemctl daemon-reload 失败: %w", err)
	}
	if err := run("systemctl", "enable", "--now", s.Name); err != nil {
		return fmt.Errorf("systemctl enable --now 失败: %w", err)
	}
	return nil
}

// installESXi 在 VMware ESXi 上注册 SysV init 服务（chkconfig 管理开机自启）。
// ESXi 没有 systemd / OpenRC；/etc/init.d 与 chkconfig 是官方支持的自启方式。
func installESXi(s Spec) error {
	// ESXi 的 SysV 脚本只负责启动一次，没有 respawn，因此用 -watchdog 自带守护。
	argStr := ""
	for _, a := range launchArgs(s) {
		argStr += " " + shellQuote(a)
	}
	pid := "/var/run/" + s.Name + ".pid"
	log := "/var/log/" + s.Name + ".log"
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	b.WriteString("### BEGIN INIT INFO\n")
	b.WriteString("# Provides:          " + s.Name + "\n")
	b.WriteString("# Required-Start:    $network\n")
	b.WriteString("# Default-Start:     3 5\n")
	b.WriteString("# Default-Stop:      0 6\n")
	b.WriteString("# Short-Description: " + s.Display + "\n")
	b.WriteString("### END INIT INFO\n")
	b.WriteString("PID=" + shellQuote(pid) + "\n")
	b.WriteString("LOG=" + shellQuote(log) + "\n")
	b.WriteString("running() { [ -f \"$PID\" ] && kill -0 \"$(cat \"$PID\")\" 2>/dev/null; }\n")
	b.WriteString("case \"$1\" in\n")
	b.WriteString("  start)\n")
	b.WriteString("    if running; then echo \"x-watch-agent already running\"; exit 0; fi\n")
	b.WriteString("    nohup " + shellQuote(s.Exe) + argStr + " >\"$LOG\" 2>&1 &\n")
	b.WriteString("    echo $! >\"$PID\"\n")
	b.WriteString("    echo \"x-watch-agent started\"\n")
	b.WriteString("    ;;\n")
	b.WriteString("  stop)\n")
	b.WriteString("    if running; then kill \"$(cat \"$PID\")\" 2>/dev/null; fi\n")
	b.WriteString("    rm -f \"$PID\"\n")
	b.WriteString("    echo \"x-watch-agent stopped\"\n")
	b.WriteString("    ;;\n")
	b.WriteString("  restart)\n")
	b.WriteString("    \"$0\" stop; sleep 1; \"$0\" start\n")
	b.WriteString("    ;;\n")
	b.WriteString("  status)\n")
	b.WriteString("    if running; then echo \"x-watch-agent running\"; else echo \"x-watch-agent stopped\"; exit 1; fi\n")
	b.WriteString("    ;;\n")
	b.WriteString("  *) echo \"Usage: $0 {start|stop|restart|status}\"; exit 1 ;;\n")
	b.WriteString("esac\n")

	unit := filepath.Join("/etc/init.d", s.Name)
	if err := os.WriteFile(unit, []byte(b.String()), 0o755); err != nil {
		return fmt.Errorf("写入 %s 失败（需 root）: %w", unit, err)
	}
	if _, err := exec.LookPath("chkconfig"); err == nil {
		_ = run("chkconfig", "--add", s.Name)
		_ = run("chkconfig", s.Name, "on")
	}
	return run(unit, "start")
}

// installOpenWrt 在 OpenWrt 上注册 procd 服务（/etc/init.d + enable）。
// procd 的 respawn 等价于 systemd 的 Restart=always；stdout/stderr 交给 logread，
// 避免往 flash 写日志文件（路由器 flash 有擦写寿命）。
func installOpenWrt(s Spec) error {
	args := ""
	for _, a := range s.Args {
		args += " " + shellQuote(a)
	}
	var b strings.Builder
	b.WriteString("#!/bin/sh /etc/rc.common\n")
	b.WriteString("# X-Watch Agent (OpenWrt procd)\n")
	b.WriteString("START=99\nSTOP=10\nUSE_PROCD=1\n\n")
	b.WriteString("start_service() {\n")
	b.WriteString("  procd_open_instance\n")
	b.WriteString("  procd_set_param command " + shellQuote(s.Exe) + args + "\n")
	b.WriteString("  procd_set_param respawn 3600 5 5\n")
	b.WriteString("  procd_set_param stdout 1\n")
	b.WriteString("  procd_set_param stderr 1\n")
	b.WriteString("  procd_close_instance\n")
	b.WriteString("}\n")

	unit := filepath.Join("/etc/init.d", s.Name)
	if err := os.WriteFile(unit, []byte(b.String()), 0o755); err != nil {
		return fmt.Errorf("写入 %s 失败（需 root）: %w", unit, err)
	}
	if err := run(unit, "enable"); err != nil {
		return fmt.Errorf("enable 失败: %w", err)
	}
	if err := run(unit, "start"); err != nil {
		return fmt.Errorf("start 失败: %w", err)
	}
	return nil
}

// Uninstall 停止并删除 systemd 单元与程序文件（purge=true 时连同数据目录）。
//
// 顺序是唯一的关键点：本进程就在 systemd 的 cgroup 里，任何 stop/restart 都会把自己杀掉，
// 因此「删二进制 → 删数据 → 摘除单元」全部在本进程内同步完成，最后一步才 stop。
// Linux 上删除正在运行的可执行文件是安全的（inode 仍然有效）。
func Uninstall(s Spec, purge bool) error {
	systemdUnit := filepath.Join(unitDir, s.Name+".service")
	initUnit := filepath.Join("/etc/init.d", s.Name)

	if s.Exe != "" {
		if err := os.Remove(s.Exe); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("删除 %s 失败（需 root）: %w", s.Exe, err)
		}
	}
	for _, f := range s.Extra {
		if strings.TrimSpace(f) != "" {
			_ = os.Remove(f)
		}
	}
	if purge && safeAppDir(s.DataDir) {
		_ = os.RemoveAll(s.DataDir)
	}
	// 同时清理各服务管理器的痕迹（无论当前用哪种），避免残留。
	_ = run("systemctl", "disable", s.Name)
	_ = os.Remove(systemdUnit)
	_ = run("systemctl", "daemon-reload")
	_ = run("rc-update", "del", s.Name, "default")
	if isESXiHost() {
		_ = run("chkconfig", "--del", s.Name)
		if pidData, err := os.ReadFile("/var/run/" + s.Name + ".pid"); err == nil {
			if pid := strings.TrimSpace(string(pidData)); pid != "" {
				_ = exec.Command("kill", pid).Run()
			}
		}
		_ = os.Remove("/var/run/" + s.Name + ".pid")
		_ = os.Remove("/var/log/" + s.Name + ".log")
	}
	openwrt := isOpenWrtHost()
	if openwrt {
		_ = run(initUnit, "disable") // 摘除 /etc/rc.d/S99* 软链，保证开机不再自启
		// procd 的 stop 会终止本进程（服务实例），故用独立会话的后台脚本延迟执行，
		// 顺带删掉 init 脚本；否则 procd 会因 respawn 反复拉起已被删除的程序。
		stopOpenWrtService(initUnit)
	} else {
		_ = os.Remove(initUnit)
	}
	// 最后停止：会终止本进程，之后不能再有清理动作
	_ = run("systemctl", "stop", s.Name)
	_ = run("rc-service", s.Name, "stop")
	return nil
}

// stopOpenWrtService 延迟 1 秒停止 procd 服务并清理 init 脚本。
// 用 setsid 脱离当前会话，避免被 procd 的 stop 一并终止。
func stopOpenWrtService(unit string) {
	script := "sleep 1; " + shellQuote(unit) + " stop >/dev/null 2>&1; rm -f " + shellQuote(unit)
	c := exec.Command("/bin/sh", "-c", "setsid /bin/sh -c "+shellQuote(script)+" >/dev/null 2>&1 &")
	c.Stdout, c.Stderr = nil, nil
	_ = c.Run()
}
