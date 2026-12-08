//go:build linux

package agent

// lm-sensors 补充采集：调用 sensors 命令解析温度，作为 sysfs 直读读不到时的回退。
// 命令调用放在后台并缓存 30 秒，不阻塞心跳；未安装 lm-sensors 时静默跳过。
// 同文件附带硬盘温度命令兜底（smartctl / hddtemp，telegraf temp 插件同款思路）。

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	lmMu         sync.Mutex
	lmAt         time.Time
	lmRefreshing bool
	lmCPU        float64
	lmGPU        float64
	lmBoard      float64
	lmDisk       float64
)

// findSensors 定位 sensors 可执行文件。
func findSensors() string {
	for _, p := range []string{"/usr/bin/sensors", "/bin/sensors", "/usr/local/bin/sensors"} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	if p, err := exec.LookPath("sensors"); err == nil {
		return p
	}
	return ""
}

// readLMSensors 返回缓存的 lm-sensors 温度（摄氏度，0=无数据），到期时异步刷新。
func readLMSensors() (float64, float64, float64, float64) {
	lmMu.Lock()
	stale := time.Since(lmAt) >= 30*time.Second
	if stale && !lmRefreshing {
		lmRefreshing = true
		lmAt = time.Now()
		go refreshLMSensors()
	}
	c, g, b, d := lmCPU, lmGPU, lmBoard, lmDisk
	lmMu.Unlock()
	return c, g, b, d
}

// lmMatch 关键词匹配：绝大多数芯片名关键词（nct/it87/cpu 等）用包含匹配即可；
// 仅 xe 这类过短、易误判的词按分隔符边界匹配（如 nct6798 不应命中 xe）。
func lmMatch(n, k string) bool {
	if k == "xe" {
		for _, part := range strings.FieldsFunc(n, func(r rune) bool {
			return !(r >= 'a' && r <= 'z') && !(r >= '0' && r <= '9')
		}) {
			if part == k {
				return true
			}
		}
		return false
	}
	return strings.Contains(n, k)
}

// lmChipClass 按芯片名分类：0=CPU 1=GPU 2=主板 3=硬盘 -1=忽略。
func lmChipClass(chip string) int {
	c := strings.ToLower(chip)
	has := func(keys ...string) bool {
		for _, k := range keys {
			if lmMatch(c, k) {
				return true
			}
		}
		return false
	}
	switch {
	case has("amdgpu", "nvidia", "i915", "radeon", "nouveau", "xe", "vga", "drm"):
		return 1
	case has("nvme", "drivetemp"):
		return 3
	case has("coretemp", "k10temp", "zenpower", "x86_pkg", "cpu_thermal", "cpu", "soc_thermal", "sunxi"):
		return 0
	case has("nct", "it87", "superio", "sio", "w836", "lm78", "lm75", "max6657", "max", "asus", "gigabyte", "msi", "acpi", "chipset", "board", "f718", "smsc"):
		return 2
	}
	return -1
}

// lmCommitClass 把某芯片的最大温度并入对应类别。
func lmCommitClass(chip string, temps []float64, out *[4]float64) {
	cat := lmChipClass(chip)
	if cat < 0 {
		return
	}
	var mx float64
	for _, v := range temps {
		if v > mx {
			mx = v
		}
	}
	if mx > out[cat] {
		out[cat] = mx
	}
}

// parseLMSensorsU 解析 sensors -u 输出（芯片名行 + tempN_input 数值行）。
func parseLMSensorsU(out string) [4]float64 {
	var result [4]float64
	chip := ""
	var temps []float64
	commit := func() {
		if chip != "" {
			lmCommitClass(chip, temps, &result)
		}
		temps = nil
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, " ") && strings.HasSuffix(line, ":") {
			commit()
			chip = strings.TrimSuffix(line, ":")
			continue
		}
		if chip == "" || !strings.HasPrefix(line, "temp") {
			continue
		}
		i := strings.Index(line, "_input:")
		if i < 0 {
			continue
		}
		if v, err := strconv.ParseFloat(strings.TrimSpace(line[i+len("_input:"):]), 64); err == nil && v > 0 && v < 200 {
			temps = append(temps, v)
		}
	}
	commit()
	return result
}

