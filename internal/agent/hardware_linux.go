//go:build linux

package agent

// 节点硬件扩展指标采集（对标 Beszel 的系统监控项）：CPU 频率、风扇转速、
// GPU 负载/显存/功耗、电池、虚拟化类型、启动时间、磁盘 SMART 健康。
//
// 设计原则与已有温度链路保持一致——全部「尽力采集」：
//   - sysfs 直读为主，读不到就留空，绝不阻塞心跳；
//   - 外部命令（nvidia-smi / smartctl）走后台异步 + 缓存定期刷新；
//   - 非 root、精简镜像、容器内等场景静默跳过，不向上报错误。

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"x-watch/internal/common"
)

// ---------- CPU 频率 ----------

// readCPUFreq 读取 CPU 当前平均频率与最大频率（MHz）。
// 优先 cpufreq 的 scaling_cur_freq（反映实际运行频率），回退 /proc/cpuinfo 的 "cpu MHz"。
func readCPUFreq() (cur, max float64) {
	paths, _ := filepath.Glob("/sys/devices/system/cpu/cpu[0-9]*/cpufreq/scaling_cur_freq")
	// 最多采样 16 个核心：大核数机器上逐核读文件会给 5 秒一次的心跳增加无谓 I/O，
	// 16 个核心的平均值已足够代表整机当前频率。
	if len(paths) > 16 {
		paths = paths[:16]
	}
	var sum float64
	var n int
	for _, p := range paths {
		if v, err := strconv.ParseFloat(readTrim(p), 64); err == nil && v > 0 {
			sum += v / 1000 // kHz → MHz
			n++
		}
	}
	if n > 0 {
		cur = sum / float64(n)
	}
	if v, err := strconv.ParseFloat(readTrim("/sys/devices/system/cpu/cpu0/cpufreq/cpuinfo_max_freq"), 64); err == nil && v > 0 {
		max = v / 1000
	}
	if cur == 0 { // 部分内核未开 cpufreq，用 /proc/cpuinfo 兜底（无法取平均，取首个有效值）
		if b, err := os.ReadFile("/proc/cpuinfo"); err == nil {
			for _, line := range strings.Split(string(b), "\n") {
				if !strings.HasPrefix(line, "cpu MHz") {
					continue
				}
				if i := strings.Index(line, ":"); i > 0 {
					if v, err := strconv.ParseFloat(strings.TrimSpace(line[i+1:]), 64); err == nil && v > 0 {
						cur = v
						break
					}
				}
			}
		}
	}
	return cur, max
}

// ---------- 风扇转速 ----------

// readFans 从 hwmon 读取所有风扇转速（RPM），按芯片名 + 通道名标识。
// 低于 100 RPM 或明显异常的值视为传感器未接，直接丢弃（Beszel 同样过滤）。
func readFans() []common.FanSpeed {
	type cand struct {
		chip  string
		name  string
		order int
		rpm   int
	}
	var list []cand
	names, _ := filepath.Glob("/sys/class/hwmon/hwmon*/name")
	for _, nf := range names {
		dir := filepath.Dir(nf)
		chip := strings.TrimSpace(readTrim(nf))
		if chip == "" {
			continue
		}
		var files []string
		for _, pat := range []string{
			filepath.Join(dir, "fan*_input"),
			filepath.Join(dir, "device", "fan*_input"),
		} {
			if more, err := filepath.Glob(pat); err == nil {
				files = append(files, more...)
			}
		}
		for _, f := range files {
			v, err := strconv.Atoi(readTrim(f))
			if err != nil || v < 100 || v > 100000 {
				continue
			}
			base := strings.TrimSuffix(filepath.Base(f), "_input") // fan1
			label := base
			// 同目录下的 fanN_label 是固件给的友好名（如 cpu_fan / rear_fan）
			if lb := readTrim(filepath.Join(filepath.Dir(f), base+"_label")); lb != "" {
				label = lb
			}
			ord, _ := strconv.Atoi(strings.TrimPrefix(base, "fan"))
			list = append(list, cand{chip: strings.ToLower(chip), name: label, order: ord, rpm: v})
		}
	}
	// 稳定排序：按芯片名 → 通道序号，便于前端固定展示顺序
	sort.Slice(list, func(i, j int) bool {
		if list[i].chip != list[j].chip {
			return list[i].chip < list[j].chip
		}
		return list[i].order < list[j].order
	})
	seen := map[string]bool{}
	out := make([]common.FanSpeed, 0, len(list))
	for _, c := range list {
		// 不同芯片可能有同名通道（都叫 fan1），重名时补上芯片前缀区分
		name := c.name
		if seen[name] {
			name = c.chip + "/" + c.name
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, common.FanSpeed{Name: name, RPM: c.rpm})
		if len(out) >= 12 { // 防止异常机器上报过多通道
			break
		}
	}
	return out
}

