//go:build windows

// 原生（进程内）Windows 温度采集。
//
// 参考 pika / gopsutil 的 sensors_windows.go：直接通过 COM 调用 WMI，不启动
// PowerShell、不依赖任何第三方监控软件、不加载内核驱动。相比原来的
// `powershell -Command Get-CimInstance ...` 链路，省掉一次进程创建与脚本编译
// （单次可省 200~800ms），也不会被 PowerShell 执行策略 / 组策略拦掉。
//
// 覆盖的数据源（与 PowerShell 链路一致，取最大有效值）：
//
//	CPU/主板：MSAcpi_ThermalZoneTemperature（root/wmi，0.1K）
//	          → Win32_PerfFormattedData_Counters_ThermalZoneInformation（0.1K）
//	          → Win32_TemperatureProbe（0.1K）
//	          → root/LibreHardwareMonitor、root/OpenHardwareMonitor 的 Sensor 类
//	GPU：     LHM/OHM 传感器（/nvidiagpu、/gpu-amd、/gpu-nvidia）
//	硬盘：    LHM/OHM 传感器（/hdd、/nvme、/ssd）
//
// 硬件 MSR（核心温度）不需要驱动是拿不到的，本文件不做 Ring0 访问；
// 那部分仍由用户自行运行的 LibreHardwareMonitor / OpenHardwareMonitor
// 或 ACPI 热区提供。
package agent

import (
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/yusufpapurcu/wmi"
)

// 单条 WMI 查询的超时。正常机器在 100~300ms 内返回；WMI 仓库损坏时会很快报错，
// 这里主要防的是个别驱动把 WMI 提供程序卡死。
const wmiQueryTimeout = 3 * time.Second

// wmiTempPoint 一条温度读数。Kind 取 cpu / gpu / board / disk 之一。
type wmiTempPoint struct {
	Kind  string
	Name  string
	Value float64
}

// Windows 里这几类的温度都是「开尔文的十分之一」，换算成摄氏度：
// c = v/10 - 273.15（3132 → 40.05℃）。
func tenthKelvinToC(v uint32) float64 {
	return float64(v)/10.0 - 273.15
}

func (p wmiTempPoint) valid() bool {
	return p.Value > 0 && p.Value < 150
}

// ---- WMI 类映射（字段名与属性同名，wmi 包按名字大小写不敏感匹配）----

type wmiACPIZone struct {
	InstanceName       string
	CurrentTemperature uint32
}

type wmiPerfZone struct {
	Name                     string
	HighPrecisionTemperature uint32
}

type wmiTempProbe struct {
	DeviceID           string
	Name               string
	CurrentTemperature uint32
}

type wmiSensor struct {
	Identifier string
	Parent     string
	Name       string
	SensorType string
	Value      float32
}

// wmiQuery 在独立 OS 线程上执行一次 WMI 查询。
// go-ole 的 CoInitializeEx/CoUninitialize 是线程级的，goroutine 可能被调度到别的
// 线程上，因此必须 LockOSThread。
func wmiQuery(ns, query string, dst interface{}) bool {
	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		done <- wmi.QueryNamespace(query, dst, ns)
	}()
	select {
	case err := <-done:
		return err == nil
	case <-time.After(wmiQueryTimeout):
		return false
	}
}

// queryACPITemps ACPI 热区。不少品牌机 / 工作站（如 HP Z 系列）不实现该热区，
// WMI 会直接返回「不支持」，此时返回空切片。
func queryACPITemps() []wmiTempPoint {
	var zones []wmiACPIZone
	if !wmiQuery("root/wmi", "SELECT InstanceName,CurrentTemperature FROM MSAcpi_ThermalZoneTemperature", &zones) {
		return nil
	}
	out := make([]wmiTempPoint, 0, len(zones))
	for _, z := range zones {
		p := wmiTempPoint{Kind: "cpu", Name: z.InstanceName, Value: tenthKelvinToC(z.CurrentTemperature)}
		// 名字里带 THRM/MB/BOARD/SYS/CHIP 的热区视为主板温度（与 PowerShell 链路一致）。
		if isBoardZoneName(z.InstanceName) {
			p.Kind = "board"
		}
		if p.valid() {
			out = append(out, p)
		}
	}
	return out
}

func isBoardZoneName(name string) bool {
	n := strings.ToUpper(name)
	for _, kw := range []string{"THRM", "MB", "BOARD", "SYS", "CHIP"} {
		if strings.Contains(n, kw) {
			return true
		}
	}
	return false
}

// queryPerfTemps 性能计数器热区。需要「性能计数器」服务，虚拟机里也可能为空。
func queryPerfTemps() []wmiTempPoint {
	var zones []wmiPerfZone
	if !wmiQuery("root/cimv2", "SELECT Name,HighPrecisionTemperature FROM Win32_PerfFormattedData_Counters_ThermalZoneInformation", &zones) {
		return nil
	}
	out := make([]wmiTempPoint, 0, len(zones))
	for _, z := range zones {
		p := wmiTempPoint{Kind: "cpu", Name: z.Name, Value: tenthKelvinToC(z.HighPrecisionTemperature)}
		if p.valid() {
			out = append(out, p)
		}
	}
	return out
}

