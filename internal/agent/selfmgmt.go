package agent

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"x-watch/internal/common"
	"x-watch/internal/svc"
)

// downloadTo 下载文件到 dest（先写 .part 再改名，避免半截文件）。
func downloadTo(url, dest string) error {
	cli := &http.Client{Timeout: 180 * time.Second}
	resp, err := cli.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	tmp := dest + ".part"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dest)
}

// agentDownloadURL 当前平台 Agent 二进制的下载地址（主控内嵌）。
func (a *Agent) agentDownloadURL() string {
	arch := runtime.GOARCH
	url := strings.TrimRight(a.cfg.MasterURL, "/") + "/api/v1/download/agent/" + runtime.GOOS + "/" + arch
	if a.cfg.Token != "" {
		// 下载链接只带短期凭证，URL 中不再出现明文令牌。
		url += "?ticket=" + common.MakeTicket(a.cfg.Token, "agent", common.TicketTTL)
	}
	return url
}

// uninstallSpec 组装卸载所需的 svc.Spec：
// 程序文件、id 文件、配置与日志一并删除；只有专用目录（x-watch*）才整目录清理。
func (a *Agent) uninstallSpec() svc.Spec {
	exe := selfPath()
	dir := filepath.Dir(exe)
	idFile := a.cfg.IDFile
	spec := svc.Spec{
		Name:    "x-watch-agent",
		Display: "X-Watch Agent (monitor node)",
		Exe:     exe,
		Dir:     dir,
		WinTask: "XWatchAgent",
		Extra: []string{
			idFile,
			a.cfg.ConfigPath,
			filepath.Join(dir, "x-watch.yaml"),
			filepath.Join(dir, "config.json"),
			filepath.Join(dir, "agent.log"),
			filepath.Join(dir, "x-watch-agent.log"),
		},
	}
	// 数据目录：id 文件与程序同目录（标准安装），或位于 x-watch* 专用目录时一并清理
	if sameDir(filepath.Dir(idFile), dir) || strings.HasPrefix(strings.ToLower(filepath.Base(filepath.Clean(filepath.Dir(idFile)))), "x-watch") {
		spec.DataDir = dir
	}
	return spec
}

// sameDir 判断两个路径是否指向同一目录。
func sameDir(a, b string) bool {
	pa, err1 := filepath.Abs(a)
	pb, err2 := filepath.Abs(b)
	if err1 != nil || err2 != nil {
		return a == b
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(pa, pb)
	}
	return pa == pb
}

// doUninstall 停止服务/计划任务并删除程序与数据，然后退出进程。
func (a *Agent) doUninstall() {
	log.Printf("[agent] 收到卸载指令，正在停止服务并删除程序文件…")
	if err := svc.Uninstall(a.uninstallSpec(), true); err != nil {
		log.Printf("[agent] 卸载失败: %v", err)
		return
	}
	log.Printf("[agent] 卸载完成，进程退出")
	os.Exit(0)
}
