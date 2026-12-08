package agent

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestParsePingOutputAlpine 覆盖 Alpine/busybox 与 GNU iputils 两种 ping 输出格式。
func TestParsePingOutputAlpine(t *testing.T) {
	cases := []struct {
		name     string
		text     string
		wantLoss float64
		hasStats bool
	}{
		{
			name:     "busybox 0% loss",
			text:     "PING 1.2.3.4 (1.2.3.4): 56 data bytes\n\n--- 1.2.3.4 ping statistics ---\n10 packets transmitted, 10 packets received, 0% packet loss\nround-trip min/avg/max = 10.000/12.500/15.000 ms\n",
			wantLoss: 0,
			hasStats: true,
		},
		{
			name:     "busybox 100% loss",
			text:     "--- 1.2.3.4 ping statistics ---\n10 packets transmitted, 0 packets received, 100% packet loss\n",
			wantLoss: 100,
			hasStats: true,
		},
		{
			name:     "iputils 0% loss",
			text:     "--- 1.2.3.4 ping statistics ---\n10 packets transmitted, 10 received, 0% packet loss, time 9014ms\nrtt min/avg/max/mdev = 10.000/12.000/14.000/1.000 ms\n",
			wantLoss: 0,
			hasStats: true,
		},
		{
			name:     "iputils 30% loss",
			text:     "10 packets transmitted, 7 received, 30% packet loss, time 9014ms\n",
			wantLoss: 30,
			hasStats: true,
		},
		{
			name:     "busybox error no stats",
			text:     "ping: bad address 'no-such-host'\n",
			wantLoss: 0,
			hasStats: false,
		},
		{
			name:     "invalid option no stats",
			text:     "ping: invalid option -- i\nBusyBox v1.36.1 ping usage\n",
			wantLoss: 0,
			hasStats: false,
		},
	}
	for _, c := range cases {
		loss, _ := parsePingOutput(c.text, false)
		if loss != c.wantLoss {
			t.Errorf("%s: loss=%v want %v", c.name, loss, c.wantLoss)
		}
		if got := pingHasStats(c.text); got != c.hasStats {
			t.Errorf("%s: hasStats=%v want %v", c.name, got, c.hasStats)
		}
	}
}

func TestIsIPv6Literal(t *testing.T) {
	cases := map[string]bool{
		"2400:3200::1":       true,
		"[2400:3200::1]":     true,
		"fe80::1%eth0":       true,
		"::1":                true,
		"example.com":        false,
		"192.168.1.1":        false,
		"www.baidu.com:443":  false,
		"https://pbnas.com/": false,
	}
	for in, want := range cases {
		if got := isIPv6Literal(in); got != want {
			t.Errorf("isIPv6Literal(%q)=%v want %v", in, got, want)
		}
	}
}

func TestHostPort(t *testing.T) {
	cases := []struct {
		host string
		port int
		want string
	}{
		{"example.com", 80, "example.com:80"},
		{"192.168.1.1", 8080, "192.168.1.1:8080"},
		{"2400:3200::1", 80, "[2400:3200::1]:80"},     // IPv6 字面量自动加方括号
		{"[2400:3200::1]", 443, "[2400:3200::1]:443"}, // 已带括号不重复
		{"example.com:8443", 80, "example.com:8443"},  // 已带端口原样返回
		{"[2400:3200::1]:8443", 80, "[2400:3200::1]:8443"},
		{"2400:3200::1", 0, "[2400:3200::1]"}, // 无端口时仅加括号
		{"example.com", 0, "example.com"},
	}
	for _, c := range cases {
		if got := hostPort(c.host, c.port); got != c.want {
			t.Errorf("hostPort(%q,%d)=%q want %q", c.host, c.port, got, c.want)
		}
	}
}

func TestIsGlobalIPv6(t *testing.T) {
	cases := map[string]bool{
		"2400:3200::1": true,
		"fe80::1":      false,
		"fd00::1":      false,
		"::1":          false,
		"192.168.1.1":  false,
		"2001:db8::1":  true, // 文档地址，按全球单播处理（IsPrivate 不覆盖）
		"":             false,
	}
	for in, want := range cases {
		if got := isGlobalIPv6(in); got != want {
			t.Errorf("isGlobalIPv6(%q)=%v want %v", in, got, want)
		}
	}
}

