//go:build linux

package agent

// VMware ESXi 支持：ESXi 的 VMkernel 提供 Linux 兼容系统调用，静态 Go 二进制可直接运行，
// 但 /proc 不完整且没有包管理器。这里用 esxcli（以及 IPMI 传感器）作为 /proc 与
// lm-sensors 之外的回退数据源，让节点详情里的 CPU / 内存 / 网络 / 磁盘 / 温度均有值。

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
	esxiOnce sync.Once
	esxiHost bool
)

// isESXi 检测当前是否运行在 VMware ESXi（VMkernel）上。
// 判定顺序：release 文件 / 配置文件 → uname → esxcli 可执行文件，命中任一即可。
func isESXi() bool {
	esxiOnce.Do(func() {
		for _, p := range []string{"/etc/vmware-release", "/etc/vmware/esx.conf"} {
			if _, err := os.Stat(p); err == nil {
				esxiHost = true
				return
			}
		}
		if out, err := exec.Command("uname", "-s").Output(); err == nil {
			s := strings.ToLower(strings.TrimSpace(string(out)))
			if strings.Contains(s, "vmkernel") || strings.Contains(s, "vmware esxi") {
				esxiHost = true
				return
			}
		}
		if _, err := os.Stat("/usr/bin/esxcli"); err == nil {
			esxiHost = true
		}
	})
	return esxiHost
}

// esxiProcUsable 判断 /proc 文件是否存在且有内容，避免 ESXi 上每次心跳都启动多个 esxcli 进程。
func esxiProcUsable(path string) bool {
	b, err := os.ReadFile(path)
	return err == nil && len(strings.TrimSpace(string(b))) > 0
}

// esxRun 调用 esxcli，返回合并输出（带超时，失败返回空串，绝不阻塞心跳）。
func esxRun(timeout time.Duration, args ...string) string {
	bin := "/usr/bin/esxcli"
	if _, err := os.Stat(bin); err != nil {
		if p, err := exec.LookPath("esxcli"); err == nil {
			bin = p
		} else {
			return ""
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, _ := exec.CommandContext(ctx, bin, args...).CombinedOutput()
	return string(out)
}

// esxiOSName 读取 /etc/vmware-release，规范化为 "VMware ESXi 8.0.3 build-24022510"。
func esxiOSName() string {
	if s := readTrim("/etc/vmware-release"); s != "" {
		return s
	}
	if out := esxRun(3*time.Second, "hardware", "platform", "get"); out != "" {
		for _, line := range strings.Split(out, "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(strings.ToLower(line), "product name:") {
				return strings.TrimSpace(line[strings.Index(line, ":")+1:])
			}
		}
	}
	return "VMware ESXi"
}

// esxiCPUInfo 通过 esxcli 补齐 CPU 型号 / 逻辑核 / 物理核。解析失败返回空串或 0。
// 结果缓存，避免每次心跳都启动 esxcli 进程。
var esxiCPUCache struct {
	once  sync.Once
	model string
	cores int
	phys  int
}

func esxiCPUInfo() (string, int, int) {
	esxiCPUCache.once.Do(func() {
		out := esxRun(5*time.Second, "hardware", "cpu", "list")
		for _, line := range strings.Split(out, "\n") {
			line = strings.TrimSpace(line)
			// 典型输出： "CPU0: Intel(R) Xeon(R) CPU E5-2680 v4 @ 2.40GHz"
			if strings.HasPrefix(strings.ToLower(line), "cpu") {
				if i := strings.Index(line, ":"); i > 0 {
					m := strings.TrimSpace(line[i+1:])
					if m != "" && !strings.EqualFold(m, "unknown") {
						esxiCPUCache.model = m
						break
					}
				}
			}
		}
		global := esxRun(5*time.Second, "hardware", "cpu", "global", "get")
		getInt := func(key string) int {
			for _, line := range strings.Split(global, "\n") {
				line = strings.TrimSpace(line)
				if i := strings.Index(line, ":"); i > 0 && strings.EqualFold(strings.TrimSpace(line[:i]), key) {
					v, _ := strconv.Atoi(strings.TrimSpace(line[i+1:]))
					return v
				}
			}
			return 0
		}
		esxiCPUCache.cores = getInt("Logical CPUs")
		if esxiCPUCache.cores == 0 {
			esxiCPUCache.cores = getInt("CPU Cores")
		}
		esxiCPUCache.phys = getInt("CPU Cores")
		if esxiCPUCache.phys == 0 {
			esxiCPUCache.phys = getInt("CPU Packages")
		}
	})
	return esxiCPUCache.model, esxiCPUCache.cores, esxiCPUCache.phys
}

// esxiMemTotal 通过 esxcli 读取物理内存总量（字节）。
var esxiMemCache struct {
	once  sync.Once
	total uint64
}

func esxiMemTotal() uint64 {
	esxiMemCache.once.Do(func() {
		out := esxRun(5*time.Second, "hardware", "memory", "get")
		for _, line := range strings.Split(out, "\n") {
			line = strings.TrimSpace(line)
			if i := strings.Index(line, ":"); i > 0 && strings.EqualFold(strings.TrimSpace(line[:i]), "Physical Memory") {
				f := strings.Fields(strings.TrimSpace(line[i+1:]))
				if len(f) > 0 {
					esxiMemCache.total, _ = strconv.ParseUint(f[0], 10, 64)
				}
			}
		}
	})
	return esxiMemCache.total
}

// esxiFirstColumnValues 从 esxcli 表格输出中提取首列标识（跳过表头与缩进行）。
func esxiFirstColumnValues(out string, limit int) []string {
	var outList []string
	for _, line := range strings.Split(out, "\n") {
		if line == "" || strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			continue
		}
		f := strings.Fields(strings.TrimSpace(line))
		if len(f) == 0 {
			continue
		}
		name := strings.TrimSuffix(f[0], ":")
		low := strings.ToLower(name)
		if low == "name" || low == "device" || low == "sensor" || strings.HasPrefix(name, "---") {
			continue
		}
		outList = append(outList, name)
		if limit > 0 && len(outList) >= limit {
			break
		}
	}
	return outList
}

