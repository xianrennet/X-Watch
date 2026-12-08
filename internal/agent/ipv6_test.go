package agent

import (
	"testing"
	"time"

	"x-watch/internal/common"
)

func TestIPFamilyHelpers(t *testing.T) {
	if got := ipFamilyFlag(common.IPVersionIPv4); got != "-4" {
		t.Errorf("ipv4 flag=%q", got)
	}
	if got := ipFamilyFlag(common.IPVersionIPv6); got != "-6" {
		t.Errorf("ipv6 flag=%q", got)
	}
	if got := ipFamilyFlag(""); got != "" {
		t.Errorf("auto flag=%q", got)
	}
	if got := dialNetwork("v6"); got != "tcp6" {
		t.Errorf("dialNetwork(v6)=%q", got)
	}
	if got := dialNetwork("4"); got != "tcp4" {
		t.Errorf("dialNetwork(4)=%q", got)
	}
	if got := mtrFamilyFlag("example.com", "ipv6"); got != "-6" {
		t.Errorf("mtr ipv6 flag=%q", got)
	}
	if got := mtrFamilyFlag("2400:3200::1", ""); got != "-6" {
		t.Errorf("mtr auto IPv6 literal flag=%q", got)
	}
}

func TestLookupIPsForFamily(t *testing.T) {
	if got := lookupIPsFor("127.0.0.1", common.IPVersionIPv6); got != "" {
		t.Errorf("IPv4 字面量不应匹配 IPv6 任务: %q", got)
	}
	if got := lookupIPsFor("::1", common.IPVersionIPv4); got != "" {
		t.Errorf("IPv6 字面量不应匹配 IPv4 任务: %q", got)
	}
	if got := lookupIPsFor("::1", common.IPVersionIPv6); got != "::1" {
		t.Errorf("IPv6 字面量应匹配 IPv6 任务: %q", got)
	}
}

func TestSameTaskDetectsIPVersionChange(t *testing.T) {
	base := common.TaskAssignment{}
	base.Task.Type = "ping"
	base.ResolvedTarget = "1.2.3.4"
	base.IPVersion = common.IPVersionIPv4

	same := base
	same.IPVersion = common.IPVersionIPv4
	if !sameTask(base, same) {
		t.Error("相同地址族的任务应判定为 same")
	}

	changed := base
	changed.IPVersion = common.IPVersionIPv6
	if sameTask(base, changed) {
		t.Error("v4→v6 地址族变化必须判定为不同（重建 worker），否则沿用旧协议探测")
	}

	auto := base
	auto.IPVersion = common.IPVersionAuto
	if sameTask(base, auto) {
		t.Error("v4→自动地址族变化也必须重建 worker")
	}
}

func TestLookupCacheSeparatesFamilies(t *testing.T) {
	const host = "family-cache.example"
	resolveCacheMu.Lock()
	resolveCache[host+"|"+common.IPVersionIPv4] = resolveCacheEntry{ips: "203.0.113.7", at: time.Now()}
	resolveCacheMu.Unlock()
	defer func() {
		resolveCacheMu.Lock()
		delete(resolveCache, host+"|"+common.IPVersionIPv4)
		delete(resolveCache, host+"|"+common.IPVersionIPv6)
		resolveCacheMu.Unlock()
	}()
	if got := cachedLookupIPsFor("https://"+host+"/", common.IPVersionIPv4); got != "203.0.113.7" {
		t.Errorf("IPv4 缓存命中失败: %q", got)
	}
	// IPv6 不能复用 IPv4 缓存；域名不可解析时返回空串而不是命中旧值。
	if got := cachedLookupIPsFor("https://"+host+"/", common.IPVersionIPv6); got == "203.0.113.7" {
		t.Errorf("IPv6 不应复用 IPv4 缓存: %q", got)
	}
}
