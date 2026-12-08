//go:build linux

package agent

// Linux 平台机器信息采集：仅依赖 /proc 与 syscall，无需外部依赖。

import (
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"x-watch/internal/common"
)

var (
	lastCPU     Jiffies               // 上次 /proc/stat 采样，用于计算 CPU 使用率
	lastNet     NetRate               // 上次网络流量采样（汇总）
	lastDisk    DiskRate              // 上次磁盘 IO 采样（汇总）
	lastNetIf   map[string]devCounter // 按网卡的上次累计值
	lastDiskPer map[string]devCounter // 按硬盘的上次累计值
)

// Jiffies CPU 时间片快照。
type Jiffies struct {
	Idle  uint64
	Total uint64
	valid bool
}

// NetRate 网络速率采样快照。
type NetRate struct {
	Rx, Tx uint64
	At     time.Time
	valid  bool
}

// DiskRate 磁盘累计读写扇区采样快照。
type DiskRate struct {
	Read, Write uint64 // 累计扇区数（512 B/扇区）
	At          time.Time
	valid       bool
}

func readTrim(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// readOSName 读取发行版名称（/etc/os-release 的 PRETTY_NAME）。
// OpenWrt 优先用 /etc/openwrt_release，能带上版本与代号（如 "OpenWrt 23.05.3"）。
func readOSName() string {
	if isOpenWrt() {
		return openwrtOSName()
	}
	for _, line := range strings.Split(readTrim("/etc/os-release"), "\n") {
		if strings.HasPrefix(line, "PRETTY_NAME=") {
			return strings.Trim(strings.TrimPrefix(line, "PRETTY_NAME="), `"`)
		}
	}
	return ""
}

func readCPUModel() (string, int, int) {
	b, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return "", runtime.NumCPU(), 0
	}
	model, cores := "", 0
	phys := map[string]map[string]bool{} // physical id -> core ids
	pkg := "0"
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "model name") {
			if model == "" {
				if i := strings.Index(line, ":"); i >= 0 {
					model = strings.TrimSpace(line[i+1:])
				}
			}
		} else if strings.HasPrefix(line, "processor") {
			cores++
		} else if strings.HasPrefix(line, "physical id") {
			if i := strings.Index(line, ":"); i >= 0 {
				pkg = strings.TrimSpace(line[i+1:])
			}
		} else if strings.HasPrefix(line, "core id") {
			if i := strings.Index(line, ":"); i >= 0 {
				if phys[pkg] == nil {
					phys[pkg] = map[string]bool{}
				}
				phys[pkg][strings.TrimSpace(line[i+1:])] = true
			}
		}
	}
	if cores == 0 {
		cores = runtime.NumCPU()
	}
	if model == "" {
		// MIPS/ARM 路由器（OpenWrt）没有 "model name"，改读 system type / cpu model / Hardware
		model = openwrtCPUFallback()
	}
	physN := 0
	for _, m := range phys {
		physN += len(m)
	}
	return model, cores, physN
}

func readMemInfo() (total, avail, swapTotal, swapFree uint64) {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, 0, 0, 0
	}
	get := func(prefix string) uint64 {
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(line, prefix+":") {
				f := strings.Fields(strings.TrimPrefix(line, prefix+":"))
				if len(f) >= 1 {
					v, _ := strconv.ParseUint(f[0], 10, 64)
					return v * 1024 // kB → B
				}
			}
		}
		return 0
	}
	total = get("MemTotal")
	avail = get("MemAvailable")
	if avail == 0 && total > 0 {
		// 老内核（部分路由器 3.x/4.x 定制内核）无 MemAvailable：按可用内存口径估算
		a := get("MemFree") + get("Buffers") + get("Cached") + get("SReclaimable")
		if sh := get("Shmem"); a > sh {
			a -= sh
		}
		if a > 0 && a <= total {
			avail = a
		}
	}
	return total, avail, get("SwapTotal"), get("SwapFree")
}

