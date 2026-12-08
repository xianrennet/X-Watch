package master

import (
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"x-watch/internal/common"
)

// 更新清单地址必须写死在程序内部：既不能被配置文件 / 设置项覆盖，也不能被改错协议。
func TestUpdateURLIsHardcoded(t *testing.T) {
	const want = "http://www.pbnas.com/developer/x-watch/update.xml"
	if updateCheckURL != want {
		t.Fatalf("更新地址应为 %q，实际 %q", want, updateCheckURL)
	}
	// 保底地址同样写死在程序内部
	const wantFallback = "http://www.xianren.net/developer/x-watch/update.xml"
	if updateFallbackURL != wantFallback {
		t.Fatalf("保底更新地址应为 %q，实际 %q", wantFallback, updateFallbackURL)
	}
	if urls := updateManifestURLs(); len(urls) != 2 || urls[0] != updateCheckURL || urls[1] != updateFallbackURL {
		t.Fatalf("清单地址列表应为主地址在前、保底地址在后: %v", urls)
	}
	for _, v := range []any{Config{}, common.Settings{}} {
		typ := reflect.TypeOf(v)
		for i := 0; i < typ.NumField(); i++ {
			n := strings.ToLower(typ.Field(i).Name)
			if strings.Contains(n, "updateurl") || strings.Contains(n, "updatecheck") || strings.Contains(n, "checkurl") {
				t.Fatalf("更新地址不得由配置结构 %s 的字段 %s 覆盖", typ.Name(), typ.Field(i).Name)
			}
		}
	}
}

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.1.2", "1.1.2", 0},
		{"1.1.3", "1.1.2", 1},
		{"1.1.2", "1.2", -1},
		{"v1.2.0", "1.1.99", 1},
		{"1.10.0", "1.9.9", 1},
		{"2.0", "1.9.9", 1},
		{"v1.1.2", "v1.1.2", 0},
		{"1.1.2-beta", "1.1.2", 0}, // 预发布后缀视为相等，不触发升级
	}
	for _, c := range cases {
		if got := compareVersions(c.a, c.b); got != c.want {
			t.Errorf("compareVersions(%q,%q)=%d want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestParseUpdateXML(t *testing.T) {
	xmlBody := `<?xml version="1.0"?>
<update>
  <version>9.9.8</version>
  <url>http://www.pbnas.com/developer/x-watch/X-Watch-v9.9.8.zip</url>
  <notes>修复若干问题</notes>
  <date>2026-11-08</date>
</update>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(xmlBody))
	}))
	defer srv.Close()

	var ux updateXML
	if err := fetchParse(srv.URL, &ux); err != nil {
		t.Fatalf("parse: %v", err)
	}
	v, u, n := ux.resolve()
	if v != "9.9.8" || !strings.Contains(u, "X-Watch-v9.9.8.zip") || n != "修复若干问题" {
		t.Fatalf("bad parse: %+v", ux)
	}
	// 用远高于任何真实版本的号段断言，避免发版改版本号时测试失效
	if compareVersions(v, Version()) != 1 {
		t.Fatalf("9.9.8 应大于当前版本 %s", Version())
	}
}

func TestParseOfficialFormat(t *testing.T) {
	// 官方清单格式（Update/LatestVersion/UpdateLog/DownloadUrl）。
	xmlBody := `<?xml version="1.0" encoding="utf-8"?>
<Update>
  <Tips>欢迎使用全新版本</Tips>
  <LatestVersion>9.9.9</LatestVersion>
  <UpdateLog>

## 新增功能
1. 示例条目

  </UpdateLog>
  <DownloadUrl>https://www.pbnas.com/download.php?file=X-Watch-v9.9.9.zip</DownloadUrl>
  <ForceUpdate>false</ForceUpdate>
</Update>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(xmlBody))
	}))
	defer srv.Close()

	var ux updateXML
	if err := fetchParse(srv.URL, &ux); err != nil {
		t.Fatalf("parse: %v", err)
	}
	v, u, n := ux.resolve()
	if v != "9.9.9" || !strings.Contains(u, "X-Watch-v9.9.9.zip") || !strings.Contains(n, "新增功能") {
		t.Fatalf("bad parse: %+v", ux)
	}
}

