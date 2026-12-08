//go:build windows

package agent

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"x-watch/internal/watchdog"
)

// runDetached 以隐藏窗口 + 独立进程执行命令，不随本进程退出而终止。
func runDetached(script string) error {
	cmd := exec.Command("cmd", "/c", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x00000008} // DETACHED_PROCESS
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
	return cmd.Start()
}

// selfPath 当前可执行文件绝对路径。
func selfPath() string {
	if p, err := os.Executable(); err == nil {
		return p
	}
	return `C:\x-watch\x-watch-agent.exe`
}

// origArgs 当前进程的启动参数（用于手动运行时按原参数重启），已做引号包裹。
func origArgs() string {
	var out []string
	for _, a := range os.Args[1:] {
		if strings.ContainsAny(a, " \t\"") {
			out = append(out, `"`+strings.ReplaceAll(a, `"`, `\"`)+`"`)
			continue
		}
		out = append(out, a)
	}
	return strings.Join(out, " ")
}

// doUpgrade 下载新版本 → 替换 exe → 退出等待重启。
//
// 守护进程托管时（服务安装的默认形态）：直接在本进程内换掉自己的镜像再退出，
// 由守护进程拉起新版本。运行中的镜像无法被外部脚本覆盖，原来的后台 bat
// 在「守护进程 + 子进程」模型下必然失败，所以这两条路径必须分开走。
//
// 手动运行（无守护进程）：沿用后台 bat —— 分离进程没有控制台，`timeout` 会
// 立即失败（等于不等待），这里用 ping 计时；同时「重试 move 直到成功」，
// 成功即说明旧进程已退出、文件已解锁。
func (a *Agent) doUpgrade() {
	exe := selfPath()
	newPath := exe + ".new"
	log.Printf("[agent] 收到重装指令，以主控版本为准（不比较本地版本），下载 %s", a.agentDownloadURL())
	if err := downloadTo(a.agentDownloadURL(), newPath); err != nil {
		log.Printf("[agent] 升级失败（下载）: %v", err)
		_ = os.Remove(newPath)
		return
	}

	if watchdog.Supervised() {
		if err := watchdog.ReplaceRunningExe(exe, newPath); err != nil {
			log.Printf("[agent] 升级失败（替换）: %v", err)
			_ = os.Remove(newPath)
			return
		}
		log.Printf("[agent] 新版本已就位，退出等待守护进程拉起…")
		os.Exit(0)
	}

	var b string
	b += "@echo off\r\n"
	b += "for /l %%i in (1,1,40) do (\r\n"
	b += fmt.Sprintf("  move /y \"%s\" \"%s\" >nul 2>&1\r\n", newPath, exe)
	b += fmt.Sprintf("  if not exist \"%s\" goto run\r\n", newPath)
	b += "  ping -n 2 127.0.0.1 >nul\r\n"
	b += ")\r\n"
	b += ":run\r\n"
	b += "ping -n 2 127.0.0.1 >nul\r\n"
	b += "schtasks /Run /TN XWatchAgent >nul 2>&1\r\n"
	// 非计划任务启动（手动运行）时按原参数重新拉起
	b += fmt.Sprintf("if errorlevel 1 start \"\" \"%s\" %s\r\n", exe, origArgs())
	b += "start /b \"\" cmd /c del /f /q \"%~f0\" >nul 2>&1\r\n"

	bat := filepath.Join(os.TempDir(), fmt.Sprintf("x-watch-upgrade-%d.bat", time.Now().UnixNano()))
	if err := os.WriteFile(bat, []byte(b), 0o600); err != nil {
		log.Printf("[agent] 升级失败（写脚本）: %v", err)
		return
	}
	if err := runDetached(bat); err != nil {
		log.Printf("[agent] 升级失败（替换）: %v", err)
		return
	}
	log.Printf("[agent] 新版本已就绪，正在重启…")
	os.Exit(0)
}