// lmPlainTemp 从 sensors 普通输出的一行中提取摄氏度数值。
func lmPlainTemp(s string) float64 {
	i := strings.Index(s, ":")
	if i < 0 {
		return 0
	}
	s = s[i+1:]
	j := strings.Index(s, "°C")
	if j <= 0 {
		return 0
	}
	v, err := strconv.ParseFloat(strings.TrimPrefix(strings.TrimSpace(s[:j]), "+"), 64)
	if err != nil || v <= 0 || v >= 200 {
		return 0
	}
	return v
}

// parseLMSensorsPlain 解析 sensors 普通输出（芯片名行 + Label: +xx°C 行），回退用。
func parseLMSensorsPlain(out string) [4]float64 {
	var result [4]float64
	chip := ""
	var temps []float64
	commit := func() {
		if chip != "" {
			lmCommitClass(chip, temps, &result)
		}
		temps = nil
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "Adapter:") {
			continue
		}
		if !strings.Contains(line, ":") {
			commit()
			chip = line
			continue
		}
		if v := lmPlainTemp(line); v > 0 {
			temps = append(temps, v)
		}
	}
	commit()
	return result
}

func refreshLMSensors() {
	defer func() {
		lmMu.Lock()
		lmRefreshing = false
		lmMu.Unlock()
	}()
	bin := findSensors()
	if bin == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	out, err := exec.CommandContext(ctx, bin, "-u").Output()
	cancel()
	if err == nil {
		v := parseLMSensorsU(string(out))
		if v[0]+v[1]+v[2]+v[3] > 0 {
			lmMu.Lock()
			lmCPU, lmGPU, lmBoard, lmDisk = v[0], v[1], v[2], v[3]
			lmMu.Unlock()
			return
		}
	}
	// 回退：部分老版本 sensors 不支持 -u，改用普通输出。
	ctx2, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
	out, err = exec.CommandContext(ctx2, bin).Output()
	cancel2()
	if err == nil {
		v := parseLMSensorsPlain(string(out))
		lmMu.Lock()
		lmCPU, lmGPU, lmBoard, lmDisk = v[0], v[1], v[2], v[3]
		lmMu.Unlock()
	}
}

// tempOrFallback 优先用 sysfs 直读值，读不到时用 lm-sensors 补取值。
func tempOrFallback(primary, fallback float64) float64 {
	if primary > 0 {
		return primary
	}
	return fallback
}

// ---- 硬盘温度命令兜底：smartctl → hddtemp ----
// sysfs（nvme/drivetemp）与 lm-sensors 都没有硬盘传感器时使用，与 telegraf temp 插件的
// smartctl 数据源同思路。命令调用缓存 60 秒，避免每次心跳都拉起进程；均静默跳过。

var (
	diskCmdMu         sync.Mutex
	diskCmdAt         time.Time
	diskCmdRefreshing bool
	diskCmdTemp       float64
)