// queryProbeTemps SMBIOS 温度探针（多数主板不填，仅作兜底）。
func queryProbeTemps() []wmiTempPoint {
	var probes []wmiTempProbe
	if !wmiQuery("root/cimv2", "SELECT DeviceID,Name,CurrentTemperature FROM Win32_TemperatureProbe", &probes) {
		return nil
	}
	out := make([]wmiTempPoint, 0, len(probes))
	for _, t := range probes {
		p := wmiTempPoint{Kind: "cpu", Name: t.DeviceID + " " + t.Name, Value: tenthKelvinToC(t.CurrentTemperature)}
		if p.valid() {
			out = append(out, p)
		}
	}
	return out
}

// queryMonitorSensorTemps 读 LibreHardwareMonitor / OpenHardwareMonitor 通过 WMI
// （root/LibreHardwareMonitor、root/OpenHardwareMonitor）暴露的温度传感器。
//
// 注意：LHM 0.9+ 已删除 WMI 提供程序，只剩 HTTP 通道（见 lhm_windows.go），
// 这里的查询对它是「命名空间无效」，属正常现象；老版本 LHM 与 OpenHardwareMonitor
// 仍然可用（两者都需以管理员身份运行）。
func queryMonitorSensorTemps() []wmiTempPoint {
	var out []wmiTempPoint
	for _, ns := range []string{"root/LibreHardwareMonitor", "root/OpenHardwareMonitor"} {
		var sensors []wmiSensor
		if !wmiQuery(ns, "SELECT Identifier,Parent,Name,SensorType,Value FROM Sensor", &sensors) {
			continue
		}
		for _, s := range sensors {
			// SensorType 为 "Temperature" 时 Value 才是摄氏度；其它类型（Load/Voltage…）跳过。
			if !strings.EqualFold(strings.TrimSpace(s.SensorType), "Temperature") {
				continue
			}
			kind := classifySensor(s.Parent, s.Identifier, s.Name)
			if kind == "" {
				continue
			}
			p := wmiTempPoint{Kind: kind, Name: strings.TrimSpace(s.Parent + " " + s.Identifier + " " + s.Name), Value: float64(s.Value)}
			if p.valid() {
				out = append(out, p)
			}
		}
	}
	return out
}

// classifySensor 按 LHM/OHM 的 Parent + Identifier + Name 归类。
// 标识形如 /intelcpu/0/temperature/0、/amdcpu/0/...、/nvidiagpu/0/...、/hdd/0/...，
// 因此只能用「包含」匹配，不能用 '/cpu' 这类带斜杠的字面量。
func classifySensor(parent, identifier, name string) string {
	p := strings.ToLower(parent + " " + identifier + " " + name)
	switch {
	case strings.Contains(p, "cpu"):
		return "cpu"
	case strings.Contains(p, "gpu"), strings.Contains(p, "nvidia"), strings.Contains(p, "radeon"), strings.Contains(p, "graphics"):
		return "gpu"
	case strings.Contains(p, "hdd"), strings.Contains(p, "ssd"), strings.Contains(p, "disk"),
		strings.Contains(p, "nvme"), strings.Contains(p, "storage"):
		return "disk"
	case strings.Contains(p, "board"), strings.Contains(p, "mainboard"), strings.Contains(p, "motherboard"),
		strings.Contains(p, "lpc"), strings.Contains(p, "superio"):
		return "board"
	}
	// 未识别的（如 /ram、/nic）不参与聚合，避免内存温度被当成主板温度。
	return ""
}

// nativeTemps 原生 WMI 聚合结果；Sources 记录命中来源，供 -temps 自检展示。
type nativeTemps struct {
	CPU, GPU, Board, Disk float64
	Sources               []string
}

func (n nativeTemps) empty() bool {
	return n.CPU == 0 && n.GPU == 0 && n.Board == 0 && n.Disk == 0
}

// readNativeWMITemps 并行跑 4 组原生 WMI 查询并聚合。
func readNativeWMITemps() nativeTemps {
	var (
		acpi, perf, probe, mon []wmiTempPoint
		wg                     sync.WaitGroup
	)
	wg.Add(4)
	go func() { defer wg.Done(); acpi = queryACPITemps() }()
	go func() { defer wg.Done(); perf = queryPerfTemps() }()
	go func() { defer wg.Done(); probe = queryProbeTemps() }()
	go func() { defer wg.Done(); mon = queryMonitorSensorTemps() }()
	wg.Wait()

	var res nativeTemps
	acpiMax := 0.0
	apply := func(points []wmiTempPoint, source string) {
		hit := false
		for _, p := range points {
			switch p.Kind {
			case "cpu":
				if p.Value > res.CPU {
					res.CPU = p.Value
				}
			case "gpu":
				if p.Value > res.GPU {
					res.GPU = p.Value
				}
			case "board":
				if p.Value > res.Board {
					res.Board = p.Value
				}
			case "disk":
				if p.Value > res.Disk {
					res.Disk = p.Value
				}
			}
			hit = true
		}
		if hit {
			res.Sources = append(res.Sources, source)
		}
	}
	apply(mon, "LHM/OHM WMI")
	apply(acpi, "ACPI 热区")
	apply(perf, "性能计数器热区")
	apply(probe, "Win32_TemperatureProbe")

	for _, p := range acpi {
		if p.Value > acpiMax {
			acpiMax = p.Value
		}
	}
	// ACPI 只有 CPU 一路读数时，顺带作为主板温度（与 PowerShell 链路的 ab=ac 兜底一致）。
	if res.Board == 0 {
		res.Board = acpiMax
	}
	return res
}