func TestParseCategorizedFormat(t *testing.T) {
	// v2.0.1 起的扩展清单格式：规则/特征库同步源 + 按系统类型分类的下载地址。
	xmlBody := `<?xml version="1.0" encoding="utf-8"?>
<Update>
  <LatestVersion>9.9.7</LatestVersion>
  <Date>2026-11-11</Date>
  <UpdateLog>示例更新说明</UpdateLog>
  <DownloadUrl>http://www.pbnas.com/developer/x-watch/dl/X-Watch-v9.9.7.zip</DownloadUrl>
  <RulesSync>
    <Url>http://www.pbnas.com/developer/x-watch/rules.xml</Url>
    <Version>20261111</Version>
    <Date>2026-11-11</Date>
  </RulesSync>
  <SigLibSync>
    <Url>http://www.pbnas.com/developer/x-watch/siglib.xml</Url>
    <Version>2026111101</Version>
  </SigLibSync>
  <Downloads>
    <All><Url>http://www.pbnas.com/developer/x-watch/dl/X-Watch-v9.9.7-full.zip</Url></All>
    <Windows>
      <Amd64>
        <Master>http://www.pbnas.com/developer/x-watch/dl/v9.9.7/x-watch-master-windows-amd64.exe</Master>
        <Agent>http://www.pbnas.com/developer/x-watch/dl/v9.9.7/x-watch-agent-windows-amd64.exe</Agent>
      </Amd64>
    </Windows>
    <Linux>
      <Amd64><Master>http://www.pbnas.com/developer/x-watch/dl/v9.9.7/x-watch-master-linux-amd64</Master></Amd64>
      <Arm64><Master>http://www.pbnas.com/developer/x-watch/dl/v9.9.7/x-watch-master-linux-arm64</Master></Arm64>
    </Linux>
  </Downloads>
</Update>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(xmlBody))
	}))
	defer srv.Close()

	var ux updateXML
	if err := fetchParse(srv.URL, &ux); err != nil {
		t.Fatalf("parse: %v", err)
	}

	// 同步源解析
	rs := ux.RulesSync.state()
	if rs == nil || rs.URL != "http://www.pbnas.com/developer/x-watch/rules.xml" ||
		rs.Version != "20261111" || rs.Date != "2026-11-11" {
		t.Fatalf("bad rules sync: %+v", rs)
	}
	sl := ux.SigLibSync.state()
	if sl == nil || sl.URL != "http://www.pbnas.com/developer/x-watch/siglib.xml" || sl.Version != "2026111101" {
		t.Fatalf("bad siglib sync: %+v", sl)
	}

	// 下载地址按当前 GOOS/GOARCH 精确匹配，优先于顶层 DownloadUrl
	_, u, _ := ux.resolve()
	wantOS, wantArch := runtime.GOOS, runtime.GOARCH
	var want string
	switch wantOS {
	case "windows":
		want = "dl/v9.9.7/x-watch-master-windows-amd64"
	case "linux":
		if wantArch == "arm64" {
			want = "dl/v9.9.7/x-watch-master-linux-arm64"
		} else {
			want = "dl/v9.9.7/x-watch-master-linux-amd64"
		}
	default:
		want = "X-Watch-v9.9.7-full.zip" // 未分类系统回退全量包
	}
	if !strings.Contains(u, want) {
		t.Fatalf("GOOS=%s GOARCH=%s 应选 %q，实际 %q", wantOS, wantArch, want, u)
	}
}

func TestParseCategorizedFallback(t *testing.T) {
	// Downloads 节点存在但缺少当前系统条目时，回退 All 全量包，再回退顶层 DownloadUrl。
	xmlBody := `<Update>
  <LatestVersion>9.9.6</LatestVersion>
  <DownloadUrl>http://www.pbnas.com/developer/x-watch/dl/X-Watch-v9.9.6.zip</DownloadUrl>
  <Downloads>
    <All><Url>http://www.pbnas.com/developer/x-watch/dl/X-Watch-v9.9.6-full.zip</Url></All>
    <Windows>
      <Amd64><Master>http://www.pbnas.com/developer/x-watch/dl/v9.9.6/x-watch-master-windows-amd64.exe</Master></Amd64>
    </Windows>
  </Downloads>
</Update>`
	var ux updateXML
	if err := xml.Unmarshal([]byte(xmlBody), &ux); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if u := ux.osDownloadURL(); runtime.GOOS == "windows" {
		if !strings.Contains(u, "x-watch-master-windows-amd64.exe") {
			t.Fatalf("windows 应选分类地址, got %q", u)
		}
	} else if !strings.Contains(u, "X-Watch-v9.9.6-full.zip") {
		t.Fatalf("非 windows 应回退全量包, got %q", u)
	}

	// 完全没有 Downloads 节点时回退旧字段
	var ux2 updateXML
	if err := xml.Unmarshal([]byte(`<Update><LatestVersion>1</LatestVersion><DownloadUrl>legacy.zip</DownloadUrl></Update>`), &ux2); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, u, _ := ux2.resolve(); u != "legacy.zip" {
		t.Fatalf("无 Downloads 时应回退顶层 DownloadUrl, got %q", u)
	}
}

// TestParseShippedManifest 校验随仓库分发的官方 update.xml 能被解析器正确解析，
// 防止清单内容与程序解析逻辑脱节（文件不存在时跳过，如仅打包了 src 子集）。
func TestParseShippedManifest(t *testing.T) {
	data, err := os.ReadFile("../../update.xml")
	if err != nil {
		t.Skip("仓库根目录未找到 update.xml，跳过")
	}
	var ux updateXML
	if err := xml.Unmarshal(data, &ux); err != nil {
		t.Fatalf("随包 update.xml 解析失败: %v", err)
	}
	v, u, n := ux.resolve()
	if v == "" || u == "" || n == "" {
		t.Fatalf("随包 update.xml 缺少版本号/下载地址/更新说明: %+v", ux)
	}
	if ux.RulesSync.state() == nil {
		t.Fatal("随包 update.xml 缺少规则在线同步地址（RulesSync）")
	}
	if ux.SigLibSync.state() == nil {
		t.Fatal("随包 update.xml 缺少特征库在线同步地址（SigLibSync）")
	}
	if ux.Downloads == nil || ux.Downloads.Windows == nil || ux.Downloads.Linux == nil {
		t.Fatal("随包 update.xml 缺少按系统类型分类的下载地址（Downloads/Windows/Linux）")
	}
	// 下载地址应为程序写死的官方域名
	for _, bad := range []string{" ", "\n"} {
		if strings.Contains(u, bad) {
			t.Fatalf("下载地址包含空白字符: %q", u)
		}
	}
	if !strings.HasPrefix(u, "http://www.pbnas.com/developer/x-watch/") {
		t.Fatalf("下载地址应为官方域名, got %q", u)
	}
}

// TestFetchManifestFallback 验证主地址失败时自动回退保底地址的完整链路。
func TestFetchManifestFallback(t *testing.T) {
	okBody := `<update><version>9.9.9</version><url>fb.zip</url><notes>n</notes></update>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/primary-ok.xml", "/fallback-ok.xml":
			w.Write([]byte(okBody))
		case "/bad.xml":
			w.Write([]byte(`not-xml`)) // 解析失败也触发回退
		default:
			http.Error(w, "404 page not found", http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// 1) 主地址可用：直接命中，不触碰保底地址
	var ux updateXML
	src, err := fetchManifest([]string{srv.URL + "/primary-ok.xml", srv.URL + "/missing.xml"}, &ux)
	if err != nil || src != srv.URL+"/primary-ok.xml" || ux.Version != "9.9.9" {
		t.Fatalf("主地址可用时应直接命中: src=%q err=%v ux=%+v", src, err, ux)
	}

	// 2) 主地址 404：回退保底地址成功
	src, err = fetchManifest([]string{srv.URL + "/missing.xml", srv.URL + "/fallback-ok.xml"}, &ux)
	if err != nil || src != srv.URL+"/fallback-ok.xml" || ux.Version != "9.9.9" {
		t.Fatalf("主地址 404 应回退保底地址: src=%q err=%v ux=%+v", src, err, ux)
	}

	// 3) 主地址返回非 XML（解析失败）：同样回退保底地址
	src, err = fetchManifest([]string{srv.URL + "/bad.xml", srv.URL + "/fallback-ok.xml"}, &ux)
	if err != nil || src != srv.URL+"/fallback-ok.xml" || ux.Version != "9.9.9" {
		t.Fatalf("主地址解析失败应回退保底地址: src=%q err=%v ux=%+v", src, err, ux)
	}

	// 4) 全部失败：返回合并错误，且不残留半解析结果
	src, err = fetchManifest([]string{srv.URL + "/missing.xml", srv.URL + "/bad.xml"}, &ux)
	if err == nil || src != "" {
		t.Fatalf("全部失败应报错: src=%q err=%v", src, err)
	}
	if !strings.Contains(err.Error(), "404") || !strings.Contains(err.Error(), "主地址") ||
		!strings.Contains(err.Error(), "保底地址") {
		t.Fatalf("合并错误应包含各地址失败原因（按角色标识）: %v", err)
	}
	// 脱敏：错误文案里不得出现具体 URL
	if strings.Contains(err.Error(), "http://") || strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("错误文案不应出现具体地址: %v", err)
	}
	if ux.Version != "" {
		t.Fatalf("失败后不应残留解析结果: %+v", ux)
	}
}

