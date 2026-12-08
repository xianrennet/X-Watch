//go:build windows

package common

import "testing"

// TestIsVirtualAdapterName 回归：Hyper-V vEthernet / WSL 等带真实 MAC 的虚拟适配器
// 必须按连接名/驱动描述剔除；真实物理网卡连接名（Trunk / wan-5 等）必须保留。
func TestIsVirtualAdapterName(t *testing.T) {
	cases := []struct {
		name     string
		friendly string
		desc     string
		want     bool
	}{
		{"Hyper-V 虚拟交换机", "vEthernet (WAN-Trunk)", "Hyper-V Virtual Ethernet Adapter", true},
		{"Hyper-V 默认交换机", "vEthernet (Default Switch)", "Hyper-V Virtual Ethernet Adapter", true},
		{"WSL 虚拟网卡", "vEthernet (WSL)", "Hyper-V Virtual Ethernet Adapter", true},
		{"物理网卡 Trunk", "Trunk", "QLogic BCM5716 Gigabit Ethernet", false},
		{"物理网卡 wan-5", "wan-5", "QLogic BCM5716 Gigabit Ethernet", false},
		{"Trunk 名称不误伤", "Trunk", "", false},
		{"VirtIO 虚拟机物理网卡", "以太网", "Red Hat VirtIO Ethernet Adapter", false},
		{"TAP 适配器", "以太网 2", "TAP-Windows Adapter V9", true},
		{"VPN 拨号", "VPN 连接", "WAN Miniport (SSTP)", true},
		{"Wi-Fi Direct 虚拟", "本地连接* 1", "Microsoft Wi-Fi Direct Virtual Adapter", true},
		{"VMware 虚拟", "VMware Network Adapter VMnet1", "VMware Virtual Ethernet Adapter for VMnet1", true},
	}
	for _, c := range cases {
		if got := IsVirtualAdapterName(c.friendly, c.desc); got != c.want {
			t.Errorf("%s: IsVirtualAdapterName(%q,%q)=%v, want %v", c.name, c.friendly, c.desc, got, c.want)
		}
	}
}
