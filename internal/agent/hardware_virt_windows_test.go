//go:build windows

package agent

import (
	"runtime"
	"testing"
)

// TestDetectVirtWindowsLive 在本机跑一次真实 WMI 查询，确保新增的
// Win32_ComputerSystemProduct / Win32_BIOS 查询不会让检测整体失败（返回空）。
func TestDetectVirtWindowsLive(t *testing.T) {
	k := detectVirtWindows()
	t.Logf("本机运行环境识别结果: %s", k)
	if k == "" {
		t.Fatal("detectVirtWindows 返回空值")
	}
}

// TestMemAndTopologyLive 本机验证：Win32_PhysicalMemory 与 CPU 拓扑查询可用。
func TestMemAndTopologyLive(t *testing.T) {
	phys, logical := readCPUTopologyWindows()
	t.Logf("CPU 拓扑: 物理 %d 核 / 逻辑 %d 线程（runtime.NumCPU=%d）", phys, logical, runtime.NumCPU())
	mods := readMemModulesWindows()
	t.Logf("内存条 %d 根: %+v", len(mods), mods)
	if phys <= 0 {
		t.Error("未读到物理核心数")
	}
	if len(mods) == 0 {
		t.Error("未读到内存条信息")
	}
}

// TestHWModelLive 本机验证：Win32_ComputerSystem / Win32_BaseBoard 型号查询。
func TestHWModelLive(t *testing.T) {
	m := readHWModelWindows()
	t.Logf("整机型号: %q（组装机过滤后为空属正常）", m)
}

// TestDiskPerLive 本机验证：逐盘 IO 实例展开 + 固定盘符兜底。
func TestDiskPerLive(t *testing.T) {
	list := readDiskRatesPer()
	t.Logf("逐盘 IO 序列: %+v", list)
	if len(list) == 0 {
		t.Error("未读到任何逐盘 IO 序列")
	}
}