// ---------- GPU 负载 / 显存 / 功耗 ----------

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

// readGPUInfo 返回缓存的 GPU 负载快照，到期时后台异步刷新（nvidia-smi 启动开销较大）。
func readGPUInfo() gpuSnapshot {
	gpuMu.Lock()
	if time.Since(gpuAt) >= gpuRefreshEvery && !gpuRefreshing {
		gpuRefreshing = true
		gpuAt = time.Now()
		go refreshGPUInfo()
	}
	s := gpuCur
	gpuMu.Unlock()
	return s
}

// refreshGPUInfo 依次尝试 NVIDIA（nvidia-smi）与 AMD（amdgpu sysfs）。
func refreshGPUInfo() {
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
	if s, ok := gpuFromAMD(); ok {
		gpuMu.Lock()
		gpuCur = s
		gpuMu.Unlock()
	}
}

// gpuFromNvidiaSMI 查询所有 NVIDIA 卡：使用率取最大、显存累加、功耗累加。
// 输出形如 "NVIDIA GeForce RTX 3080, 45, 2048, 10240, 120.50"（nounits 已去掉单位）。
func gpuFromNvidiaSMI() (gpuSnapshot, bool) {
	bin := findTool("nvidia-smi")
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
			s.memUsed += uint64(v) << 20 // MiB → B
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

// gpuFromAMD 从 amdgpu sysfs 读取独立/集成显卡负载：
// gpu_busy_percent / mem_info_vram_used / mem_info_vram_total / power1_average(µW)。
func gpuFromAMD() (gpuSnapshot, bool) {
	cards, _ := filepath.Glob("/sys/class/drm/card[0-9]*")
	var s gpuSnapshot
	found := false
	for _, c := range cards {
		if strings.Contains(filepath.Base(c), "-") { // card0-DP-1 之类的连接器节点
			continue
		}
		dev := filepath.Join(c, "device")
		busy := readTrim(filepath.Join(dev, "gpu_busy_percent"))
		if busy == "" {
			continue
		}
		v, err := strconv.ParseFloat(busy, 64)
		if err != nil {
			continue
		}
		found = true
		if v > s.usage {
			s.usage = v
		}
		if u, err := strconv.ParseUint(readTrim(filepath.Join(dev, "mem_info_vram_used")), 10, 64); err == nil {
			s.memUsed += u
		}
		if t, err := strconv.ParseUint(readTrim(filepath.Join(dev, "mem_info_vram_total")), 10, 64); err == nil {
			s.memTotal += t
		}
		if p, err := strconv.ParseFloat(readTrim(filepath.Join(dev, "hwmon", "hwmon0", "power1_average")), 64); err == nil && p > 0 {
			s.power += p / 1e6 // µW → W
		}
		if s.model == "" {
			if name := readTrim(filepath.Join(dev, "product_name")); name != "" {
				s.model = name
			} else {
				s.model = "AMD GPU"
			}
		}
	}
	return s, found
}

// ---------- 电池 ----------

// readBattery 读取第一块电池的电量与状态；无电池返回 (-1, "")。
func readBattery() (pct int, state string) {
	pct = -1
	bats, _ := filepath.Glob("/sys/class/power_supply/BAT*")
	if len(bats) == 0 {
		return -1, ""
	}
	dir := bats[0]
	if v, err := strconv.Atoi(readTrim(filepath.Join(dir, "capacity"))); err == nil && v >= 0 && v <= 100 {
		pct = v
	}
	switch strings.ToLower(readTrim(filepath.Join(dir, "status"))) {
	case "charging":
		state = "charging"
	case "discharging":
		state = "discharging"
	case "full":
		state = "full"
	case "not charging":
		state = "idle"
	default:
		state = "unknown"
	}
	return pct, state
}

// ---------- 虚拟化 / 启动时间 ----------

var (
	virtOnce sync.Once
	virtKind string
)

// readVirt 识别运行环境：容器优先，其次 DMI 厂商/产品名（含云厂商品牌），
// 最后用 CPU 的 hypervisor 标记兜底。结果不会在运行中变化，只探测一次。
func readVirt() string {
	virtOnce.Do(func() { virtKind = detectVirtLinux() })
	return virtKind
}

func detectVirtLinux() string {
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return "docker"
	}
	if _, err := os.Stat("/run/.containerenv"); err == nil {
		return "podman"
	}
	if isESXi() {
		return "esxi"
	}
	vendor := readTrim("/sys/class/dmi/id/sys_vendor")
	product := readTrim("/sys/class/dmi/id/product_name")
	bios := readTrim("/sys/class/dmi/id/bios_vendor")
	biosVer := readTrim("/sys/class/dmi/id/bios_version")
	board := readTrim("/sys/class/dmi/id/board_vendor")
	if k := detectVirtKind(vendor, product, bios, biosVer, board); k != "physical" {
		return k
	}
	// 厂商信息缺失或为通用值时，再依据内核暴露的 hypervisor 标记判断。
	// 例：部分云厂商把 DMI 改成通用字符串，但 CPUID 仍带 hypervisor 位。
	if genericVirtVendor(vendor) && genericVirtVendor(product) && cpuHasHypervisorFlag() {
		return "vm"
	}
	return "physical"
}

