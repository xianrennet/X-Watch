//go:build windows

package svc

import (
	"os/exec"
	"strings"
	"testing"
)

func TestBuildTaskScript(t *testing.T) {
	s := buildTaskScript("XWatchAgent", `C:\x-watch\x-watch-agent.exe`,
		[]string{"-watchdog", "-master", "http://1.2.3.4:18080", "-name", "机房 A"}, `C:\x-watch`)

	// 动作必须带 -watchdog（守护进程模式），参数含空格要加引号
	if !strings.Contains(s, `-watchdog -master http://1.2.3.4:18080 -name "机房 A"`) {
		t.Fatalf("参数拼接不正确:\n%s", s)
	}
	// 关键策略：设置对象必须显式用 -Settings 传入，否则重启/不限时长都不生效
	if !strings.Contains(s, "-Settings $set") {
		t.Fatal("Register-ScheduledTask 缺少 -Settings $set，失败重启与不限时长不会生效")
	}
	if !strings.Contains(s, "-ExecutionTimeLimit ([TimeSpan]::Zero)") ||
		!strings.Contains(s, "-RestartCount 999") {
		t.Fatal("缺少不限运行时长 / 失败自动重启设置")
	}
	// 单引号路径要转义成两个单引号
	if !strings.Contains(s, `$exe = 'C:\x-watch\x-watch-agent.exe'`) {
		t.Fatalf("exe 路径引号处理不正确:\n%s", s)
	}
	if got := psQuote("a'b"); got != `'a''b'` {
		t.Fatalf("psQuote=%s", got)
	}
}

// TestRegisterTaskRoundTrip 真正注册一次任务，确认设置项落盘后清理。
// 需要管理员权限；无权限时跳过（不会让测试失败）。
func TestRegisterTaskRoundTrip(t *testing.T) {
	const task = "XWatchTaskSelfTest"
	cleanup := func() {
		_ = exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command",
			"Unregister-ScheduledTask -TaskName '"+task+"' -Confirm:$false -ErrorAction SilentlyContinue").Run()
	}
	cleanup()
	defer cleanup()

	if err := registerTaskPS(task, `C:\Windows\System32\cmd.exe`, []string{"/c", "echo", "hi"}, `C:\`); err != nil {
		t.Skipf("注册计划任务失败（可能无管理员权限）: %v", err)
	}
	out, err := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command",
		"$s=(Get-ScheduledTask -TaskName '"+task+"').Settings; \"$($s.ExecutionTimeLimit)|$($s.RestartCount)|$($s.MultipleInstances)\"").Output()
	if err != nil {
		t.Fatalf("读取任务设置失败: %v", err)
	}
	got := strings.TrimSpace(string(out))
	if !strings.HasPrefix(got, "PT0S|999|") {
		t.Fatalf("任务设置未生效: %q（期望 PT0S|999|IgnoreNew）", got)
	}
}