// readCPUSample 读取 /proc/stat 累计时间片。
func readCPUSample() Jiffies {
	for _, line := range strings.Split(readTrim("/proc/stat"), "\n") {
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		f := strings.Fields(line)[1:]
		var total, idle uint64
		for i, v := range f {
			n, _ := strconv.ParseUint(v, 10, 64)
			total += n
			if i == 3 || i == 4 { // idle + iowait
				idle += n
			}
		}
		return Jiffies{Idle: idle, Total: total, valid: true}
	}
	return Jiffies{}
}

// isVirtualLinuxIf 判断 /proc/net/dev 中的接口是否虚拟适配器（应从网卡速率列表剔除）。
// 保留真实物理网卡（eth*/ens*/enp*/wlan*/bond* 等），剔除容器/网桥/隧道/虚拟设备。
func isVirtualLinuxIf(name string) bool {
	if name == "" || name == "lo" {
		return true
	}
	prefixes := []string{
		"docker", "veth", "br-", "virbr", "vnet", "tun", "tap", "dummy",
		"sit", "gre", "gretap", "ip6tnl", "ip6gre", "wg", "vxlan", "geneve",
		"cni", "flannel", "cali", "macvlan", "ipvl", "ifb", "teql", "nlmon",
		"vcan", "near", "wwan", "rmnet", "rndis", "usb", "PPP", "ppp",
	}
	for _, p := range prefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// readNetStats 读取 /proc/net/dev：返回汇总与各网卡累计收发字节（跳过 loopback / 虚拟接口）。
func readNetStats() (rx, tx uint64, per map[string][2]uint64) {
	per = map[string][2]uint64{}
	b, err := os.ReadFile("/proc/net/dev")
	if err != nil {
		return 0, 0, per
	}
	for _, line := range strings.Split(string(b), "\n") {
		i := strings.Index(line, ":")
		if i < 0 {
			continue
		}
		name := strings.TrimSpace(line[:i])
		if isVirtualLinuxIf(name) {
			continue
		}
		f := strings.Fields(line[i+1:])
		if len(f) < 9 {
			continue
		}
		r, _ := strconv.ParseUint(f[0], 10, 64)
		t, _ := strconv.ParseUint(f[8], 10, 64)
		rx += r
		tx += t
		per[name] = [2]uint64{r, t}
	}
	return rx, tx, per
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// isWholeDisk 判断 /proc/diskstats 中的设备是否为整盘（排除分区/环回/内存盘/光驱）。
// /proc/diskstats 同时列出 sda 与 sda1、nvme0n1 与 nvme0n1p1，重复累加会翻倍。
func isWholeDisk(name string) bool {
	if name == "" || strings.HasPrefix(name, "loop") || strings.HasPrefix(name, "ram") ||
		strings.HasPrefix(name, "dm-") || strings.HasPrefix(name, "sr") || strings.HasPrefix(name, "fd") ||
		// 路由器（OpenWrt）的 SPI-NAND/NOR、UBI、zram、网络块设备不是真实磁盘，
		// 读扇区恒为 0，纳入统计只会产生一堆恒为 0 的伪设备。
		strings.HasPrefix(name, "mtd") || strings.HasPrefix(name, "ubiblock") ||
		strings.HasPrefix(name, "zram") || strings.HasPrefix(name, "nbd") {
		return false
	}
	if i := strings.LastIndex(name, "p"); i > 0 && allDigits(name[i+1:]) &&
		(strings.HasPrefix(name, "nvme") || strings.HasPrefix(name, "mmcblk")) {
		return false
	}
	for _, pfx := range []string{"sd", "vd", "xvd", "hd"} {
		if strings.HasPrefix(name, pfx) && len(name) > len(pfx) &&
			name[len(pfx)] >= 'a' && name[len(pfx)] <= 'z' && allDigits(name[len(pfx)+1:]) {
			return false
		}
	}
	return true
}

// isDiskPartition 判断设备名是否为真实磁盘分区：分区统计按挂载点对应，
// 用户看到的 C: / /dev/sda1 与 IO 图表必须同名对应，不能再用整盘 sda 代替。
// 示例：sda1 / vda1 / nvme0n1p1 / mmcblk0p1 / loop0p1（容器）都算分区；
// 整盘 sda / nvme0n1 与纯虚拟设备（dm-/ram/zram/ramdisk）不算。
func isDiskPartition(name string) bool {
	if name == "" || strings.HasPrefix(name, "loop") || strings.HasPrefix(name, "ram") ||
		strings.HasPrefix(name, "dm-") || strings.HasPrefix(name, "sr") || strings.HasPrefix(name, "fd") ||
		strings.HasPrefix(name, "mtd") || strings.HasPrefix(name, "ubiblock") ||
		strings.HasPrefix(name, "zram") || strings.HasPrefix(name, "nbd") {
		return false
	}
	// nvme0n1p1 / mmcblk0p1
	if i := strings.LastIndex(name, "p"); i > 0 && allDigits(name[i+1:]) &&
		(strings.HasPrefix(name, "nvme") || strings.HasPrefix(name, "mmcblk")) {
		return true
	}
	// sda1 / vda1 / xvda1 / hda1
	for _, pfx := range []string{"sd", "vd", "xvd", "hd"} {
		if strings.HasPrefix(name, pfx) && len(name) > len(pfx) &&
			name[len(pfx)] >= 'a' && name[len(pfx)] <= 'z' && allDigits(name[len(pfx)+1:]) {
			return true
		}
	}
	return false
}

// readDiskStats 读取 /proc/diskstats，按**分区**汇总累计读写扇区数（512 B/扇区）。
// per 里同时保留挂载在 dm-/md 上的逻辑设备（LVM、软 RAID），仅用于按挂载点展示，
// 不计入汇总，避免与底层物理分区重复计数。
func readDiskStats() (read, write uint64, per map[string][2]uint64) {
	per = map[string][2]uint64{}
	b, err := os.ReadFile("/proc/diskstats")
	if err != nil {
		return 0, 0, per
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) < 10 {
			continue
		}
		name := f[2]
		r, _ := strconv.ParseUint(f[5], 10, 64) // sectors read
		w, _ := strconv.ParseUint(f[9], 10, 64) // sectors written
		switch {
		case isDiskPartition(name):
			read += r
			write += w
			per[name] = [2]uint64{r, w}
		case strings.HasPrefix(name, "dm-"), strings.HasPrefix(name, "md"):
			per[name] = [2]uint64{r, w}
		}
	}
	return read, write, per
}

// diskDevMounts 返回磁盘设备名（/proc/diskstats 中的名字）→ 挂载点。
// 用 /proc/self/mountinfo 的 major:minor 精确对应，可覆盖 sda2 / nvme0n1p1 / dm-0（LVM），
// 未挂载分区与 swap 天然不在挂载表里，因此不会出现在 IO 曲线上。结果缓存 30 秒。
func diskDevMounts() map[string]string {
	diskMountMu.Lock()
	defer diskMountMu.Unlock()
	if diskMountCache != nil && time.Since(diskMountAt) < diskMountEvery {
		return diskMountCache
	}
	diskMountCache = mergeDevMounts(readDiskDevByMajMin(), readMountInfo())
	diskMountAt = time.Now()
	return diskMountCache
}

var (
	diskMountMu    sync.Mutex
	diskMountAt    time.Time
	diskMountCache map[string]string
)

const diskMountEvery = 30 * time.Second

// readMountInfo 读取并解析 /proc/self/mountinfo。
func readMountInfo() map[string]string {
	b, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return nil
	}
	return parseMountInfo(string(b))
}