// esxiNum 从文本中提取第一个整数（兼容千分位逗号、单位后缀）。
func esxiNum(s string) uint64 {
	start, end := -1, -1
	for i, r := range s {
		if r >= '0' && r <= '9' {
			if start < 0 {
				start = i
			}
			end = i + 1
			continue
		}
		if start >= 0 && r == ',' && i+1 < len(s) && s[i+1] >= '0' && s[i+1] <= '9' {
			continue
		}
		if start >= 0 {
			break
		}
	}
	if start < 0 {
		return 0
	}
	v, _ := strconv.ParseUint(strings.ReplaceAll(s[start:end], ",", ""), 10, 64)
	return v
}

// esxiNetStats 在 /proc/net/dev 不可用时，用 esxcli network nic stats get 汇总各物理网卡收发字节。
func esxiNetStats() (rx, tx uint64, per map[string][2]uint64) {
	per = map[string][2]uint64{}
	list := esxiFirstColumnValues(esxRun(5*time.Second, "network", "nic", "list"), 12)
	for _, nic := range list {
		out := esxRun(3*time.Second, "network", "nic", "stats", "get", "-n", nic)
		var r, t uint64
		for _, line := range strings.Split(out, "\n") {
			low := strings.ToLower(line)
			if !strings.Contains(low, "bytes") {
				continue
			}
			v := esxiNum(line)
			if v == 0 {
				continue
			}
			switch {
			case strings.Contains(low, "received") || strings.Contains(low, "rx"):
				if r == 0 {
					r = v
				}
			case strings.Contains(low, "transmit") || strings.Contains(low, "sent") || strings.Contains(low, "tx"):
				if t == 0 {
					t = v
				}
			}
		}
		if r > 0 || t > 0 {
			rx += r
			tx += t
			per[nic] = [2]uint64{r, t}
		}
	}
	return rx, tx, per
}