// cpuHasHypervisorFlag 检查 /proc/cpuinfo 是否带 hypervisor 标志位。
func cpuHasHypervisorFlag() bool {
	b, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(line, "flags") && !strings.HasPrefix(line, "Features") {
			continue
		}
		for _, f := range strings.Fields(line) {
			if f == "hypervisor" {
				return true
			}
		}
	}
	return false
}

// readBootTime 读取系统启动时间（unix 秒），来自 /proc/stat 的 btime。
func readBootTime() int64 {
	for _, line := range strings.Split(readTrim("/proc/stat"), "\n") {
		if !strings.HasPrefix(line, "btime ") {
			continue
		}
		if v, err := strconv.ParseInt(strings.TrimSpace(line[6:]), 10, 64); err == nil && v > 0 {
			return v
		}
	}
	return 0
}

// ---------- 磁盘 SMART 健康 ----------

var (
	dhMu         sync.Mutex
	dhAt         time.Time
	dhRefreshing bool
	dhList       []common.DiskHealth
)

const diskHealthEvery = 120 * time.Second

// readDiskHealth 返回缓存的磁盘健康摘要，到期时后台异步刷新（smartctl 单盘约 100~500ms）。
func readDiskHealth() []common.DiskHealth {
	dhMu.Lock()
	if time.Since(dhAt) >= diskHealthEvery && !dhRefreshing {
		dhRefreshing = true
		dhAt = time.Now()
		go refreshDiskHealth()
	}
	out := dhList
	dhMu.Unlock()
	return out
}

