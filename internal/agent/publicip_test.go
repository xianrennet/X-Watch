package agent

import (
	"testing"
	"time"
)

// TestNextPublicCheck 验证内网节点公网出口的复查周期为 1 小时，
// 只有「首次查询失败且尚无缓存」才允许短重试。
func TestNextPublicCheck(t *testing.T) {
	if publicIPRefresh != time.Hour {
		t.Fatalf("公网出口复查周期为 %v，期望 1 小时", publicIPRefresh)
	}
	if publicIPRetry >= publicIPRefresh {
		t.Fatalf("失败重试间隔 %v 不应不短于复查周期 %v", publicIPRetry, publicIPRefresh)
	}
	now := time.Now()
	cases := []struct {
		name     string
		success  bool
		hasCache bool
		want     time.Duration
	}{
		{"查询成功", true, false, publicIPRefresh},
		{"成功且已有缓存", true, true, publicIPRefresh},
		{"已有缓存但查询失败", false, true, publicIPRefresh},
		{"首次查询失败", false, false, publicIPRetry},
	}
	for _, c := range cases {
		got := nextPublicCheck(now, c.success, c.hasCache).Sub(now)
		if got != c.want {
			t.Errorf("%s: 下次检测间隔=%v want %v", c.name, got, c.want)
		}
	}
}

// TestPublicIPRefreshOncePerHour 验证无私网地址的节点不访问外部服务，
// 且网卡状态复查同样按 1 小时调度；缓存有效期内不会重复触发检测。
func TestPublicIPRefreshOncePerHour(t *testing.T) {
	oldPrivate, oldFetch := privateAddrFn, fetchPublicIPFn
	defer func() { privateAddrFn, fetchPublicIPFn = oldPrivate, oldFetch }()
	privateAddrFn = func() bool { return false }
	fetchPublicIPFn = func() string {
		t.Error("无私网地址时不应发起公网出口查询")
		return ""
	}

	a := &Agent{pubIP: "203.0.113.7"}
	start := time.Now()
	if got := a.publicIP(); got != "203.0.113.7" {
		t.Fatalf("应返回缓存的公网出口，实际 %q", got)
	}
	if d := a.pubNext.Sub(start); d < 59*time.Minute || d > time.Hour+time.Minute {
		t.Errorf("下次检测间隔=%v，期望约 1 小时", d)
	}
	before := a.pubNext
	if got := a.publicIP(); got != "203.0.113.7" || !a.pubNext.Equal(before) {
		t.Error("缓存有效期内不应重复触发检测")
	}
}

// TestPublicIPAsyncRefresh 用桩函数验证 IPv4 / IPv6 查询成功后按 1 小时
// 排下一次检测，首次失败则按短间隔重试，全过程不访问真实外部服务。
func TestPublicIPAsyncRefresh(t *testing.T) {
	oldPrivate, oldV4, oldV6 := privateAddrFn, fetchPublicIPFn, fetchPublicIPv6Fn
	defer func() {
		privateAddrFn, fetchPublicIPFn, fetchPublicIPv6Fn = oldPrivate, oldV4, oldV6
	}()
	privateAddrFn = func() bool { return true }
	fetchPublicIPFn = func() string { return "198.51.100.9" }
	fetchPublicIPv6Fn = func() string { return "2400:3200::1" }

	wait := func(label string, read func() (string, time.Time), want string, near time.Duration) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			val, next := read()
			if val == want {
				if d := time.Until(next); d < near-time.Minute || d > near+time.Minute {
					t.Errorf("%s: 下次检测间隔=%v，期望约 %v", label, d, near)
				}
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
		t.Errorf("%s: 异步刷新未在 2 秒内完成", label)
	}

	a := &Agent{}
	a.publicIP()
	wait("IPv4 成功", func() (string, time.Time) {
		a.pubMu.Lock()
		defer a.pubMu.Unlock()
		return a.pubIP, a.pubNext
	}, "198.51.100.9", publicIPRefresh)

	b := &Agent{}
	b.publicIPv6("fc00::1") // ULA 地址，触发外部查询
	wait("IPv6 成功", func() (string, time.Time) {
		b.pubMu.Lock()
		defer b.pubMu.Unlock()
		return b.pubIP6, b.pubNext6
	}, "2400:3200::1", publicIPRefresh)

	fetchPublicIPFn = func() string { return "" }
	c := &Agent{}
	c.publicIP()
	waitNext := func() bool {
		c.pubMu.Lock()
		defer c.pubMu.Unlock()
		return time.Until(c.pubNext) <= publicIPRetry+time.Minute
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !waitNext() {
		time.Sleep(2 * time.Millisecond)
	}
	c.pubMu.Lock()
	d := time.Until(c.pubNext)
	c.pubMu.Unlock()
	if d > publicIPRetry+time.Minute || d < publicIPRetry-time.Minute {
		t.Errorf("首次失败后的重试间隔=%v，期望约 %v", d, publicIPRetry)
	}
}