// readDiskDevByMajMin 建立 "主设备号:次设备号" → 内核设备名 的映射。
func readDiskDevByMajMin() map[string]string {
	out := map[string]string{}
	b, err := os.ReadFile("/proc/diskstats")
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		out[f[0]+":"+f[1]] = f[2]
	}
	return out
}

// diskIOSeries 把设备名的 IO 速率改写成挂载点名称，并丢掉未挂载设备（含 swap）。
func diskIOSeries(per map[string][2]uint64) map[string][2]uint64 {
	if len(per) == 0 {
		return per
	}
	mounts := diskDevMounts()
	out := make(map[string][2]uint64, len(mounts))
	matched := false
	for dev, v := range per {
		if mp, ok := mounts[dev]; ok {
			out[mp] = v
			matched = true
		}
	}
	if !matched {
		return per // 容器等场景读不到挂载表，保留设备名，至少不丢数据
	}
	return out
}

// diskVolumes 统计所有真实磁盘分区的容量汇总与各分区明细（使用量与使用率）。
// 名称统一用挂载点（/ /home /boot），与 IO 曲线同名对应；swap 未挂载，不计入。
func diskVolumes() (total, free uint64, vols []common.DiskVol) {
	mk := func(name, mount string) bool {
		var st syscall.Statfs_t
		if err := syscall.Statfs(mount, &st); err != nil || st.Blocks == 0 {
			return false
		}
		bsize := uint64(st.Bsize)
		t := st.Blocks * bsize
		avail := st.Bavail * bsize
		used := t - avail
		total += t
		free += avail
		p := 0.0
		if t > 0 {
			p = float64(used) / float64(t) * 100
		}
		vols = append(vols, common.DiskVol{Name: name, Used: used, Total: t, Percent: p})
		return true
	}
	mounts := diskDevMounts()
	points := make([]string, 0, len(mounts))
	for _, mp := range mounts {
		points = append(points, mp)
	}
	sort.Strings(points)
	for _, mp := range points {
		mk(mp, mp)
	}
	if len(vols) == 0 {
		mk("/", "/")
	}
	return total, free, vols
}

