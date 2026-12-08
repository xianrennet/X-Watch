//go:build windows

package master

// Windows 主控本机资源采集：kernel32 / iphlpapi 调用，无外部命令。

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"x-watch/internal/common"
)

var (
	hostKernel32             = windows.NewLazySystemDLL("kernel32.dll")
	hostGlobalMemoryStatusEx = hostKernel32.NewProc("GlobalMemoryStatusEx")
	hostGetTickCount64       = hostKernel32.NewProc("GetTickCount64")
	hostGetSystemTimes       = hostKernel32.NewProc("GetSystemTimes")
	hostIPHlpAPI             = windows.NewLazySystemDLL("iphlpapi.dll")
)

type hostMemStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

type hostCPUTimes struct{ idle, kernel, user uint64 }

func hostFiletimeU64(ft windows.Filetime) uint64 {
	return uint64(ft.HighDateTime)<<32 | uint64(ft.LowDateTime)
}

func hostOS() (string, string) {
	v := windows.RtlGetVersion()
	if v == nil {
		return "Windows", runtime.GOOS
	}
	return "Windows", fmt.Sprintf("%d.%d.%d", v.MajorVersion, v.MinorVersion, v.BuildNumber)
}

func hostCPUModel() string {
	return strings.TrimSpace(os.Getenv("PROCESSOR_IDENTIFIER"))
}

func hostMemory() (uint64, uint64) {
	var ms hostMemStatusEx
	ms.Length = uint32(unsafe.Sizeof(ms))
	if r1, _, _ := hostGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&ms))); r1 != 0 {
		return ms.TotalPhys, ms.TotalPhys - ms.AvailPhys
	}
	return 0, 0
}

func hostDisk() (uint64, uint64) {
	exe, err := os.Executable()
	if err != nil {
		return 0, 0
	}
	vol := filepath.VolumeName(exe)
	if vol == "" {
		vol = "C:"
	}
	p, err := windows.UTF16PtrFromString(vol + `\`)
	if err != nil {
		return 0, 0
	}
	var freeAvail, total, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(p, &freeAvail, &total, &totalFree); err != nil {
		return 0, 0
	}
	if total > freeAvail {
		return total, total - freeAvail
	}
	return total, 0
}

func hostReadCPUTimes() hostCPUTimes {
	var idle, kernel, user windows.Filetime
	r1, _, _ := hostGetSystemTimes.Call(
		uintptr(unsafe.Pointer(&idle)),
		uintptr(unsafe.Pointer(&kernel)),
		uintptr(unsafe.Pointer(&user)))
	if r1 == 0 {
		return hostCPUTimes{}
	}
	return hostCPUTimes{hostFiletimeU64(idle), hostFiletimeU64(kernel), hostFiletimeU64(user)}
}

func hostCPUPercent(d time.Duration) float64 {
	a := hostReadCPUTimes()
	time.Sleep(d)
	b := hostReadCPUTimes()
	dt := (b.kernel + b.user) - (a.kernel + a.user)
	if dt == 0 {
		return 0
	}
	return float64(dt-(b.idle-a.idle)) / float64(dt) * 100
}

func hostLoad() string { return "" }

func hostUptimeSec() uint64 {
	if r1, _, _ := hostGetTickCount64.Call(); r1 != 0 {
		return uint64(r1) / 1000
	}
	return 0
}

// hostNetBytes 汇总全部非虚拟网卡的累计收发字节，并返回网卡标称速率合计（bit/s）。
// 通过 iphlpapi GetIfTable2（MIB_IF_ROW2）枚举：64 位计数器不回绕、64 位速率
// 不会像旧 32 位 GetIfTable 那样把 10Gbps 溢出成"速率未知"，虚拟/克隆网卡按
// 连接名与驱动描述识别剔除（Hyper-V vEthernet、WSL、WFP/QoS 克隆行等）。
func hostNetBytes() (uint64, uint64, uint64) {
	var rx, tx, linkBps uint64
	for _, r := range common.WinIfRows() {
		if !r.OperUp || !r.MediaConnect {
			continue
		}
		if common.IsVirtualIfRow(r) {
			continue
		}
		rx += r.InOctets
		tx += r.OutOctets
		linkBps += r.TxSpeed
	}
	return rx, tx, linkBps
}
