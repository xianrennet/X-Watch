package master

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestGeoOfflineAllQueries 回归：项目内所有 IP 归属地查询都必须走本地 ip2region 离线库，
// 任何查询路径都不得回退线上接口。
func TestGeoOfflineAllQueries(t *testing.T) {
	// 运行时：未命中本地库时 queryGeo 返回空串（而不是去查线上）。
	// 用保留地址，本地库不会命中。
	if got := queryGeo("127.0.0.1"); got != "" {
		t.Errorf("queryGeo(保留地址) 应返回空串（全离线，不查线上），实际 %q", got)
	}
	if got := queryGeo("10.255.255.1"); got != "" {
		t.Errorf("queryGeo(内网地址) 应返回空串，实际 %q", got)
	}

	// 源码级：queryGeo 与设置页查询测试接口都不得再调用 queryGeoOnline。
	geoSrc, err := os.ReadFile(filepath.Join("geo.go"))
	if err != nil {
		t.Fatal(err)
	}
	body := string(geoSrc)
	// queryGeo 函数体内不得出现 queryGeoOnline 调用（取出函数片段判断）
	start := strings.Index(body, "func queryGeo(ip string) string {")
	if start < 0 {
		t.Fatal("geo.go 找不到 queryGeo")
	}
	end := strings.Index(body[start:], "\n}")
	if end < 0 {
		t.Fatal("queryGeo 函数体未闭合")
	}
	fn := body[start : start+end]
	if strings.Contains(fn, "queryGeoOnline(") {
		t.Error("queryGeo 仍调用 queryGeoOnline，违反全离线策略")
	}

	localSrc, err := os.ReadFile(filepath.Join("geo_local.go"))
	if err != nil {
		t.Fatal(err)
	}
	ls := string(localSrc)
	ts := strings.Index(ls, "func (s *Server) handleGeoLibTest(")
	if ts < 0 {
		t.Fatal("geo_local.go 找不到 handleGeoLibTest")
	}
	te := strings.Index(ls[ts:], "\n}")
	tf := ls[ts : ts+te]
	if strings.Contains(tf, "queryGeoOnline(") {
		t.Error("设置页查询测试接口仍回退线上 queryGeoOnline，违反全离线策略")
	}
}
