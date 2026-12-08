//go:build windows

package agent

// Windows 端硬件扩展指标采集（对标 Beszel）：CPU 频率、GPU 负载、电池、
// 虚拟化类型、启动时间、磁盘健康。风扇转速 Windows 极少暴露，不做采集。
//
// 与 Linux 版同样的原则：尽力采集、读不到就留空、外部命令异步缓存、绝不阻塞心跳。

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"x-watch/internal/common"
)

// ---------- CPU 频率（WMI Win32_Processor，单位 MHz） ----------

type wmiProcessor struct {
	CurrentClockSpeed uint32
	MaxClockSpeed     uint32
}

func readCPUFreqWindows() (cur, max float64) {
	var procs []wmiProcessor
	if !wmiQuery("root/cimv2", "SELECT CurrentClockSpeed,MaxClockSpeed FROM Win32_Processor", &procs) {
		return 0, 0
	}
	var sum float64
	var n int
	for _, p := range procs {
		if p.CurrentClockSpeed > 0 {
			sum += float64(p.CurrentClockSpeed)
			n++
		}
		if float64(p.MaxClockSpeed) > max {
			max = float64(p.MaxClockSpeed)
		}
	}
	if n > 0 {
		cur = sum / float64(n)
	}
	return cur, max
}

// ---------- CPU 拓扑 ----------

type wmiCPUTopology struct {
	NumberOfCores             uint32
	NumberOfLogicalProcessors uint32
}

// readCPUTopologyWindows 读取物理核心数与逻辑线程数（多路 CPU 累加）。
func readCPUTopologyWindows() (phys, logical int) {
	var procs []wmiCPUTopology
	if !wmiQuery("root/cimv2", "SELECT NumberOfCores,NumberOfLogicalProcessors FROM Win32_Processor", &procs) {
		return 0, 0
	}
	for _, p := range procs {
		phys += int(p.NumberOfCores)
		logical += int(p.NumberOfLogicalProcessors)
	}
	return phys, logical
}

// ---------- GPU ----------

type gpuSnapshot struct {
	model    string
	usage    float64
	memUsed  uint64
	memTotal uint64
	power    float64
}

var (
	gpuMu         sync.Mutex
	gpuAt         time.Time
	gpuRefreshing bool
	gpuCur        gpuSnapshot
)

const gpuRefreshEvery = 15 * time.Second

func readGPUInfo() gpuSnapshot {
	gpuMu.Lock()
	if time.Since(gpuAt) >= gpuRefreshEvery && !gpuRefreshing {
		gpuRefreshing = true
		gpuAt = time.Now()
		go refreshGPUInfoWindows()
	}
	s := gpuCur
	gpuMu.Unlock()
	return s
}

// findNvidiaSMI 定位 nvidia-smi：PATH → System32 → 旧版 NVSMI 目录。
func findNvidiaSMI() string {
	for _, p := range []string{
		`C:\Windows\System32\nvidia-smi.exe`,
		`C:\Program Files\NVIDIA Corporation\NVSMI\nvidia-smi.exe`,
		`C:\Program Files\NVIDIA Corporation\nvidia-smi.exe`,
	} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	if p, err := exec.LookPath("nvidia-smi.exe"); err == nil {
		return p
	}
	return ""
}

// refreshGPUInfoWindows 优先 nvidia-smi（可拿到使用率/显存/功耗），
// 没有 NVIDIA 驱动时退回 WMI Win32_VideoController 只取型号。
func refreshGPUInfoWindows() {
	defer func() {
		gpuMu.Lock()
		gpuRefreshing = false
		gpuMu.Unlock()
	}()

	if s, ok := gpuFromNvidiaSMI(); ok {
		gpuMu.Lock()
		gpuCur = s
		gpuMu.Unlock()
		return
	}
	if s, ok := gpuFromWMI(); ok {
		gpuMu.Lock()
		gpuCur = s
		gpuMu.Unlock()
	}
}

