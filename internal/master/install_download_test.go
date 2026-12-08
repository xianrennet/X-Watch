package master

import (
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"x-watch/internal/common"
)

// TestDownloadAgentFallbackCredentials 回归：Windows 安装脚本下载 Agent 时，
// 除 URL 上的短期 ticket 外，还必须接受请求头里的 ticket / 已加密令牌兜底。
// 场景：反向代理剥离查询串、票据过期、前端复制的安装命令与主控凭证不同步。
func TestDownloadAgentFallbackCredentials(t *testing.T) {
	srv, s := newBatchPatchServer(t)
	srv.bin = fstest.MapFS{
		"agent-windows-amd64.exe": &fstest.MapFile{Data: []byte("MZ-FAKE-AGENT")},
	}
	s.Lock()
	token := s.Data.Settings.Token
	s.Unlock()
	ticket := common.MakeTicket(token, "agent", common.TicketTTL)
	enc := encryptSecret(token)

	cases := []struct {
		name         string
		urlTicket    bool
		headerTicket string
		headerToken  string
		want         int
	}{
		{"ticket in URL", true, "", "", 200},
		{"ticket header only", false, ticket, "", 200},
		{"encrypted token header only", false, "", enc, 200},
		{"no credential", false, "", "", 401},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			url := "/api/v1/download/agent/windows/amd64"
			if c.urlTicket {
				url += "?ticket=" + ticket
			}
			req := httptest.NewRequest("GET", url, nil)
			if c.headerTicket != "" {
				req.Header.Set("X-Install-Ticket", c.headerTicket)
			}
			if c.headerToken != "" {
				req.Header.Set("X-Install-Token", c.headerToken)
			}
			rec := httptest.NewRecorder()
			srv.handleDownload(rec, req)
			if rec.Code != c.want {
				t.Fatalf("状态应为 %d，实际 %d：%s", c.want, rec.Code, rec.Body.String())
			}
			if c.want == 401 && !strings.Contains(rec.Body.String(), "重新复制安装命令") {
				t.Fatalf("凭证失败提示应引导重新复制安装命令，实际：%s", rec.Body.String())
			}
		})
	}
}

// TestInstallScriptsSendFallbackHeaders 回归：安装脚本下载 Agent 时必须同时带 ticket 与加密令牌。
func TestInstallScriptsSendFallbackHeaders(t *testing.T) {
	for _, marker := range []string{
		`-H "X-Install-Ticket: $TICKET" -H "X-Install-Token: $TOKEN"`,
	} {
		if !strings.Contains(installShTemplate, marker) {
			t.Errorf("install.sh 缺少备用凭证请求头 %s", marker)
		}
	}
	for _, marker := range []string{
		`-H "X-Install-Ticket: $Ticket" -H "X-Install-Token: $Token"`,
		`$wc.Headers.Add("X-Install-Ticket", [string]$Ticket)`,
		`$wc.Headers.Add("X-Install-Token",  [string]$Token)`,
	} {
		if !strings.Contains(installPs1Template, marker) {
			t.Errorf("install.ps1 缺少备用凭证请求头 %s", marker)
		}
	}
	// 不得再用 Invoke-WebRequest 下载：PS 5.1 下它对 401 / 空头字典会抛 NullReferenceException。
	if strings.Contains(installPs1Template, "Invoke-WebRequest") {
		t.Error("install.ps1 不应使用 Invoke-WebRequest 下载（PS 5.1 NullReferenceException）")
	}
	// 下载失败时必须逐条打印每个通道的真实原因，而不是只抛一句 WebClient 异常。
	for _, marker := range []string{"foreach ($e in $errors)", "Test-AgentFile", "Cannot connect to"} {
		if !strings.Contains(installPs1Template, marker) {
			t.Errorf("install.ps1 缺少失败诊断 %s", marker)
		}
	}
	// 守护进程：动作必须带 -watchdog，且设置对象要显式传入。
	for _, marker := range []string{`-watchdog -master $Master`, "-Settings $set", "-RestartCount 999"} {
		if !strings.Contains(installPs1Template, marker) {
			t.Errorf("install.ps1 缺少守护进程配置 %s", marker)
		}
	}
	// 修复模式：重复执行安装命令时必须先停掉/删除旧任务并结束旧进程，
	// 否则旧 agent 锁住 exe，下载四通道全失败，旧实例也不会被替换。
	for _, marker := range []string{
		"Get-ScheduledTask -TaskName \"XWatchAgent\"",
		"Unregister-ScheduledTask",
		`schtasks /Delete /TN "XWatchAgent" /F`,
		`Get-Process -Name "x-watch-agent*"`,
		"keeping node id",
	} {
		if !strings.Contains(installPs1Template, marker) {
			t.Errorf("install.ps1 缺少修复逻辑 %s", marker)
		}
	}
	// Linux 重装覆盖：先下临时文件再 rename（运行中二进制直接写会 Text file busy），
	// 服务必须显式 restart，节点 id 保留。
	for _, marker := range []string{
		`TMP="$EXE.new.$$"`,
		"mv -f",
		"systemctl restart x-watch-agent",
		"keeping node id",
		`command_args="-watchdog $ARGS"`,
	} {
		if !strings.Contains(installShTemplate, marker) {
			t.Errorf("install.sh 缺少重装覆盖逻辑 %s", marker)
		}
	}
}
