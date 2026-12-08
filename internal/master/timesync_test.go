package master

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

// TestNTPServerAddr 回归：内置 NTP 服务器 key 与自定义地址解析。
func TestNTPServerAddr(t *testing.T) {
	cases := []struct{ server, custom, want string }{
		{"default", "", "pool.ntp.org:123"},
		{"ntsc", "", "ntp.ntsc.ac.cn:123"},
		{"aliyun", "", "ntp.aliyun.com:123"},
		{"tencent", "", "time.cloud.tencent.com:123"},
		{"baidu", "", "time.baidu.com:123"},
		{"intl", "", "time.google.com:123"},
		{"custom", "ntp.example.com", "ntp.example.com:123"},
		{"custom", "10.0.0.1:456", "10.0.0.1:456"},
		{"unknown", "", "pool.ntp.org:123"},
	}
	for _, c := range cases {
		got, err := ntpServerAddr(c.server, c.custom)
		if err != nil {
			t.Errorf("ntpServerAddr(%q,%q) error: %v", c.server, c.custom, err)
			continue
		}
		if got != c.want {
			t.Errorf("ntpServerAddr(%q,%q)=%q, want %q", c.server, c.custom, got, c.want)
		}
	}
	if _, err := ntpServerAddr("custom", ""); err == nil {
		t.Error("自定义服务器地址为空应报错")
	}
}

// TestNTPTimeRoundtrip 回归：NTP 时间戳与时间互转精度（毫秒级）。
func TestNTPTimeRoundtrip(t *testing.T) {
	tm := time.Date(2026, 11, 30, 15, 4, 21, 123000000, time.UTC)
	secs, frac := ntpTime(tm)
	got := ntpToTime(secs, frac)
	delta := got.Sub(tm)
	if delta < -2*time.Millisecond || delta > 2*time.Millisecond {
		t.Errorf("NTP 时间往返误差过大: %v (got %v want %v)", delta, got, tm)
	}
}

// TestClampTimeSyncInterval 回归：同步间隔 1-1440，越界回退 720（12 小时）。
func TestClampTimeSyncInterval(t *testing.T) {
	for _, c := range []struct{ in, want int }{{0, 720}, {1, 1}, {720, 720}, {1440, 1440}, {1441, 720}, {-5, 720}} {
		if got := clampTimeSyncInterval(c.in); got != c.want {
			t.Errorf("clampTimeSyncInterval(%d)=%d, want %d", c.in, got, c.want)
		}
	}
}

// TestNormalizeTimeSyncServer 回归：未知 key 回退默认，custom 保留。
func TestNormalizeTimeSyncServer(t *testing.T) {
	for _, c := range []struct{ in, want string }{{"", "default"}, {"aliyun", "aliyun"}, {"custom", "custom"}, {"bogus", "default"}} {
		if got := normalizeTimeSyncServer(c.in); got != c.want {
			t.Errorf("normalizeTimeSyncServer(%q)=%q, want %q", c.in, got, c.want)
		}
	}
}

// TestSettingsPartialUpdateKeepsOthers 回归：时间同步单独保存（只带 time_sync_* 键）
// 不能把 reverse_public / 告警渠道 / 默认参数等其它设置清零。
// 互拨目标解析依赖 reverse_public，被清零后会从公网出口退回内网 IP，导致互拨全红。
func TestSettingsPartialUpdateKeepsOthers(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "x-watch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	s.Lock()
	s.Data.Settings.ReversePublic = true
	s.Data.Settings.WebhookURL = "https://old.example/hook"
	s.Data.Settings.AlertWecom = true
	s.Data.Settings.DefaultInterval = 77
	s.Data.Settings.LossThreshold = 55
	s.Data.Settings.TimeSyncServer = "ntsc"
	s.Data.Settings.AgentTimeSyncEnabled = true
	s.Unlock()
	srv := &Server{store: s, cfg: &Config{}}

	body := []byte(`{"time_sync_enabled":true,"time_sync_server":"aliyun","time_sync_custom":"","time_sync_interval":30,"time_sync_tz":"Asia/Shanghai"}`)
	rr := httptest.NewRecorder()
	srv.handleSettings(rr, httptest.NewRequest("PUT", "/api/v1/settings", bytes.NewReader(body)))
	if rr.Code != 200 {
		t.Fatalf("局部保存返回 %d: %s", rr.Code, rr.Body.String())
	}
	s.Lock()
	got := s.Data.Settings
	s.Unlock()
	if !got.ReversePublic {
		t.Error("只保存时间同步时 reverse_public 被清零，互拨会退回内网 IP")
	}
	if got.WebhookURL != "https://old.example/hook" || !got.AlertWecom {
		t.Error("只保存时间同步时告警渠道配置被清零")
	}
	if got.DefaultInterval != 77 || got.LossThreshold != 55 {
		t.Errorf("只保存时间同步时默认参数被覆盖: interval=%d loss=%d", got.DefaultInterval, got.LossThreshold)
	}
	if !got.AgentTimeSyncEnabled {
		t.Error("只保存时间同步时节点同步开关被清零")
	}
	if !got.TimeSyncEnabled || got.TimeSyncServer != "aliyun" || got.TimeSyncInterval != 30 || got.TimeSyncTZ != "Asia/Shanghai" {
		t.Errorf("时间同步字段未正确保存: %+v", got)
	}

	// 显式带 reverse_public 时仍应能关闭，确认局部更新没有破坏正常保存。
	full, _ := json.Marshal(map[string]any{"reverse_public": false, "webhook_url": "https://new.example/hook"})
	rr2 := httptest.NewRecorder()
	srv.handleSettings(rr2, httptest.NewRequest("PUT", "/api/v1/settings", bytes.NewReader(full)))
	if rr2.Code != 200 {
		t.Fatalf("显式保存返回 %d: %s", rr2.Code, rr2.Body.String())
	}
	s.Lock()
	got2 := s.Data.Settings
	s.Unlock()
	if got2.ReversePublic || got2.WebhookURL != "https://new.example/hook" {
		t.Errorf("显式字段未生效: reverse=%v webhook=%q", got2.ReversePublic, got2.WebhookURL)
	}
}
