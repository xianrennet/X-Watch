package master

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"x-watch/internal/common"
)

// resetGeoLocalForTest 测试结束后清空全局本地库状态，避免影响其它用例。
func resetGeoLocalForTest(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		geoLocal.mu.Lock()
		closeGeoSlot(&geoLocal.v4)
		closeGeoSlot(&geoLocal.v6)
		geoLocal.lastErr = ""
		geoLocal.mu.Unlock()
		clearGeoCache()
	})
}

// loadRealGeoV4 读取开发目录下的真实 v4 库作为测试数据；缺失则跳过（库文件不随源码分发）。
func loadRealGeoV4(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "cmd", "master", "geodata", geoLibFileV4))
	if err != nil {
		t.Skipf("本地无 %s 测试数据，跳过: %v", geoLibFileV4, err)
	}
	return b
}

// TestAutoDetectGeoLibsMissing 数据目录无库文件：不加载、不写路径（不内置、不释放），
// 设置页状态接口应给出官方下载地址。
func TestAutoDetectGeoLibsMissing(t *testing.T) {
	resetGeoLocalForTest(t)
	s := &Server{store: &Store{Data: &Data{}}, cfg: &Config{DataDir: t.TempDir()}}
	s.autoDetectGeoLibs()
	if geoLibStatus()["enabled"].(bool) {
		t.Error("无库文件时不应启用任何本地库")
	}
	if s.store.Data.Settings.IP2RegionPathV4 != "" || s.store.Data.Settings.IP2RegionPathV6 != "" {
		t.Errorf("无库文件时不应写入库路径，实际 v4=%q v6=%q",
			s.store.Data.Settings.IP2RegionPathV4, s.store.Data.Settings.IP2RegionPathV6)
	}
	if got := queryGeo("8.8.8.8"); got != "" {
		t.Errorf("未启用库时归属地应显示未知（空串），实际 %q", got)
	}
}

// TestAutoDetectGeoLibsPresents 用户手动放入 data 目录的库文件：启动自动检测并启用，
// 后续查询直接命中本地库（全离线）。
func TestAutoDetectGeoLibsPresents(t *testing.T) {
	resetGeoLocalForTest(t)
	b := loadRealGeoV4(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, geoLibFileV4), b, 0o644); err != nil {
		t.Fatal(err)
	}
	s := &Server{store: &Store{Data: &Data{}}, cfg: &Config{DataDir: dir}}
	s.autoDetectGeoLibs()
	st := geoLibStatus()
	if !st["enabled"].(bool) {
		t.Fatal("存在默认库文件时应自动启用")
	}
	if !strings.HasSuffix(s.store.Data.Settings.IP2RegionPathV4, geoLibFileV4) {
		t.Errorf("应保存自动检测到的库路径，实际 %q", s.store.Data.Settings.IP2RegionPathV4)
	}
	v4 := st["v4"].(map[string]any)
	if v4["size"].(int64) != int64(len(b)) {
		t.Errorf("加载的库体积不符：实际 %v，期望 %d", v4["size"], len(b))
	}
}

// TestAutoDetectGeoLibsKeepsConfiguredPath 已配置路径（即使文件缺失）时不被默认检测覆盖。
func TestAutoDetectGeoLibsKeepsConfiguredPath(t *testing.T) {
	resetGeoLocalForTest(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, geoLibFileV4), []byte("placeholder"), 0o644); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "custom.xdb")
	s := &Server{store: &Store{Data: &Data{Settings: common.Settings{IP2RegionPathV4: other}}},
		cfg: &Config{DataDir: dir}}
	s.autoDetectGeoLibs()
	if s.store.Data.Settings.IP2RegionPathV4 != other {
		t.Errorf("已配置路径不应被覆盖，实际 %q", s.store.Data.Settings.IP2RegionPathV4)
	}
	if geoLibStatus()["enabled"].(bool) {
		t.Error("已配置路径指向缺失文件时不应启用任何库")
	}
}

// TestGeoLibStatusDownloadURLs 设置页状态接口必须返回官方库下载地址（缺失时引导手动下载）。
func TestGeoLibStatusDownloadURLs(t *testing.T) {
	s := &Server{store: &Store{Data: &Data{}}, cfg: &Config{DataDir: t.TempDir()}}
	w := httptest.NewRecorder()
	s.handleGeoLib(w, httptest.NewRequest(http.MethodGet, "/api/v1/geo/ip2region", nil))
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	urls, ok := out["download_urls"].(map[string]any)
	if !ok {
		t.Fatalf("状态接口缺少 download_urls: %v", out)
	}
	for _, fam := range []string{"v4", "v6"} {
		u, _ := urls[fam].(string)
		if !strings.HasPrefix(u, "https://") || !strings.Contains(u, "ip2region") {
			t.Errorf("download_urls[%s] 不是官方 ip2region 下载地址: %q", fam, u)
		}
	}
}