// readTCPStates 统计 /proc/net/tcp 与 tcp6 的连接状态数量。
func readTCPStates() (est, listen, tw, cw int) {
	parse := func(path string) {
		b, err := os.ReadFile(path)
		if err != nil {
			return
		}
		for _, line := range strings.Split(string(b), "\n")[1:] {
			f := strings.Fields(strings.TrimSpace(line))
			if len(f) < 4 {
				continue
			}
			switch f[3] {
			case "01":
				est++
			case "0A":
				listen++
			case "06":
				tw++
			case "08":
				cw++
			}
		}
	}
	parse("/proc/net/tcp")
	parse("/proc/net/tcp6")
	return
}

// readTempInput 读取 sysfs 温度传感器（单位毫摄氏度），换算为摄氏度；异常值返回 0。
func readTempInput(path string) float64 {
	s := readTrim(path)
	if s == "" {
		return 0
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v <= 0 {
		return 0
	}
	c := v / 1000
	if c > 200 { // 明显异常，视为不支持
		return 0
	}
	return c
}

// hwmonTempPaths 返回 hwmon 目录下的温度输入文件，兼容直接位于目录及 device/ 子目录两种布局。
func hwmonTempPaths(dir string) []string {
	out := []string{}
	for _, pat := range []string{
		filepath.Join(dir, "temp*_input"),
		filepath.Join(dir, "device", "temp*_input"),
	} {
		if files, err := filepath.Glob(pat); err == nil {
			out = append(out, files...)
		}
	}
	return out
}

// readLinuxCPUTemp 读取 CPU / SoC 温度：优先 hwmon 芯片，回退 thermal_zone 中 cpu/soc 类型，取最大值。
func readLinuxCPUTemp() float64 {
	var best float64
	if names, err := filepath.Glob("/sys/class/hwmon/hwmon*/name"); err == nil {
		for _, nf := range names {
			n := strings.ToLower(strings.TrimSpace(readTrim(nf)))
			if n == "" || !(strings.Contains(n, "coretemp") || strings.Contains(n, "k10temp") ||
				strings.Contains(n, "zenpower") || strings.Contains(n, "cpu_thermal") ||
				strings.Contains(n, "cpu") || strings.Contains(n, "x86_pkg_temp")) {
				continue
			}
			temps, err := filepath.Glob(filepath.Join(filepath.Dir(nf), "temp*_input"))
			if err != nil {
				continue
			}
			for _, tf := range temps {
				if v := readTempInput(tf); v > best {
					best = v
				}
			}
		}
	}
	if best > 0 {
		return best
	}
	if types, err := filepath.Glob("/sys/class/thermal/thermal_zone*/type"); err == nil {
		for _, tf := range types {
			t := strings.ToLower(strings.TrimSpace(readTrim(tf)))
			if !strings.Contains(t, "cpu") && !strings.Contains(t, "soc") && !strings.Contains(t, "x86_pkg_temp") {
				continue
			}
			if v := readTempInput(filepath.Join(filepath.Dir(tf), "temp")); v > best {
				best = v
			}
		}
	}
	return best
}

// readLinuxDiskTemp 读取 NVMe 与 drivetemp (SATA/SAS) 传感器最高温度，0 表示无可用传感器。
func readLinuxDiskTemp() float64 {
	// 优先按 hwmon 芯片名匹配（nvme / drivetemp），覆盖 device/ 子目录布局。
	best := readHwmonTempByKeywords([]string{"nvme", "drivetemp"}, nil)
	seen := map[string]bool{}
	for _, pat := range []string{
		"/sys/class/nvme/nvme*/device/temp1_input",
		"/sys/class/nvme/nvme*/temp1_input",
		"/sys/class/block/*/device/hwmon/hwmon*/temp1_input",
	} {
		files, err := filepath.Glob(pat)
		if err != nil {
			continue
		}
		for _, f := range files {
			if seen[f] {
				continue
			}
			seen[f] = true
			if v := readTempInput(f); v > best {
				best = v
			}
		}
	}
	return best
}

// readHwmonTempByKeywords 按 hwmon 芯片名称关键词读取最高温度（毫度→摄氏度）。
func readHwmonTempByKeywords(include, exclude []string) float64 {
	var best float64
	names, err := filepath.Glob("/sys/class/hwmon/hwmon*/name")
	if err != nil {
		return 0
	}
	for _, nf := range names {
		n := strings.ToLower(strings.TrimSpace(readTrim(nf)))
		if n == "" {
			continue
		}
		match := func(k string) bool {
			if k == "xe" { // 过短且易误判，按词边界匹配（如 nct6798 不应命中 xe）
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
		ok := false
		for _, k := range include {
			if match(k) {
				ok = true
				break
			}
		}
		if !ok {
			continue
		}
		skip := false
		for _, k := range exclude {
			if match(k) {
				skip = true
				break
			}
		}
		if skip {
			continue
		}
		temps := hwmonTempPaths(filepath.Dir(nf))
		for _, tf := range temps {
			if v := readTempInput(tf); v > best {
				best = v
			}
		}
	}
	return best
}

// readLinuxGPUTemp 读取显卡温度：hwmon 芯片名或 DRM card 设备下的 hwmon。
func readLinuxGPUTemp() float64 {
	best := readHwmonTempByKeywords([]string{"gpu", "amdgpu", "nvidia", "i915", "xe", "radeon", "nouveau", "vga"}, nil)
	if best > 0 {
		return best
	}
	if paths, err := filepath.Glob("/sys/class/drm/card*/device/hwmon/hwmon*/temp*_input"); err == nil {
		for _, p := range paths {
			if v := readTempInput(p); v > best {
				best = v
			}
		}
	}
	return best
}

// readLinuxBoardTemp 读取主板 / 系统温度：Super I/O 芯片优先，回退 ACPI 热区（排除 CPU 类型）。
func readLinuxBoardTemp() float64 {
	best := readHwmonTempByKeywords([]string{"nct", "it87", "superio", "sio", "asus", "gigabyte", "msi", "board", "chipset", "acpi", "w836", "lm78", "lm75", "max6657"}, []string{"cpu", "gpu"})
	if best > 0 {
		return best
	}
	if types, err := filepath.Glob("/sys/class/thermal/thermal_zone*/type"); err == nil {
		for _, tf := range types {
			t := strings.ToLower(strings.TrimSpace(readTrim(tf)))
			if !strings.Contains(t, "acpi") && !strings.Contains(t, "board") &&
				!strings.Contains(t, "system") && !strings.Contains(t, "chipset") {
				continue
			}
			if v := readTempInput(filepath.Join(filepath.Dir(tf), "temp")); v > best {
				best = v
			}
		}
	}
	return best
}

// collectSysInfo 采集机器信息快照。
func collectSysInfo() *common.SysInfo {
	si := &common.SysInfo{Arch: runtime.GOARCH, Procs: -1}
	esxi := isESXi()
	si.OSName = readOSName()
	if esxi { // ESXi 没有 /etc/os-release，用 release 文件 / esxcli 标识真实平台
		si.OSName = esxiOSName()
	} else if si.OSName == "" {
		si.OSName = "Linux"
	}
	si.Kernel = readTrim("/proc/sys/kernel/osrelease")

	si.CPUModel, si.CPUCores, si.PhysCores = readCPUModel()
	if esxi && si.CPUModel == "" {
		m, c, p := esxiCPUInfo()
		si.CPUModel, si.CPUCores, si.PhysCores = m, c, p
	}

	// 内存
	total, avail, swapTotal, swapFree := readMemInfo()
	if esxi && total == 0 {
		total = esxiMemTotal()
		avail = 0 // ESXi 的 /proc/meminfo 不可用时按已用=总量保守展示
	}
	si.MemTotal, si.MemUsed = total, total-avail
	si.SwapTotal, si.SwapUsed = swapTotal, swapTotal-swapFree

	// 磁盘：统计所有真实分区的容量汇总与明细，与前端「磁盘使用 / 磁盘数量 / 按分区」一致。
	si.DiskTotal, si.DiskFree, si.DiskVols = diskVolumes()
	si.DiskCount = len(si.DiskVols)
	if esxi && si.DiskTotal == 0 {
		si.DiskTotal, si.DiskFree = esxiDiskCapacity()
		si.DiskCount = 1
	}

	// 运行时长
	if up := readTrim("/proc/uptime"); up != "" {
		if i := strings.Index(up, " "); i > 0 {
			up = up[:i]
		}
		if f, err := strconv.ParseFloat(up, 64); err == nil {
			si.UptimeSec = uint64(f)
		}
	}
	if esxi && si.UptimeSec == 0 {
		si.UptimeSec = esxiUptime()
	}

	// 负载
	if la := readTrim("/proc/loadavg"); la != "" {
		if f := strings.Fields(la); len(f) >= 3 {
			si.Load = f[0] + " / " + f[1] + " / " + f[2]
		}
	}

	// 进程数
	if ents, err := os.ReadDir("/proc"); err == nil {
		n := 0
		for _, e := range ents {
			if e.IsDir() && e.Name()[0] >= '0' && e.Name()[0] <= '9' {
				n++
			}
		}
		si.Procs = n
	}

	// CPU 使用率（两次采集间隔）
	if cur := readCPUSample(); cur.valid {
		if lastCPU.valid && cur.Total > lastCPU.Total {
			dTotal := cur.Total - lastCPU.Total
			dIdle := cur.Idle - lastCPU.Idle
			if dTotal > 0 {
				si.CPUPercent = float64(dTotal-dIdle) / float64(dTotal) * 100
				if si.CPUPercent < 0 {
					si.CPUPercent = 0
				}
			}
		}
		lastCPU = cur
	}

	// 网络累计与实时速率（汇总 + 按网卡）
	rx, tx, perIf := readNetStats()
	if isOpenWrt() {
		// OpenWrt 主 LAN 口是 br-lan（通用实现会跳过 br-*），且 DSA 从属口重复计数
		rx, tx, perIf = openwrtNetStats()
	}
	if esxi && !esxiProcUsable("/proc/net/dev") {
		rx, tx, perIf = esxiNetStats()
	}
	si.NetRx, si.NetTx = rx, tx
	now := time.Now()
	if lastNet.valid && rx >= lastNet.Rx && tx >= lastNet.Tx {
		d := now.Sub(lastNet.At).Seconds()
		if d > 0 {
			si.NetRxRate = float64(rx-lastNet.Rx) / d
			si.NetTxRate = float64(tx-lastNet.Tx) / d
			if si.NetRxRate < 0 {
				si.NetRxRate = 0
			}
			if si.NetTxRate < 0 {
				si.NetTxRate = 0
			}
		}
	}
	lastNet = NetRate{Rx: rx, Tx: tx, At: now, valid: true}
	si.NetIfRate = devRates(perIf, lastNetIf, now, 1)
	lastNetIf = saveDevCounters(perIf, lastNetIf, now)

	// 磁盘 IO 速率（整盘累计扇区差值 × 512 字节；按分区同理）
	dr, dw, perDisk := readDiskStats()
	if esxi && !esxiProcUsable("/proc/diskstats") {
		dr, dw, perDisk = esxiDiskStats()
	} else {
		// 分区设备名换成挂载点（/ /home /boot），swap 与未挂载分区不出现。
		perDisk = diskIOSeries(perDisk)
	}
	if lastDisk.valid && dr >= lastDisk.Read && dw >= lastDisk.Write {
		d := now.Sub(lastDisk.At).Seconds()
		if d > 0 {
			si.DiskReadRate = float64(dr-lastDisk.Read) * 512 / d
			si.DiskWriteRate = float64(dw-lastDisk.Write) * 512 / d
		}
	}
	lastDisk = DiskRate{Read: dr, Write: dw, At: now, valid: true}
	si.DiskIORate = devRates(perDisk, lastDiskPer, now, 512)
	lastDiskPer = saveDevCounters(perDisk, lastDiskPer, now)

	// TCP 连接统计
	si.TCPEst, si.TCPListen, si.TCPTw, si.TCPCw = readTCPStates()
	// 硬件温度：sysfs 直读优先 → lm-sensors 补齐 → smartctl/hddtemp 命令兜底硬盘 →
	// ESXi IPMI 传感器兜底（均后台缓存，不阻塞心跳）
	lmC, lmG, lmB, lmD := readLMSensors()
	si.CPUTemp = tempOrFallback(readLinuxCPUTemp(), lmC)
	si.GPUTemp = tempOrFallback(readLinuxGPUTemp(), lmG)
	si.BoardTemp = tempOrFallback(readLinuxBoardTemp(), lmB)
	si.DiskTemp = tempOrFallback(readLinuxDiskTemp(), lmD)
	if si.DiskTemp == 0 {
		// sysfs 与 lm-sensors 都没有硬盘传感器时，smartctl / hddtemp 命令兜底（telegraf temp 同思路）
		si.DiskTemp = readDiskCmdTemp()
	}
	if isOpenWrt() && si.CPUTemp == 0 {
		// 路由器 SoC 热区类型常不含 cpu/soc（如 mt7621），补一次兜底读取
		si.CPUTemp = openwrtSoCTemp()
	}
	if esxi {
		ec, eg, eb, ed := esxiTemps()
		si.CPUTemp = tempOrFallback(si.CPUTemp, ec)
		si.GPUTemp = tempOrFallback(si.GPUTemp, eg)
		si.BoardTemp = tempOrFallback(si.BoardTemp, eb)
		si.DiskTemp = tempOrFallback(si.DiskTemp, ed)
	}
	// 硬件扩展指标：CPU 频率 / 风扇 / GPU 负载 / 电池 / 虚拟化 / 启动时间 / 磁盘健康。
	// 全部走缓存与后台刷新，任意一项读不到都只是留空，不影响心跳。
	collectHardwareExt(si)
	return si
}
