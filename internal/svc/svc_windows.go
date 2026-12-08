//go:build windows

package svc

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

func platformOK() bool { return true }

func run(name string, args ...string) error {
	c := exec.Command(name, args...)
	c.Stdout, c.Stderr = os.Stdout, os.Stderr
	return c.Run()
}

// psQuote 生成 PowerShell 单引号字面量（内部单引号需写成两个）。
func psQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// Install 注册开机启动的计划任务（SYSTEM 权限）并立即运行。
//
// 用 PowerShell 的 Register-ScheduledTask 而不是 schtasks，是为了能设置三项关键策略：
//   - RestartCount/RestartInterval：任务异常退出（含被系统回收）后 1 分钟自动重跑
//   - ExecutionTimeLimit=0：不限运行时长（schtasks 默认 72 小时后强杀）
//   - MultipleInstances=IgnoreNew：不会重复启动第二个实例
//
// 任务动作带 -watchdog：程序自身作为守护进程，秒级拉起并监控真正的业务进程，
// 进程崩溃后不必等计划任务的最小重启间隔。
//
// PowerShell 不可用（极端精简系统）时回退到 schtasks 的旧实现。
func Install(s Spec) error {
	task := s.WinTask
	if task == "" {
		task = s.Name
	}
	args := launchArgs(s)

	if err := registerTaskPS(task, s.Exe, args, s.Dir); err == nil {
		// 重装 / 升级场景：旧实例可能仍在运行，先停掉再启动，否则新动作（带 -watchdog）
		// 不会生效——计划任务默认 IgnoreNew，正在运行的实例会一直挡着。
		q := psQuote(task)
		script := "$s = (Get-ScheduledTask -TaskName " + q + ").State; " +
			"if ($s -eq 'Running') { Stop-ScheduledTask -TaskName " + q + "; Start-Sleep -Seconds 1 }; " +
			"Start-ScheduledTask -TaskName " + q
		if err := runPSCmd(script); err != nil {
			return fmt.Errorf("启动计划任务失败: %w", err)
		}
		return nil
	}

	// 回退：schtasks（无失败重启策略，但仍能开机自启）
	tr := `"` + s.Exe + `"`
	if len(args) > 0 {
		tr += " " + strings.Join(args, " ")
	}
	if err := run("schtasks", "/Create", "/TN", task, "/TR", tr, "/SC", "ONSTART", "/RU", "SYSTEM", "/RL", "HIGHEST", "/F"); err != nil {
		return fmt.Errorf("创建计划任务失败（需管理员权限）: %w", err)
	}
	if err := run("schtasks", "/Run", "/TN", task); err != nil {
		return fmt.Errorf("启动计划任务失败: %w", err)
	}
	return nil
}

// registerTaskPS 用 PowerShell 注册带「失败自动重启」的开机任务。
func registerTaskPS(task, exe string, args []string, dir string) error {
	script := buildTaskScript(task, exe, args, dir)
	f := filepath.Join(os.TempDir(), fmt.Sprintf("x-watch-task-%d.ps1", time.Now().UnixNano()))
	// PowerShell 5.1 对无 BOM 的 UTF-8 按 ANSI 解析，中文路径会乱码，这里写 BOM。
	if err := os.WriteFile(f, append([]byte{0xEF, 0xBB, 0xBF}, []byte(script)...), 0o600); err != nil {
		return err
	}
	defer os.Remove(f)
	return runPSFile(f)
}

// buildTaskScript 生成注册脚本。抽成独立函数便于单元测试校验转义。
func buildTaskScript(task, exe string, args []string, dir string) string {
	argLine := ""
	for i, a := range args {
		if i > 0 {
			argLine += " "
		}
		if strings.ContainsAny(a, " \t\"") || a == "" {
			argLine += `"` + strings.ReplaceAll(a, `"`, `\"`) + `"`
			continue
		}
		argLine += a
	}
	var b strings.Builder
	b.WriteString("$ErrorActionPreference = 'Stop'\r\n")
	b.WriteString("$exe = " + psQuote(exe) + "\r\n")
	b.WriteString("$argLine = " + psQuote(argLine) + "\r\n")
	b.WriteString("$dir = " + psQuote(dir) + "\r\n")
	b.WriteString("$act = New-ScheduledTaskAction -Execute $exe -Argument $argLine")
	if dir != "" {
		b.WriteString(" -WorkingDirectory $dir")
	}
	b.WriteString("\r\n")
	b.WriteString("$trg = New-ScheduledTaskTrigger -AtStartup\r\n")
	// 关键：设置对象必须显式用 -Settings 传给 Register-ScheduledTask，
	// 否则这些策略不会落盘（任务仍是默认 72 小时强杀 + 失败不重启）。
	b.WriteString("try {\r\n")
	b.WriteString("  $set = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries " +
		"-StartWhenAvailable -MultipleInstances IgnoreNew -ExecutionTimeLimit ([TimeSpan]::Zero) " +
		"-RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1)\r\n")
	b.WriteString("} catch {\r\n")
	b.WriteString("  $set = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries " +
		"-StartWhenAvailable -MultipleInstances IgnoreNew\r\n")
	b.WriteString("}\r\n")
	b.WriteString("Register-ScheduledTask -TaskName " + psQuote(task) +
		" -Action $act -Trigger $trg -Settings $set -User 'SYSTEM' -RunLevel Highest -Force | Out-Null\r\n")
	return b.String()
}

