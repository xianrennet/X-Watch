//go:build linux

package agent

// OpenWrt（路由器系统）兼容适配。
//
// OpenWrt 的 /proc 基本完整，静态 Go 二进制可直接运行，但与 PC 发行版有四处差异：
//   1. /proc/cpuinfo 是 MIPS/ARM 格式（system type / cpu model / Hardware），没有 "model name"；
//   2. 老内核可能没有 MemAvailable，需按 MemFree+Buffers+Cached 估算；
//   3. 主 LAN 口叫 br-lan（通用实现会当 Docker 网桥跳过），且 DSA 从属口与 CPU 口
//      和桥重复计数，汇总流量会翻倍或恒为 0；
//   4. 温度传感器通常只有一个 SoC/thermal_zone，类型名不含 cpu/soc（如 mt7621）。
// 这里做针对性兜底，不改变普通 Linux 主机上的既有行为。

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

var (
	openwrtOnce sync.Once
	openwrtHost bool
)

// isOpenWrt 检测是否运行在 OpenWrt 上（结果缓存，避免每次心跳重复读文件）。
// 判定：/etc/openwrt_release（最权威）→ /etc/os-release 含 openwrt → procd + /etc/rc.common。
func isOpenWrt() bool {
	openwrtOnce.Do(func() {
		if _, err := os.Stat("/etc/openwrt_release"); err == nil {
			openwrtHost = true
			return
		}
		if b, err := os.ReadFile("/etc/os-release"); err == nil {
			if strings.Contains(strings.ToLower(string(b)), "openwrt") {
				openwrtHost = true
				return
			}
		}
		if _, err := os.Stat("/etc/rc.common"); err == nil {
			if _, err2 := os.Stat("/sbin/procd"); err2 == nil {
				openwrtHost = true
			}
		}
	})
	return openwrtHost
}

// openwrtOSName 返回带版本与代号的系统名，如 "OpenWrt 23.05.3 r23809-... "。
func openwrtOSName() string {
	if b, err := os.ReadFile("/etc/openwrt_release"); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "DISTRIB_DESCRIPTION=") {
				v := strings.Trim(strings.TrimPrefix(line, "DISTRIB_DESCRIPTION="), `'"`)
				if v != "" {
					return v
				}
			}
		}
		// 没有 DESCRIPTION 时用 ID + RELEASE + REVISION 拼一个
		kv := map[string]string{}
		for _, line := range strings.Split(string(b), "\n") {
			if i := strings.Index(line, "="); i > 0 {
				kv[strings.TrimSpace(line[:i])] = strings.Trim(strings.TrimSpace(line[i+1:]), `'"`)
			}
		}
		if kv["DISTRIB_ID"] != "" {
			s := kv["DISTRIB_ID"]
			if kv["DISTRIB_RELEASE"] != "" {
				s += " " + kv["DISTRIB_RELEASE"]
			}
			return s
		}
	}
	return readOSNameOr("OpenWrt")
}

// readOSNameOr 读取 /etc/os-release 的 PRETTY_NAME，缺失时返回 def。
func readOSNameOr(def string) string {
	for _, line := range strings.Split(readTrim("/etc/os-release"), "\n") {
		if strings.HasPrefix(line, "PRETTY_NAME=") {
			return strings.Trim(strings.TrimPrefix(line, "PRETTY_NAME="), `"`)
		}
	}
	return def
}

// openwrtCPUFallback 从 /proc/cpuinfo 读取路由器 CPU 描述（MIPS/ARM 字段）。
// 按信息量优先级取第一个可读字段；纯数字（MIPS 的 "processor : 0"）跳过。
func openwrtCPUFallback() string {
	b, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return ""
	}
	vals := map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		i := strings.Index(line, ":")
		if i <= 0 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(line[:i]))
		v := strings.TrimSpace(line[i+1:])
		if v == "" {
			continue
		}
		if _, ok := vals[k]; !ok {
			vals[k] = v
		}
	}
	for _, k := range []string{"model name", "hardware", "system type", "cpu model", "machine", "soc"} {
		if v := vals[k]; v != "" {
			if _, e := strconv.Atoi(v); e != nil { // 排除纯数字编号
				return v
			}
		}
	}
	return ""
}

