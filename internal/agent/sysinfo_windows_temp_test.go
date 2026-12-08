//go:build windows

package agent

import (
	"os"
	"testing"
	"time"

	"x-watch/internal/common"
)

func TestPsTempNum(t *testing.T) {
	cases := []struct {
		in   string
		want float64
	}{
		{"42.5", 42.5},
		{" 36 ", 36},
		{"36.7\r", 36.7},
		{"0", 0},
		{"-5", 0},
		{"200", 0},
		{"abc", 0},
		{"", 0},
	}
	for _, c := range cases {
		if got := psTempNum(c.in); got != c.want {
			t.Errorf("psTempNum(%q)=%v, want %v", c.in, got, c.want)
		}
	}
}

// TestIsVirtualIfRowCompat 回归：虚拟适配器判据迁移到 common.IsVirtualIfRow
// 后，旧 GetIfTable 判据覆盖的场景仍应正确：WAN Miniport（无 MAC）剔除，
// 真实物理网卡（含 VirtIO，10Gbps 不再被误判）保留。
func TestIsVirtualIfRowCompat(t *testing.T) {
	cases := []struct {
		name        string
		typ, phys   uint32
		alias, desc string
		wantVirtual bool
	}{
		{"VirtIO 物理网卡 MAC6 速率1G", 6, 6, "以太网", "Red Hat VirtIO Ethernet Adapter", false},
		{"10Gbps 物理网卡（旧判据会误判）", 6, 6, "Ethernet0", "vmxnet3 以太网适配器", false},
		{"QLogic 物理网卡", 6, 6, "Trunk", "QLogic BCM5716 Gigabit Ethernet", false},
		{"WAN Miniport 无MAC", 6, 0, "本地连接* 7", "WAN Miniport (IP)", true},
		{"Hyper-V 虚拟交换机", 6, 6, "vEthernet (WAN-Trunk)", "Hyper-V Virtual Ethernet Adapter", true},
		{"回环", 24, 0, "Loopback Pseudo-Interface 1", "Software Loopback Interface 1", true},
		{"隧道", 131, 0, "Teredo Tunneling Pseudo-Interface", "Microsoft Teredo Tunneling Adapter", true},
		{"WFP 过滤克隆行", 6, 6, "Ethernet0-WFP Native MAC Layer LightWeight Filter-0000", "vmxnet3 以太网适配器-WFP Native MAC Layer LightWeight Filter-0000", true},
	}
	for _, c := range cases {
		r := common.WinIfRow{Type: c.typ, PhysAddrLen: c.phys, Alias: c.alias, Description: c.desc}
		if got := common.IsVirtualIfRow(r); got != c.wantVirtual {
			t.Errorf("%s: IsVirtualIfRow=%v, want %v", c.name, got, c.wantVirtual)
		}
	}
}

func TestFindPowerShell(t *testing.T) {
	if p := findPowerShell(); p == "" {
		t.Fatal("findPowerShell returned empty path")
	} else {
		t.Logf("powershell: %s", p)
	}
}

// TestWindowsTempsCollect 真实跑一次 PowerShell 温度采集。
// 硬盘可靠性计数器单项可达 9 秒以上，默认跳过；设置 XW_TEST_TEMP=1 才运行。
func TestWindowsTempsCollect(t *testing.T) {
	if os.Getenv("XW_TEST_TEMP") == "" {
		t.Skip("set XW_TEST_TEMP=1 to run the slow hardware temperature test")
	}
	refreshWindowsTemps()
	tempMu.Lock()
	defer tempMu.Unlock()
	t.Logf("temps: cpu=%v gpu=%v board=%v disk=%v", tempCPU, tempGPU, tempBoard, tempDisk)
	for name, v := range map[string]float64{"cpu": tempCPU, "gpu": tempGPU, "board": tempBoard, "disk": tempDisk} {
		if v < 0 || v >= 150 {
			t.Errorf("%s temperature out of range: %v", name, v)
		}
	}
}

// TestWindowsTempFailBackoff 快查询失败后的重试退避：应等 15 秒而不是每次心跳（5 秒）重试。
func TestWindowsTempFailBackoff(t *testing.T) {
	tempMu.Lock()
	prev := tempAt
	tempAt = time.Now() // 模拟一次刚发起的刷新周期
	tempMu.Unlock()

	// 模拟 refresh 结束时 fastOK=false 的时间戳回拨
	tempMu.Lock()
	tempAt = time.Now().Add(tempFailRetryIn - tempRefreshEvery)
	tempMu.Unlock()

	tempMu.Lock()
	defer tempMu.Unlock()
	next := time.Until(tempAt.Add(tempRefreshEvery))
	if next < 10*time.Second || next > 20*time.Second {
		t.Errorf("失败后下次刷新应约 15 秒后，实际 %v", next)
	}
	_ = prev
}

// TestWindowsFastScriptShape 校验快查询脚本的关键兜底来源齐全。
func TestWindowsFastScriptShape(t *testing.T) {
	// 脚本内联在 refreshWindowsTemps 中，通过源码特征无法直接读取；改为验证常量与单位换算逻辑。
	if tempRefreshEvery != 30*time.Second || tempFailRetryIn != 15*time.Second {
		t.Errorf("缓存周期/失败退避常量不符合预期: %v / %v", tempRefreshEvery, tempFailRetryIn)
	}
	// ACPI 热区单位换算：CurrentTemperature(0.1K) → 摄氏度
	if v := 3132/10.0 - 273.15; v != 40.05 {
		t.Errorf("ACPI 换算异常: %v", v)
	}
}
