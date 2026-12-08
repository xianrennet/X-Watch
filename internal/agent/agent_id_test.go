package agent

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"x-watch/internal/common"
)

func TestNewAgentIDFormat(t *testing.T) {
	re := regexp.MustCompile(`^ag_xw_[a-z]{8}_[0-9]{8}$`)
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		id := newAgentID()
		if !re.MatchString(id) {
			t.Fatalf("节点 ID 格式不符: %q", id)
		}
		if seen[id] {
			t.Fatalf("生成了重复节点 ID: %q", id)
		}
		seen[id] = true
	}
}

// 显式 AdvertiseIP 为 IPv6 时，v6 MTR 起点应取该 IPv6（不回退到系统 v4 网卡）。
func TestSelfIPForIPv6Advertise(t *testing.T) {
	a := &Agent{cfg: Config{AdvertiseIP: "2409:8a70::1234"}}
	if got := a.selfIPFor(common.IPVersionIPv6); got != "2409:8a70::1234" {
		t.Errorf("v6 起点应取 IPv6 AdvertiseIP，实际=%q", got)
	}
	// 显式地址同样用于 v4 family（优先级最高，保持既有行为）
	if got := a.selfIPFor(common.IPVersionIPv4); got != "2409:8a70::1234" {
		t.Errorf("显式 AdvertiseIP 应优先，实际=%q", got)
	}
}

// 节点重启后本机时钟可能大幅跑偏。Agent 应从主控时间端点校准逻辑时钟，
// 使后续心跳凭证落在主控 ±5 分钟窗口内，而不是永久被 401 拒绝显示离线。
func TestRefreshClockOffset(t *testing.T) {
	want := time.Now().Add(2 * time.Hour).UnixMilli()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/time" {
			t.Errorf("请求路径应为 /api/v1/time，实际 %s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]int64{"server_ts": want})
	}))
	defer srv.Close()
	a := &Agent{cfg: Config{MasterURL: srv.URL}}
	a.refreshClockOffset()
	got := a.now().UnixMilli()
	if d := got - want; d > 3000 || d < -3000 {
		t.Fatalf("校准后逻辑时钟应接近主控时间，偏差=%dms", d)
	}
}

func TestLoadFileConfig(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "x-watch-agent.yaml")
	raw := `master: http://master.example:18080
token: ENC[abc]
ws: false
poll: 15
log_level: debug
log_file: agent.log
log_max_size: 50
log_max_backups: 5
log_max_age: 7
log_compress: false
`
	if err := os.WriteFile(p, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := LoadFileConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.Master != "http://master.example:18080" || c.Token != "ENC[abc]" || c.PollSec != 15 {
		t.Fatalf("基础配置解析失败: %+v", c)
	}
	if c.UseWS == nil || *c.UseWS {
		t.Fatal("ws: false 应覆盖默认开启")
	}
	if c.Log.Level != "debug" || c.Log.File != "agent.log" || c.Log.MaxSize != 50 || c.Log.MaxBackups != 5 || c.Log.MaxAge != 7 || c.Log.Compress {
		t.Fatalf("日志配置解析失败: %+v", c.Log)
	}
}

func TestLoadFileConfigMissingUsesDefaults(t *testing.T) {
	c, err := LoadFileConfig(filepath.Join(t.TempDir(), "missing.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if c.IDFile != "agent.id" || c.PollSec != 5 || c.UseWS == nil || !*c.UseWS {
		t.Fatalf("缺失配置文件应使用默认值: %+v", c)
	}
	if c.Log.Level != "info" || c.Log.File != "" || c.Log.MaxSize != 100 || c.Log.MaxBackups != 3 || c.Log.MaxAge != 28 || !c.Log.Compress {
		t.Fatalf("默认日志配置不符: %+v", c.Log)
	}
}

func TestSetupLoggingToFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "agent.log")
	if err := SetupLogging(LogConfig{Level: "debug", File: p, MaxSize: 1, MaxBackups: 1, MaxAge: 1, Compress: false}); err != nil {
		t.Fatal(err)
	}
	defer func() {
		CloseLogging() // Windows 下 lumberjack 持有文件句柄，先关闭再清理 TempDir
		_ = SetupLogging(DefaultLogConfig())
	}()
	slog.Info("xwatch-log-test")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "xwatch-log-test") || !strings.Contains(string(b), "level=INFO") {
		t.Fatalf("slog 文本日志未写入文件: %s", b)
	}
}