// runPSFile 执行 PowerShell 脚本文件（-File 方式，避免命令行转义问题）。
func runPSFile(path string) error {
	c := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", path)
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	if err := c.Run(); err != nil {
		msg := strings.TrimSpace(out.String())
		if msg == "" {
			return err
		}
		return fmt.Errorf("%v: %s", err, msg)
	}
	return nil
}

// runPSCmd 执行一段 PowerShell 命令。
func runPSCmd(script string) error {
	c := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", script)
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	if err := c.Run(); err != nil {
		msg := strings.TrimSpace(out.String())
		if msg == "" {
			return err
		}
		return fmt.Errorf("%v: %s", err, msg)
	}
	return nil
}

// Uninstall 卸载：删文件 + 结束计划任务。
//
// Windows 不允许删除正在运行的 exe，但允许给它改名。因此这里先把 exe 改名成 .old
// （原路径立即失效，即使被服务/计划任务重新拉起也起不来），再交给独立脚本删除 .old；
// 独立脚本可能随父进程一起被结束（job 对象场景），所以额外登记「重启后删除」兜底。
func Uninstall(s Spec, purge bool) error {
	task := s.WinTask
	if task == "" {
		task = s.Name
	}

	// 1. 可直接删除的文件：id 文件、配置、日志、升级残留
	for _, f := range s.Extra {
		if strings.TrimSpace(f) != "" {
			_ = os.Remove(f)
		}
	}
	_ = os.Remove(s.Exe + ".new")
	_ = os.Remove(s.Exe + ".old")

	// 2. 运行中的 exe 先改名（成功说明它在运行；失败则直接删）
	moved := s.Exe + ".old"
	_ = os.Remove(moved)
	if err := os.Rename(s.Exe, moved); err == nil {
		deleteOnReboot(moved) // 兜底：万一脚本被结束，重启时清掉
	} else if err := os.Remove(s.Exe); err == nil {
		moved = ""
	} else {
		return fmt.Errorf("删除 %s 失败（需管理员权限，或文件被占用）: %v", s.Exe, err)
	}

	// 3. 数据/安装目录（.old 仍被占用时，其余文件会被清掉，目录留待脚本收尾）
	if purge && safeAppDir(s.DataDir) {
		_ = os.RemoveAll(s.DataDir)
	}

	// 4. 独立脚本收尾：等本进程退出 → 删 .old → 清空目录 → 删除计划任务
	var b strings.Builder
	b.WriteString("@echo off\r\n")
	b.WriteString("ping -n 3 127.0.0.1 >nul\r\n")
	if moved != "" {
		fmt.Fprintf(&b, "del /f /q \"%s\" >nul 2>&1\r\n", moved)
	}
	if purge && safeAppDir(s.DataDir) {
		fmt.Fprintf(&b, "rmdir /s /q \"%s\" >nul 2>&1\r\n", s.DataDir)
	}
	fmt.Fprintf(&b, "schtasks /Delete /TN \"%s\" /F >nul 2>&1\r\n", task)
	b.WriteString("del /f /q \"%~f0\" >nul 2>&1\r\n")

	bat := filepath.Join(os.TempDir(), fmt.Sprintf("x-watch-uninst-%d.bat", time.Now().UnixNano()))
	if err := os.WriteFile(bat, []byte(b.String()), 0o600); err != nil {
		// 脚本写不出来也不影响：文件已清、exe 已改名、任务下面照删
		bat = ""
	}
	if bat != "" {
		c := exec.Command("cmd", "/c", bat)
		c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x00000008} // DETACHED_PROCESS
		c.Stdin, c.Stdout, c.Stderr = nil, nil, nil
		_ = c.Start()
	}

	// 5. 删除计划任务（原路径已无程序，任务本身已失效，这里彻底清掉）
	//    注意不要用 /End：它会终止整棵进程树，把上一步刚拉起的收尾脚本一起杀掉
	_ = run("schtasks", "/Delete", "/TN", task, "/F")
	return nil
}

var (
	kernel32     = syscall.NewLazyDLL("kernel32.dll")
	procMoveFile = kernel32.NewProc("MoveFileExW")
)

// deleteOnReboot 登记「系统重启时删除」（无需常驻进程，作为兜底手段）。
func deleteOnReboot(path string) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return
	}
	const moveFileDelayUntilReboot = 0x4
	_, _, _ = procMoveFile.Call(uintptr(unsafe.Pointer(p)), 0, uintptr(moveFileDelayUntilReboot))
}