// esxiDiskStats 在 /proc/diskstats 不可用时，用 esxcli storage core device stats get 汇总各存储设备。
// 返回值统一折算为 512B 扇区数，以便复用现有的 devRates(..., 512) 计算 B/s。
func esxiDiskStats() (read, write uint64, per map[string][2]uint64) {
	per = map[string][2]uint64{}
	list := esxiFirstColumnValues(esxRun(6*time.Second, "storage", "core", "device", "list"), 16)
	for _, dev := range list {
		out := esxRun(3*time.Second, "storage", "core", "device", "stats", "get", "-d", dev)
		var r, w uint64
		for _, line := range strings.Split(out, "\n") {
			low := strings.ToLower(line)
			isRead := strings.Contains(low, "read")
			isWrite := strings.Contains(low, "write")
			if !isRead && !isWrite {
				continue
			}
			// 只取累计量字段，跳过时延 / IOPS 等瞬时值。
			if !strings.Contains(low, "bytes") && !strings.Contains(low, "kbytes") && !strings.Contains(low, "sector") {
				continue
			}
			v := esxiNum(line)
			if v == 0 {
				continue
			}
			if strings.Contains(low, "kbytes") {
				v *= 2 // KB → 512B 扇区
			} else if strings.Contains(low, "bytes") {
				v /= 512
			}
			if isRead && r == 0 {
				r = v
			}
			if isWrite && w == 0 {
				w = v
			}
		}
		if r > 0 || w > 0 {
			read += r
			write += w
			per[dev] = [2]uint64{r, w}
		}
	}
	return read, write, per
}

// esxiDiskCapacity 取 ESXi 上容量最大的已挂载 VMFS/NFS 数据存储，作为根分区容量回退。
// esxcli 表格列里「数值」和「单位」是两个字段，故按相邻 token 扫描容量对（Size / Free）。
func esxiDiskCapacity() (total, free uint64) {
	out := esxRun(5*time.Second, "storage", "filesystem", "list")
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(strings.TrimSpace(line))
		var sizes []uint64
		for i := 0; i+1 < len(f); i++ {
			if v := parseSizeGB(f[i] + " " + f[i+1]); v > 0 {
				sizes = append(sizes, v)
				i++ // 数值与单位成对消费
			}
		}
		if len(sizes) >= 2 && sizes[0] > total {
			total, free = sizes[0], sizes[1]
		}
	}
	return total, free
}

// parseSizeGB 将 "1024.00 GB" / "512.00 MB" / "2.00 TB" 转为字节。
func parseSizeGB(s string) uint64 {
	f := strings.Fields(strings.TrimSpace(s))
	if len(f) < 2 {
		return 0
	}
	v, err := strconv.ParseFloat(f[0], 64)
	if err != nil || v <= 0 {
		return 0
	}
	unit := strings.ToUpper(f[1])
	switch {
	case strings.HasPrefix(unit, "TB"):
		return uint64(v * 1024 * 1024 * 1024 * 1024)
	case strings.HasPrefix(unit, "GB"):
		return uint64(v * 1024 * 1024 * 1024)
	case strings.HasPrefix(unit, "MB"):
		return uint64(v * 1024 * 1024)
	}
	return 0
}

