//go:build !windows

package agent

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"x-watch/internal/common"
	"x-watch/internal/watchdog"
)

// runDetached 以独立会话（setsid）在后台执行命令，使其不随本进程退出而终止。
func runDetached(script string) error {
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
	return cmd.Start()
}

// shQuote 单引号安全包裹。
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// selfPath 当前可执行文件绝对路径。
func selfPath() string {
	if p, err := os.Executable(); err == nil {
		if r, e2 := filepath.EvalSymlinks(p); e2 == nil {
			return r
		}
		return p
	}
	return "/usr/local/bin/x-watch-agent"
}

// selfArgs 手动启动时用于重启的原始参数（systemd 管理时无需使用）。
func (a *Agent) selfArgs() string {
	args := []string{"-master", shQuote(a.cfg.MasterURL), "-token", shQuote(common.EncryptSecret(a.cfg.Token)), "-idfile", shQuote(a.cfg.IDFile)}
	if a.cfg.ConfigPath != "" {
		args = append(args, "-config", shQuote(a.cfg.ConfigPath))
	}
	if a.cfg.Name != "" {
		args = append(args, "-name", shQuote(a.cfg.Name))
	}
	if a.cfg.AdvertiseIP != "" {
		args = append(args, "-ip", shQuote(a.cfg.AdvertiseIP))
	}
	return strings.Join(args, " ")
}

// doUpgrade 下载新版本 → 进程内原子替换二进制 → 退出交由 systemd 自动重启。
//
// 关键点：setsid 只脱离会话，不脱离 cgroup。旧实现把 mv 放进 setsid 后台脚本，
// Agent 退出后 systemd 停止单元时会连脚本一起杀掉（KillMode=control-group），
// sleep/mv 根本来不及执行，节点带着旧版本被拉起，升级看起来"不生效"。
// Linux 允许替换正在运行的二进制文件，因此直接在本进程内 rename 完成替换最可靠；
// 退出后 systemd（Restart=always）必然以新二进制重启。手动运行（无 systemd）时
// 由后台脚本兜底拉起新版本。
func (a *Agent) doUpgrade() {
	exe := selfPath()
	newPath := exe + ".new"
	log.Printf("[agent] 收到重装指令，以主控版本为准（不比较本地版本），下载 %s", a.agentDownloadURL())
	if err := downloadTo(a.agentDownloadURL(), newPath); err != nil {
		log.Printf("[agent] 升级失败（下载）: %v", err)
		_ = os.Remove(newPath)
		return
	}
	if err := os.Chmod(newPath, 0o755); err != nil {
		log.Printf("[agent] 升级失败（chmod）: %v", err)
		_ = os.Remove(newPath)
		return
	}
	if err := os.Rename(newPath, exe); err != nil {
		log.Printf("[agent] 升级失败（替换）: %v", err)
		_ = os.Remove(newPath)
		return
	}
	if watchdog.Supervised() {
		// 守护进程托管：换完镜像直接退出即可，无需自己发起 restart（否则会与守护进程各拉起一个实例）。
		log.Printf("[agent] 新版本已替换完成，退出等待守护进程拉起…")
		os.Exit(0)
	}
	log.Printf("[agent] 新版本已替换完成，退出等待重启…")
	// systemd / OpenRC / OpenWrt procd / ESXi SysV 管理时：restart 请求发出即生效（新二进制启动）；
	// 脚本自身被服务停止杀掉也无妨，二进制已替换完成，Restart / respawn 会兜底。
	// /etc/init.d/x-watch-agent restart 同时覆盖 ESXi SysV 与 OpenWrt（rc.common 自带 restart）。
	// 无服务管理器（手动运行）：延时拉起新版本，sleep 给旧进程留出退出时间。
	_ = runDetached(fmt.Sprintf(
		"systemctl restart x-watch-agent 2>/dev/null || rc-service x-watch-agent restart 2>/dev/null || /etc/init.d/x-watch-agent restart 2>/dev/null || (sleep 1; nohup %s %s >/dev/null 2>&1 &)",
		shQuote(exe), a.selfArgs()))
	os.Exit(0)
}