// openwrtNetStats 修正 OpenWrt 网卡流量统计，避免两类错误：
//   - 通用实现跳过所有 br-* 前缀，而 OpenWrt 的主 LAN 口正是 br-lan → 流量恒为 0；
//   - DSA/swconfig 下从属口（lan1..4、eth0.1）与 CPU 口（eth0）会和桥重复累加 → 翻倍。
//
// 规则：存在 br-* 时，只统计桥接口 + WAN/拨号/隧道类接口 + VLAN 子接口（含 "."）；
// 若除桥之外一个都没匹配到，则回退全量统计（宁可略有重复，也不能漏掉上行流量）。
// 无桥的纯路由模式按通用全量统计。
func openwrtNetStats() (rx, tx uint64, per map[string][2]uint64) {
	per = map[string][2]uint64{}
	b, err := os.ReadFile("/proc/net/dev")
	if err != nil {
		return 0, 0, per
	}
	type dev struct {
		name string
		r, t uint64
	}
	var all []dev
	for _, line := range strings.Split(string(b), "\n") {
		i := strings.Index(line, ":")
		if i < 0 {
			continue
		}
		name := strings.TrimSpace(line[:i])
		if name == "lo" || strings.HasPrefix(name, "veth") ||
			strings.HasPrefix(name, "docker") || strings.HasPrefix(name, "ifb") {
			continue
		}
		f := strings.Fields(line[i+1:])
		if len(f) < 9 {
			continue
		}
		r, _ := strconv.ParseUint(f[0], 10, 64)
		t, _ := strconv.ParseUint(f[8], 10, 64)
		all = append(all, dev{name: name, r: r, t: t})
	}
	hasBridge := false
	for _, d := range all {
		if strings.HasPrefix(d.name, "br-") {
			hasBridge = true
			break
		}
	}
	chosen := all
	if hasBridge {
		var filtered []dev
		for _, d := range all {
			if openwrtWantedIface(d.name) {
				filtered = append(filtered, d)
			}
		}
		if len(filtered) > 1 {
			chosen = filtered
		}
	}
	for _, d := range chosen {
		rx += d.r
		tx += d.t
		per[d.name] = [2]uint64{d.r, d.t}
	}
	return rx, tx, per
}

func openwrtWantedIface(name string) bool {
	n := strings.ToLower(name)
	if strings.HasPrefix(n, "br-") {
		return true
	}
	if strings.Contains(n, ".") { // VLAN 子接口，典型如 eth0.2 = WAN
		return true
	}
	for _, k := range []string{"wan", "pppoe", "wwan", "tun", "tap", "wg", "vpn",
		"lte", "modem", "qmi", "mbim", "6in4", "gre", "l2tp", "pptp", "usb", "wwan"} {
		if strings.Contains(n, k) {
			return true
		}
	}
	return false
}

// openwrtSoCTemp 路由器 SoC 温度兜底：thermal_zone 类型常不含 cpu/soc（如 "mt7621"、
// "soc_thermal"），通用 readLinuxCPUTemp 会漏掉。取所有热区最大值，再回退 hwmon。
func openwrtSoCTemp() float64 {
	var best float64
	if paths, err := filepath.Glob("/sys/class/thermal/thermal_zone*/temp"); err == nil {
		for _, p := range paths {
			if v := readTempInput(p); v > best {
				best = v
			}
		}
	}
	if best > 0 {
		return best
	}
	if paths, err := filepath.Glob("/sys/class/hwmon/hwmon*/temp*_input"); err == nil {
		for _, p := range paths {
			if v := readTempInput(p); v > best {
				best = v
			}
		}
	}
	return best
}