func refreshDiskHealth() {
	defer func() {
		dhMu.Lock()
		dhRefreshing = false
		dhMu.Unlock()
	}()

	sc := findTool("smartctl")
	if sc == "" {
		return // 未安装 smartmontools，静默跳过（不自动安装，避免影响生产机）
	}
	var list []common.DiskHealth
	seen := map[string]bool{}
	for _, pat := range []string{"/sys/block/sd*", "/sys/block/nvme*", "/sys/block/vd*", "/sys/block/hd*"} {
		devs, err := filepath.Glob(pat)
		if err != nil {
			continue
		}
		for _, dev := range devs {
			name := filepath.Base(dev)
			if seen[name] {
				continue
			}
			seen[name] = true
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			out, err := exec.CommandContext(ctx, sc, "-H", "-A", "-i", "/dev/"+name).Output()
			cancel()
			if err != nil && len(out) == 0 {
				continue // 权限不足或设备不支持（U 盘、虚拟盘），跳过
			}
			dh := parseSmartctlHealth(string(out))
			dh.Name = name
			if dh.Health == "" {
				dh.Health = "UNKNOWN"
			}
			list = append(list, dh)
			if len(list) >= 16 {
				break
			}
		}
	}
	dhMu.Lock()
	dhList = list
	dhMu.Unlock()
}

// ---------- 物理内存条 ----------

var (
	memMu         sync.Mutex
	memAt         time.Time
	memRefreshing bool
	memMods       []common.MemModule
)

const memModulesEvery = 30 * time.Minute

// readMemModules 返回缓存的内存条明细，到期后台刷新（dmidecode -t 16/17 需要 root）。
func readMemModules() []common.MemModule {
	memMu.Lock()
	if time.Since(memAt) >= memModulesEvery && !memRefreshing {
		memRefreshing = true
		memAt = time.Now()
		go refreshMemModules()
	}
	out := memMods
	memMu.Unlock()
	return out
}

func refreshMemModules() {
	defer func() {
		memMu.Lock()
		memRefreshing = false
		memMu.Unlock()
	}()
	dm := findTool("dmidecode")
	if dm == "" {
		return // 精简镜像 / 容器里通常没有 dmidecode，静默跳过
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	out, err := exec.CommandContext(ctx, dm, "-t", "17").Output()
	cancel()
	if err != nil && len(out) == 0 {
		return // 非 root 时 dmidecode 无权限，留空即可
	}
	list := parseDmidecodeMemory(string(out))
	if len(list) > 32 {
		list = list[:32]
	}
	memMu.Lock()
	memMods = list
	memMu.Unlock()
}

// collectHardwareExt 把硬件扩展指标填充进 SysInfo（仅 Linux）。
func collectHardwareExt(si *common.SysInfo) {
	si.CPUFreqMHz, si.CPUMaxFreqMHz = readCPUFreq()
	si.Fans = readFans()
	if g := readGPUInfo(); g.model != "" || g.usage > 0 || g.memTotal > 0 {
		si.GPUModel = g.model
		si.GPUUsage = g.usage
		si.GPUMemUsed = g.memUsed
		si.GPUMemTotal = g.memTotal
		si.GPUPower = g.power
	}
	si.BatteryPct, si.BatteryState = readBattery()
	si.MemModules = readMemModules()
	si.HWModel = readHWModel()
	si.Virt = readVirt()
	si.BootTime = readBootTime()
	si.DiskHealth = readDiskHealth()
}

// ---------- 整机型号 ----------

// readHWModel 读取整机型号（DMI product_name + sys_vendor），如
// 「Dell Inc. PowerEdge R740」「ASUS ProArt X670E」；组装机占位串被过滤后返回空。
func readHWModel() string {
	return joinModelParts(
		readTrim("/sys/class/dmi/id/sys_vendor"),
		readTrim("/sys/class/dmi/id/product_name"),
	)
}