// esxiUptime 从 /proc/uptime 或 uptime 命令读取运行时长（秒）。
func esxiUptime() uint64 {
	if s := readTrim("/proc/uptime"); s != "" {
		if i := strings.Index(s, " "); i > 0 {
			s = s[:i]
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return uint64(f)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "uptime").Output()
	if err != nil {
		return 0
	}
	s := string(out)
	if i := strings.Index(s, " up "); i >= 0 {
		s = s[i+4:]
	}
	if i := strings.Index(s, ","); i > 0 {
		s = s[:i]
	}
	f := strings.Fields(s)
	if len(f) == 0 {
		return 0
	}
	days, hours, mins := 0, 0, 0
	for i := 0; i < len(f)-1; i += 2 {
		n, _ := strconv.Atoi(f[i])
		switch {
		case strings.Contains(f[i+1], "day"):
			days = n
		case strings.Contains(f[i+1], "min"):
			mins = n
		default:
			hours = n
		}
	}
	return uint64(days*86400 + hours*3600 + mins*60)
}

// ---- ESXi 温度（IPMI 传感器）----

var esxiTempCache struct {
	mu         sync.Mutex
	at         time.Time
	refresh    bool
	c, g, b, d float64
}

// esxiTemps 返回缓存的 IPMI 传感器温度（CPU/GPU/主板/硬盘，摄氏度）。
func esxiTemps() (float64, float64, float64, float64) {
	esxiTempCache.mu.Lock()
	if time.Since(esxiTempCache.at) >= 60*time.Second && !esxiTempCache.refresh {
		esxiTempCache.refresh = true
		esxiTempCache.at = time.Now()
		go refreshESXiTemps()
	}
	c, g, b, d := esxiTempCache.c, esxiTempCache.g, esxiTempCache.b, esxiTempCache.d
	esxiTempCache.mu.Unlock()
	return c, g, b, d
}

func refreshESXiTemps() {
	defer func() {
		esxiTempCache.mu.Lock()
		esxiTempCache.refresh = false
		esxiTempCache.mu.Unlock()
	}()
	out := esxRun(6*time.Second, "hardware", "ipmi", "sensors", "list")
	v := parseESXiSensors(out)
	if v[0]+v[1]+v[2]+v[3] == 0 {
		v = parseESXiSensors(esxRun(6*time.Second, "hardware", "ipmi", "sdr", "list"))
	}
	esxiTempCache.mu.Lock()
	esxiTempCache.c, esxiTempCache.g, esxiTempCache.b, esxiTempCache.d = v[0], v[1], v[2], v[3]
	esxiTempCache.mu.Unlock()
}

// parseESXiSensors 解析 esxcli hardware ipmi sensors list / sdr list 表格输出。
// 只采纳单位为 degree C / °C / Celsius 的行，按传感器名称关键词归类，同类取最大值。
func parseESXiSensors(out string) [4]float64 {
	var result [4]float64
	for _, line := range strings.Split(out, "\n") {
		low := strings.ToLower(line)
		if !strings.Contains(low, "degree") && !strings.Contains(low, "celsius") && !strings.Contains(line, "°C") {
			continue
		}
		// 传感器名称：取第一个字段之后的文本，去掉数字编号与读数列。
		f := strings.Fields(strings.TrimSpace(line))
		if len(f) < 3 {
			continue
		}
		name := strings.ToLower(strings.Join(f[1:len(f)-1], " "))
		if name == "" {
			continue
		}
		// 读数：取单位前的最后一个数字。
		idx := strings.Index(low, "degree")
		if idx < 0 {
			idx = strings.Index(low, "celsius")
		}
		if idx < 0 {
			idx = strings.Index(line, "°C")
		}
		segment := strings.TrimSpace(line[:idx])
		segFields := strings.Fields(segment)
		if len(segFields) == 0 {
			continue
		}
		val, err := strconv.ParseFloat(strings.TrimRight(segFields[len(segFields)-1], ","), 64)
		if err != nil || val <= 0 || val > 200 {
			continue
		}
		cat := esxiSensorClass(name)
		if cat >= 0 && val > result[cat] {
			result[cat] = val
		}
	}
	return result
}

// esxiSensorClass 按 IPMI 传感器名称归类：0=CPU 1=GPU 2=主板 3=硬盘 -1=忽略。
func esxiSensorClass(name string) int {
	switch {
	case strings.Contains(name, "gpu"):
		return 1
	case strings.Contains(name, "hdd") || strings.Contains(name, "disk") || strings.Contains(name, "drive") ||
		strings.Contains(name, "sata") || strings.Contains(name, "sas") || strings.Contains(name, "nvme") ||
		strings.Contains(name, "ssd"):
		return 3
	case strings.Contains(name, "cpu") || strings.Contains(name, "proc") || strings.Contains(name, "core") ||
		strings.Contains(name, "dimm") || strings.Contains(name, "memory temp"):
		return 0
	case strings.Contains(name, "board") || strings.Contains(name, "system") || strings.Contains(name, "ambient") ||
		strings.Contains(name, "chassis") || strings.Contains(name, "inlet") || strings.Contains(name, "mainboard") ||
		strings.Contains(name, "motherboard") || strings.Contains(name, "chipset"):
		return 2
	}
	return -1
}

// esxiLogPath 返回 ESXi 上可写的日志文件路径（/var/log 可持久化）。
func esxiLogPath() string {
	p := "/var/log/x-watch-agent.log"
	if dir := filepath.Dir(p); dir != "" {
		if _, err := os.Stat(dir); err != nil {
			return "/tmp/x-watch-agent.log"
		}
	}
	return p
}