// findTool 在常见目录与 PATH 中定位外部命令。
func findTool(names ...string) string {
	for _, n := range names {
		for _, d := range []string{"/usr/bin", "/bin", "/usr/sbin", "/sbin", "/usr/local/bin", "/usr/local/sbin"} {
			p := filepath.Join(d, n)
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
		if p, err := exec.LookPath(n); err == nil {
			return p
		}
	}
	return ""
}

// readDiskCmdTemp 返回缓存的命令行硬盘温度（摄氏度，0=无数据），到期时异步刷新。
func readDiskCmdTemp() float64 {
	diskCmdMu.Lock()
	stale := time.Since(diskCmdAt) >= 60*time.Second
	if stale && !diskCmdRefreshing {
		diskCmdRefreshing = true
		diskCmdAt = time.Now()
		go refreshDiskCmdTemp()
	}
	v := diskCmdTemp
	diskCmdMu.Unlock()
	return v
}

func refreshDiskCmdTemp() {
	defer func() {
		diskCmdMu.Lock()
		diskCmdRefreshing = false
		diskCmdMu.Unlock()
	}()

	best := 0.0
	if sc := findTool("smartctl"); sc != "" {
		seen := map[string]bool{}
		for _, pat := range []string{"/sys/block/sd*", "/sys/block/nvme*", "/sys/block/vd*"} {
			devs, err := filepath.Glob(pat)
			if err != nil {
				continue
			}
			for _, dev := range devs {
				name := "/dev/" + filepath.Base(dev)
				if seen[name] {
					continue
				}
				seen[name] = true
				ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
				out, err := exec.CommandContext(ctx, sc, "-A", name).Output()
				cancel()
				if err != nil {
					continue
				}
				if v := parseSmartctlTemp(string(out)); v > best {
					best = v
				}
			}
		}
	}
	if best == 0 {
		if ht := findTool("hddtemp"); ht != "" {
			best = readHddtempAll(ht)
		}
	}
	if best > 0 {
		diskCmdMu.Lock()
		diskCmdTemp = best
		diskCmdMu.Unlock()
	}
}

// readHddtempAll 逐盘调用 hddtemp 取最高温度；hddtemp 不支持通配，需逐个 /dev/sdX。
func readHddtempAll(bin string) float64 {
	best := 0.0
	devs, _ := filepath.Glob("/dev/sd[a-z]")
	for _, dev := range devs {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		out, err := exec.CommandContext(ctx, bin, dev).Output()
		cancel()
		if err != nil {
			continue
		}
		if v := parseHddtempTemp(string(out)); v > best {
			best = v
		}
	}
	return best
}

// parseSmartctlTemp 从 smartctl -A 输出解析最高温度（摄氏度，0=无有效值）。
// 兼容两种格式：ATA 属性行（属性名在第二列，RAW 值从第 10 列开始）
// 与 NVMe 智能日志行（Temperature: 38 Celsius / temperature : 38 C）。
func parseSmartctlTemp(out string) float64 {
	best := 0.0
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(strings.TrimSpace(line))
		if len(f) < 2 {
			continue
		}
		name := strings.ToLower(strings.TrimSuffix(f[0], ":"))
		if _, err := strconv.ParseFloat(name, 64); err == nil && len(f) >= 3 {
			// ATA 属性行以数字 ID 开头，属性名在第二列
			name = strings.ToLower(f[1])
		}
		if !strings.HasSuffix(name, "temperature_celsius") &&
			!strings.HasSuffix(name, "airflow_temperature_celsius") &&
			!strings.HasSuffix(name, "temperature") {
			continue
		}
		// RAW 值从第 10 列开始（0 基下标 9），取其中第一个有效数字（"36 (Min/Max 20/45)" → 36）。
		start := 9
		if start >= len(f) {
			start = 0
		}
		for i := start; i < len(f); i++ {
			if v, err := strconv.ParseFloat(strings.Trim(f[i], "°CcC"), 64); err == nil && v > 0 && v < 100 {
				if v > best {
					best = v
				}
				break
			}
		}
	}
	return best
}

// parseHddtempTemp 解析 hddtemp 输出中的温度，如 "/dev/sda: ST500DM002: 36°C" 或 "36 C"。
func parseHddtempTemp(out string) float64 {
	for _, tok := range strings.Fields(out) {
		t := strings.TrimRight(tok, "°CcC")
		if t == "" {
			continue
		}
		if v, err := strconv.ParseFloat(t, 64); err == nil && v > 0 && v < 100 {
			return v
		}
	}
	return 0
}