func gpuFromNvidiaSMI() (gpuSnapshot, bool) {
	bin := findNvidiaSMI()
	if bin == "" {
		return gpuSnapshot{}, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin,
		"--query-gpu=name,utilization.gpu,memory.used,memory.total,power.draw",
		"--format=csv,noheader,nounits").Output()
	if err != nil {
		return gpuSnapshot{}, false
	}
	var s gpuSnapshot
	found := false
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Split(line, ",")
		if len(f) < 4 {
			continue
		}
		name := strings.TrimSpace(f[0])
		if name == "" {
			continue
		}
		if s.model == "" {
			s.model = name
		}
		found = true
		if v, err := strconv.ParseFloat(strings.TrimSpace(f[1]), 64); err == nil && v > s.usage {
			s.usage = v
		}
		if v, err := strconv.ParseFloat(strings.TrimSpace(f[2]), 64); err == nil && v > 0 {
			s.memUsed += uint64(v) << 20
		}
		if v, err := strconv.ParseFloat(strings.TrimSpace(f[3]), 64); err == nil && v > 0 {
			s.memTotal += uint64(v) << 20
		}
		if len(f) >= 5 {
			if v, err := strconv.ParseFloat(strings.TrimSpace(f[4]), 64); err == nil && v > 0 {
				s.power += v
			}
		}
	}
	return s, found
}

type wmiVideoController struct {
	Name       string
	AdapterRAM uint32
}

// gpuFromWMI 无 NVIDIA 驱动时的兜底：只取显卡型号（AdapterRAM 为 32 位字段，
// 大显存会溢出，因此不用于展示显存）。
func gpuFromWMI() (gpuSnapshot, bool) {
	var cards []wmiVideoController
	if !wmiQuery("root/cimv2", "SELECT Name,AdapterRAM FROM Win32_VideoController", &cards) {
		return gpuSnapshot{}, false
	}
	var s gpuSnapshot
	for _, c := range cards {
		n := strings.TrimSpace(c.Name)
		if n == "" || strings.Contains(strings.ToLower(n), "basic display") ||
			strings.Contains(strings.ToLower(n), "remote display") {
			continue
		}
		if s.model == "" {
			s.model = n
		} else if !strings.Contains(s.model, n) {
			s.model += " / " + n
		}
	}
	return s, s.model != ""
}

// ---------- 电池 ----------

type systemPowerStatus struct {
	ACLineStatus        byte
	BatteryFlag         byte
	BatteryLifePercent  byte
	SystemStatusFlag    byte
	BatteryLifeTime     uint32
	BatteryFullLifeTime uint32
}

var procGetSystemPowerStatus = kernel32.NewProc("GetSystemPowerStatus")

// readBatteryWindows 用 GetSystemPowerStatus 读取电量与充放电状态。
// BatteryLifePercent=255 表示未知（台式机无电池）。
func readBatteryWindows() (int, string) {
	var st systemPowerStatus
	if r1, _, _ := procGetSystemPowerStatus.Call(uintptr(unsafe.Pointer(&st))); r1 == 0 {
		return -1, ""
	}
	if st.BatteryLifePercent == 255 || st.BatteryFlag == 128 { // 128 = 无系统电池
		return -1, ""
	}
	state := "unknown"
	switch {
	case st.ACLineStatus == 1 && st.BatteryFlag&8 != 0:
		state = "charging"
	case st.ACLineStatus == 1:
		state = "full"
	case st.ACLineStatus == 0:
		state = "discharging"
	}
	return int(st.BatteryLifePercent), state
}

// ---------- 虚拟化 ----------

type wmiComputerSystem struct {
	Manufacturer string
	Model        string
}

type wmiSystemProduct struct {
	Vendor string
	Name   string
}

type wmiHypervisor struct {
	HypervisorPresent bool
}

type wmiBIOS struct {
	Manufacturer      string
	SMBIOSBIOSVersion string
}

var (
	virtOnce sync.Once
	virtKind string
)

// readVirtWindows 依据 Win32_ComputerSystem / Win32_ComputerSystemProduct 的
// 厂商、型号与 BIOS 信息识别运行环境。结果不会变化，只探测一次。
//
// 阿里云 / 腾讯云等 ECS 的 DMI 里只有自家品牌（Manufacturer=Alibaba Cloud，
// Model=ecs.g6.large），不含 KVM/QEMU 字样，必须按云厂商单独识别，否则会误判为物理机。
func readVirtWindows() string {
	virtOnce.Do(func() { virtKind = detectVirtWindows() })
	return virtKind
}