func TestFetchParse404(t *testing.T) {
	// 用本地假清单验证 404 处理路径（不依赖外网）。
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ok.xml" {
			w.Write([]byte(`<update><version>9.9.9</version><url>u</url></update>`))
			return
		}
		http.Error(w, "404 page not found", http.StatusNotFound)
	}))
	defer srv.Close()

	var ux updateXML
	if err := fetchParse(srv.URL+"/ok.xml", &ux); err != nil || ux.Version != "9.9.9" {
		t.Fatalf("fetch ok.xml: err=%v ux=%+v", err, ux)
	}
	if err := fetchParse(srv.URL+"/missing.xml", &ux); err == nil ||
		!strings.Contains(err.Error(), "404") {
		t.Fatalf("404 应返回可读错误, got %v", err)
	}
}

// TestStripURLs 日志/错误文案脱敏：具体清单地址一律替换为「清单地址」。
func TestStripURLs(t *testing.T) {
	in := `全部地址不可用（http://www.pbnas.com/developer/x-watch/update.xml: 清单不可用（HTTP 404）；` +
		`https://example.com/a.xml?x=1: Get "https://example.com/a.xml": dial tcp 1.2.3.4:80: connect refused）`
	out := stripURLs(in)
	if strings.Contains(out, "http://") || strings.Contains(out, "https://") || strings.Contains(out, "pbnas.com") {
		t.Fatalf("脱敏失败: %s", out)
	}
	if !strings.Contains(out, "清单地址") || !strings.Contains(out, "HTTP 404") {
		t.Fatalf("脱敏后应保留关键信息: %s", out)
	}
}
