//go:build windows

// 温度采集诊断：x-watch-agent -temps 在节点上直接打印各来源的原始读数，
// 用于排查「界面温度显示 —」到底是哪一路没拿到数据。
package agent

import (
	"fmt"
	"io"
	"strings"
	"time"
)

// TempDiagnose 打印温度采集各来源的原始结果与最终聚合值。
func TempDiagnose(out io.Writer) {
	fmt.Fprintln(out, "== 0) 原生 WMI（进程内 COM，不启动 PowerShell、不需要第三方软件）==")
	printNativeTempDetails(out)

	fmt.Fprintln(out, "\n== 1) 硬件传感器（LibreHardwareMonitor / OpenHardwareMonitor 的 WMI）==")
	fmt.Fprintln(out, "   说明：这两个软件需以管理员身份运行，WMI 命名空间才对 SYSTEM 可见；")
	fmt.Fprintln(out, "         新版 LHM（0.9+）已不支持 WMI，请看下面第 2 节的 Web 服务。")
	const detail = `$ErrorActionPreference='SilentlyContinue';
foreach($ns in @('root/LibreHardwareMonitor','root/OpenHardwareMonitor')){
  $all=@(Get-CimInstance -Namespace $ns -ClassName Sensor);
  if($all.Count -eq 0){ "[{0}] 无传感器（软件未运行 / 未以管理员运行 / 命名空间未注册）" -f $ns; continue }
  "[{0}] 共 {1} 个传感器，其中温度类：" -f $ns,$all.Count;
  foreach($x in $all){
    if([string]$x.SensorType -ne 'Temperature'){ continue }
    "  {0} | Parent={1} | {2} = {3}" -f $x.Identifier,$x.Parent,$x.Name,$x.Value
  }
}`
	printScriptOutput(out, detail, 25*time.Second)

	fmt.Fprintln(out, "\n== 2) LibreHardwareMonitor / OpenHardwareMonitor 的 Web 服务（新版 LHM 只有这个接口）==")
	fmt.Fprintf(out, "   地址：%s（可用环境变量 X_WATCH_LHM_URL 覆盖）\n", lhmDataURL())
	if root, err := fetchLHM(); err != nil {
		fmt.Fprintf(out, "   连接失败：%v\n   提示：LHM 需在 Options → Remote Web Server 勾选 Run（默认端口 8085）\n", err)
	} else {
		lines := lhmTempLines(root)
		if len(lines) == 0 {
			fmt.Fprintln(out, "   已连接，但没有任何温度传感器（软件未以管理员运行时会读不到硬件）")
		}
		for _, l := range lines {
			fmt.Fprintln(out, l)
		}
		t := parseLHMTemps(root)
		fmt.Fprintf(out, "   归类结果：CPU=%.1f GPU=%.1f 主板=%.1f 硬盘=%.1f\n", t.CPU, t.GPU, t.Board, t.Disk)
	}

	fmt.Fprintln(out, "\n== 3) PowerShell 兜底链路（原生 WMI 全部失败时才会走到）==")
	const raw = `$ErrorActionPreference='SilentlyContinue';
"ACPI 热区:";
$z=@(Get-CimInstance -Namespace root/wmi -ClassName MSAcpi_ThermalZoneTemperature);
if($z.Count -eq 0){ "  (无 / 本机 ACPI 不提供，常见于 HP、部分工作站主板)" } else { $z | ForEach-Object { "  {0} = {1:N1} C" -f $_.InstanceName, ($_.CurrentTemperature/10.0-273.15) } }
"性能计数器热区:";
$p=@(Get-CimInstance -ClassName Win32_PerfFormattedData_Counters_ThermalZoneInformation);
if($p.Count -eq 0){ "  (无)" } else { $p | ForEach-Object { "  {0} = {1:N1} C" -f $_.Name, ($_.HighPrecisionTemperature/10.0-273.15) } }
"Win32_TemperatureProbe:";
$t=@(Get-CimInstance -ClassName Win32_TemperatureProbe);
if($t.Count -eq 0){ "  (无)" } else { $t | ForEach-Object { "  {0} = {1:N1} C" -f $_.DeviceID, ($_.CurrentTemperature/10.0-273.15) } }
"nvidia-smi:";
$nv=Get-Command nvidia-smi -ErrorAction SilentlyContinue;
if($nv){ & $nv --query-gpu=name,temperature.gpu --format=csv } else { "  (未安装)" }`
	printScriptOutput(out, raw, 25*time.Second)

	fmt.Fprintln(out, "\n== 4) 聚合结果（与界面显示一致）==")
	refreshWindowsTemps()
	tempMu.Lock()
	fmt.Fprintf(out, "CPU=%.1f°C  GPU=%.1f°C  主板=%.1f°C  硬盘=%.1f°C\n",
		tempCPU, tempGPU, tempBoard, tempDisk)
	tempMu.Unlock()
	fmt.Fprintln(out, "（0 表示该来源没有可用读数，界面显示为 —；CPU 若为 0，请在节点上以管理员身份运行 LibreHardwareMonitor / OpenHardwareMonitor）")
}

// printNativeTempDetails 逐条打印原生 WMI / 原生硬盘 IOCTL 的读数。
func printNativeTempDetails(out io.Writer) {
	groups := []struct {
		title string
		query func() []wmiTempPoint
	}{
		{"ACPI 热区（root/wmi MSAcpi_ThermalZoneTemperature）", queryACPITemps},
		{"性能计数器热区（Win32_PerfFormattedData_Counters_ThermalZoneInformation）", queryPerfTemps},
		{"SMBIOS 探针（Win32_TemperatureProbe）", queryProbeTemps},
		{"LHM/OHM 传感器（root/LibreHardwareMonitor | root/OpenHardwareMonitor）", queryMonitorSensorTemps},
	}
	for _, g := range groups {
		pts := g.query()
		if len(pts) == 0 {
			fmt.Fprintf(out, "  %s：无读数\n", g.title)
			continue
		}
		fmt.Fprintf(out, "  %s：\n", g.title)
		for _, p := range pts {
			fmt.Fprintf(out, "    [%s] %s = %.1f°C\n", p.Kind, p.Name, p.Value)
		}
	}

	max, details := nativeDiskTemps()
	if len(details) == 0 {
		fmt.Fprintln(out, "  硬盘原生 IOCTL（IOCTL_STORAGE_QUERY_PROPERTY）：无读数（虚拟盘 / 盘不支持温度属性 / 非管理员）")
	} else {
		fmt.Fprintln(out, "  硬盘原生 IOCTL（IOCTL_STORAGE_QUERY_PROPERTY）：")
		for _, d := range details {
			fmt.Fprintf(out, "    %s\n", d)
		}
	}
	fmt.Fprintf(out, "  硬盘最高温度：%.1f°C\n", max)

	res := readNativeWMITemps()
	fmt.Fprintf(out, "  原生聚合：CPU=%.1f GPU=%.1f 主板=%.1f 硬盘(WMI)=%.1f 命中来源=%v\n",
		res.CPU, res.GPU, res.Board, res.Disk, res.Sources)
}

// printScriptOutput 执行 PowerShell 脚本并逐行输出（去掉空行）。
func printScriptOutput(out io.Writer, script string, timeout time.Duration) {
	lines, ok := runPSTemps(script, timeout)
	if !ok {
		fmt.Fprintln(out, "  PowerShell 调用失败（超时或被策略阻止）")
		return
	}
	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		fmt.Fprintln(out, l)
	}
}