func detectVirtWindows() string {
	var cs []wmiComputerSystem
	var prod []wmiSystemProduct
	okCS := wmiQuery("root/cimv2", "SELECT Manufacturer,Model FROM Win32_ComputerSystem", &cs)
	okProd := wmiQuery("root/cimv2", "SELECT Vendor,Name FROM Win32_ComputerSystemProduct", &prod)
	if !okCS && !okProd {
		return "physical"
	}
	parts := []string{}
	if okCS && len(cs) > 0 {
		parts = append(parts, cs[0].Manufacturer, cs[0].Model)
	}
	if okProd && len(prod) > 0 {
		parts = append(parts, prod[0].Vendor, prod[0].Name)
	}
	var bios []wmiBIOS
	if wmiQuery("root/cimv2", "SELECT Manufacturer,SMBIOSBIOSVersion FROM Win32_BIOS", &bios) && len(bios) > 0 {
		parts = append(parts, bios[0].Manufacturer, bios[0].SMBIOSBIOSVersion)
	}
	if k := detectVirtKind(parts...); k != "physical" {
		return k
	}
	// 厂商/型号是 "System manufacturer" 这类通用值时，HypervisorPresent 才是有效信号；
	// 品牌物理机（Dell/HP/浪潮…）即使开了 Hyper-V 角色也保持 physical。
	var hv []wmiHypervisor
	if len(parts) > 0 && genericVirtVendor(parts[0]) &&
		wmiQuery("root/cimv2", "SELECT HypervisorPresent FROM Win32_ComputerSystem", &hv) &&
		len(hv) > 0 && hv[0].HypervisorPresent {
		return "vm"
	}
	return "physical"
}

// ---------- 物理内存条 ----------

type wmiPhysicalMemory struct {
	Capacity             uint64
	Speed                uint32
	ConfiguredClockSpeed uint32
	SMBIOSMemoryType     uint32
	DeviceLocator        string
}

var (
	memOnce sync.Once
	memMods []common.MemModule
)

// readMemModulesWindows 读取每根内存条的容量 / 频率 / 类型；内存配置极少变化，只查一次。
func readMemModulesWindows() []common.MemModule {
	memOnce.Do(func() {
		var list []wmiPhysicalMemory
		if !wmiQuery("root/cimv2", "SELECT Capacity,Speed,ConfiguredClockSpeed,SMBIOSMemoryType,DeviceLocator FROM Win32_PhysicalMemory", &list) {
			return
		}
		mods := make([]common.MemModule, 0, len(list))
		for _, m := range list {
			if m.Capacity == 0 {
				continue
			}
			sp := int(m.ConfiguredClockSpeed) // 实际运行频率；为 0 时回退标称频率
			if sp == 0 {
				sp = int(m.Speed)
			}
			mods = append(mods, common.MemModule{
				Size:  m.Capacity,
				Speed: sp,
				Type:  memoryTypeName(m.SMBIOSMemoryType),
				Slot:  strings.TrimSpace(m.DeviceLocator),
			})
		}
		if len(mods) > 32 {
			mods = mods[:32]
		}
		memMods = mods
	})
	return memMods
}

// ---------- 整机型号 ----------

var (
	hwOnce  sync.Once
	hwModel string
)

// readHWModelWindows 读取整机型号（品牌机 / 服务器，如 Dell PowerEdge R740）。
// Win32_ComputerSystem 的 Manufacturer+Model 为空或占位串时回退 Win32_BaseBoard。
// 整机型号不变，只查一次。
func readHWModelWindows() string {
	hwOnce.Do(func() {
		var cs []wmiComputerSystem
		if wmiQuery("root/cimv2", "SELECT Manufacturer,Model FROM Win32_ComputerSystem", &cs) && len(cs) > 0 {
			hwModel = joinModelParts(cs[0].Manufacturer, cs[0].Model)
		}
		if hwModel == "" {
			var bb []struct {
				Manufacturer string
				Product      string
			}
			if wmiQuery("root/cimv2", "SELECT Manufacturer,Product FROM Win32_BaseBoard", &bb) && len(bb) > 0 {
				hwModel = joinModelParts(bb[0].Manufacturer, bb[0].Product)
			}
		}
	})
	return hwModel
}

