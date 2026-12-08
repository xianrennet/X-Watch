package master

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestInstallShAlpineCommunity 回归：Alpine 的 mtr 在 community 仓库，最小化安装默认只有 main。
// 一键安装脚本必须在 apk add mtr 前启用 community 并执行 apk update，否则 mtr 装不上。
func TestInstallShAlpineCommunity(t *testing.T) {
	for _, marker := range []string{
		`elif command -v apk >/dev/null 2>&1; then`,
		`grep -Eq '^[[:space:]]*[^#].*/community' "$REPOS"`,
		`sub(/\/main.*/, "/community")`,
		`/etc/alpine-release`,
		`apk update >/dev/null 2>&1`,
		`apk add --no-cache mtr`,
		`Usage: curl -fsSL __MASTER__/install.sh | sh -s -- [node-name]`,
	} {
		if !strings.Contains(installShTemplate, marker) {
			t.Fatalf("install.sh 模板缺少 Alpine community 标记 %s", marker)
		}
	}
	// apk update 必须出现在 apk add mtr 之前
	u := strings.Index(installShTemplate, `apk update >/dev/null 2>&1`)
	a := strings.Index(installShTemplate, `apk add --no-cache mtr`)
	if u < 0 || a < 0 || u >= a {
		t.Fatalf("install.sh 必须先 apk update 再 apk add mtr (update=%d add=%d)", u, a)
	}
}

// TestInstallHelpUsesSh 回归：前端展示的安装命令必须用 sh -s，
// Alpine 默认没有 bash，用 bash -s 会直接失败。
func TestInstallHelpUsesSh(t *testing.T) {
	dir := filepath.Join("..", "..", "cmd", "master", "web")
	b, err := os.ReadFile(filepath.Join(dir, "app.js"))
	if err != nil {
		t.Fatalf("缺少 app.js: %v", err)
	}
	js := string(b)
	for _, marker := range []string{
		`curl -fsSL "${shUrl}" | sh -s`,
		`wget -qO- "${shUrl}" | sh -s`,
		`不要手动改 <code>sh -s</code>`,
		`apk update &amp;&amp; apk add mtr`,
	} {
		if !strings.Contains(js, marker) {
			t.Fatalf("app.js 安装帮助缺少标记 %s", marker)
		}
	}
	if strings.Contains(js, `| bash -s`) {
		t.Fatal("app.js 安装命令仍使用 bash -s（Alpine 无 bash）")
	}
}

// TestInstallWritesAgentConfig 回归：一键安装/重装会把 x-watch-agent.yaml 写到 Agent 目录，
// 并明确以主控内嵌二进制为准（不比较本地版本号）。
func TestInstallWritesAgentConfig(t *testing.T) {
	for _, marker := range []string{
		`x-watch-agent.yaml`,
		`master version authoritative`,
		`log_level: "info"`,
		`log_compress: true`,
	} {
		if !strings.Contains(installShTemplate, marker) {
			t.Errorf("install.sh 模板缺少配置标记 %s", marker)
		}
		if !strings.Contains(installPs1Template, marker) {
			t.Errorf("install.ps1 模板缺少配置标记 %s", marker)
		}
	}
}