// TestHostOf 覆盖 URL / 域名 / 带端口 / IPv6 字面量等目标形式。
func TestHostOf(t *testing.T) {
	cases := map[string]string{
		"https://www.baidu.com":           "www.baidu.com",
		"http://www.baidu.com/index.html": "www.baidu.com",
		"www.baidu.com":                   "www.baidu.com",
		"www.baidu.com:8443":              "www.baidu.com",
		"https://1.2.3.4:8443/path?x=1":   "1.2.3.4",
		"192.168.1.1":                     "192.168.1.1",
		"2400:3200::1":                    "2400:3200::1",
		"[2400:3200::1]:443":              "2400:3200::1",
		"https://user:pwd@example.com/a":  "example.com",
	}
	for in, want := range cases {
		if got := hostOf(in); got != want {
			t.Errorf("hostOf(%q)=%q want %q", in, got, want)
		}
	}
}

func TestJoinResolvedIPs(t *testing.T) {
	got := joinResolvedIPs([]string{"2400:3200::1", "1.2.3.4", "1.2.3.4", "", "5.6.7.8", " 2400:3200::1 "})
	want := "1.2.3.4, 5.6.7.8, 2400:3200::1" // 去重 + IPv4 优先
	if got != want {
		t.Errorf("joinResolvedIPs=%q want %q", got, want)
	}
	if lookupIPs("192.168.1.1") != "192.168.1.1" {
		t.Error("IP 字面量目标应直接返回自身")
	}
}

// TestCachedLookupIPs 域名解析结果 12 小时刷新一次：命中缓存时不再发起 DNS 查询，过期后重新解析。
func TestCachedLookupIPs(t *testing.T) {
	const host = "cached-no-such-host.example"
	resolveCacheMu.Lock()
	delete(resolveCache, host+"|")
	resolveCache[host+"|"] = resolveCacheEntry{ips: "203.0.113.7", at: time.Now()}
	resolveCacheMu.Unlock()
	defer func() {
		resolveCacheMu.Lock()
		delete(resolveCache, host+"|")
		resolveCacheMu.Unlock()
	}()
	if got := cachedLookupIPs("https://" + host + "/path"); got != "203.0.113.7" {
		t.Errorf("缓存命中应返回 %q，实际 %q", "203.0.113.7", got)
	}
	if resolveCacheTTL != 12*time.Hour {
		t.Errorf("解析缓存 TTL=%v，期望 12 小时", resolveCacheTTL)
	}

	// 缓存时间超过 12 小时后应重新解析 localhost，而不是继续返回旧值
	resolveCacheMu.Lock()
	resolveCache["localhost|"] = resolveCacheEntry{ips: "203.0.113.7", at: time.Now().Add(-24 * time.Hour)}
	resolveCacheMu.Unlock()
	defer func() {
		resolveCacheMu.Lock()
		delete(resolveCache, "localhost|")
		resolveCacheMu.Unlock()
	}()
	if got := cachedLookupIPs("localhost"); got == "203.0.113.7" {
		t.Error("缓存过期后应重新解析，而不是继续返回旧值")
	}
}

// TestProbeDNSResolvedIP DNS 探测上报本节点实际解析结果（localhost 本地可解析，不依赖外网）。
func TestProbeDNSResolvedIP(t *testing.T) {
	out := probeDNS("localhost", "")
	if !out.ok {
		t.Skipf("本机 localhost 解析不可用：%s", out.detail)
	}
	if out.resolvedIP == "" {
		t.Fatal("DNS 探测未上报 resolvedIP")
	}
}

// TestProbeHTTPResolvedIP HTTP 探测上报实际连接到的远端 IP，而不是域名字符串。
func TestProbeHTTPResolvedIP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	out := probeHTTP(srv.URL, 0, "", "", 0)
	if !out.ok {
		t.Fatalf("本地 HTTP 探测失败：%s", out.detail)
	}
	if !strings.Contains(out.resolvedIP, "127.0.0.1") && !strings.Contains(out.resolvedIP, "::1") {
		t.Errorf("HTTP 探测 resolvedIP=%q，期望含本地回环 IP", out.resolvedIP)
	}
}

// TestProbeTCPResolvedIP TCP 探测上报实际连接的远端 IP。
func TestProbeTCPResolvedIP(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("本地监听失败: %v", err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	out := probeTCP("127.0.0.1", port)
	if !out.ok {
		t.Fatalf("本地 TCP 探测失败：%s", out.detail)
	}
	if out.resolvedIP != "127.0.0.1" {
		t.Errorf("TCP 探测 resolvedIP=%q，期望 127.0.0.1", out.resolvedIP)
	}
}