// ---------- 磁盘健康 ----------

var (
	dhMu         sync.Mutex
	dhAt         time.Time
	dhRefreshing bool
	dhList       []common.DiskHealth
)

const diskHealthEvery = 120 * time.Second

func readDiskHealthWindows() []common.DiskHealth {
	dhMu.Lock()
	if time.Since(dhAt) >= diskHealthEvery && !dhRefreshing {
		dhRefreshing = true
		dhAt = time.Now()
		go refreshDiskHealthWindows()
	}
	out := dhList
	dhMu.Unlock()
	return out
}

// smartPS 查询物理磁盘健康：HealthStatus + 可靠性计数器（温度/通电小时/磨损）。
// 可靠性计数器需要管理员权限，普通权限下对应字段为空，不影响型号与健康状态的展示。
const smartPS = `Get-PhysicalDisk | ForEach-Object {
  $r = ($_ | Get-StorageReliabilityCounter -ErrorAction SilentlyContinue)
  $t=''; $h=''; $w=''
  if($r){ $t=$r.Temperature; $h=$r.PowerOnHours; $w=$r.Wear }
  Write-Output ($_.DeviceId + '|' + $_.Model + '|' + $_.HealthStatus + '|' + $t + '|' + $h + '|' + $w)
}`

func refreshDiskHealthWindows() {
	defer func() {
		dhMu.Lock()
		dhRefreshing = false
		dhMu.Unlock()
	}()

	lines, ok := runPSTemps(smartPS, 25*time.Second)
	if !ok {
		return
	}
	var list []common.DiskHealth
	for _, line := range lines {
		line = strings.TrimSpace(strings.TrimPrefix(line, "\ufeff"))
		if line == "" {
			continue
		}
		f := strings.Split(line, "|")
		if len(f) < 3 {
			continue
		}
		dh := common.DiskHealth{Name: "PhysicalDrive" + strings.TrimSpace(f[0]), Model: strings.TrimSpace(f[1])}
		switch strings.ToLower(strings.TrimSpace(f[2])) {
		case "healthy":
			dh.Health = "PASSED"
		case "warning", "unhealthy":
			dh.Health = "FAILED"
		default:
			dh.Health = "UNKNOWN"
		}
		if len(f) >= 4 {
			if v, err := strconv.ParseFloat(strings.TrimSpace(f[3]), 64); err == nil && v > 0 && v < 120 {
				dh.Temp = v
			}
		}
		if len(f) >= 5 {
			if v, err := strconv.Atoi(strings.TrimSpace(f[4])); err == nil && v > 0 {
				dh.Hours = v
			}
		}
		if len(f) >= 6 {
			// Wear 是已磨损百分比（0=全新），换算成剩余寿命
			if v, err := strconv.Atoi(strings.TrimSpace(f[5])); err == nil && v >= 0 && v <= 100 {
				dh.LifeLeft = 100 - v
			}
		}
		list = append(list, dh)
		if len(list) >= 16 {
			break
		}
	}
	dhMu.Lock()
	dhList = list
	dhMu.Unlock()
}

// ---------- 汇总 ----------

// collectHardwareExt 把硬件扩展指标填充进 SysInfo（仅 Windows）。
func collectHardwareExt(si *common.SysInfo) {
	si.CPUFreqMHz, si.CPUMaxFreqMHz = readCPUFreqWindows()
	if g := readGPUInfo(); g.model != "" || g.usage > 0 {
		si.GPUModel = g.model
		si.GPUUsage = g.usage
		si.GPUMemUsed = g.memUsed
		si.GPUMemTotal = g.memTotal
		si.GPUPower = g.power
	}
	si.BatteryPct, si.BatteryState = readBatteryWindows()
	si.MemModules = readMemModulesWindows()
	si.HWModel = readHWModelWindows()
	si.Virt = readVirtWindows()
	if si.UptimeSec > 0 {
		si.BootTime = time.Now().Unix() - int64(si.UptimeSec)
	}
	si.DiskHealth = readDiskHealthWindows()
}
