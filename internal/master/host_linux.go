//go:build linux

package master

// Linux 主控本机资源采集：全部读 /proc 与 syscall.Statfs，纯标准库、无外部命令。

import (
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func hostReadTrim(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func hostOS() (string, string) {
	name := "Linux"
	if b, err := os.ReadFile("/etc/os-release"); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(line, "PRETTY_NAME=") {
				name = strings.Trim(strings.TrimPrefix(line, "PRETTY_NAME="), `"`)
				break
			}
		}
	}
	return name, hostReadTrim("/proc/sys/kernel/osrelease")
}

func hostCPUModel() string {
	b, _ := os.ReadFile("/proc/cpuinfo")
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "model name") || strings.HasPrefix(line, "Hardware") {
			if i := strings.Index(line, ":"); i > 0 {
				return strings.TrimSpace(line[i+1:])
			}
		}
	}
	return runtime.GOARCH
}

func hostMemory() (uint64, uint64) {
	var total, avail, free, buffers, cached uint64
	b, _ := os.ReadFile("/proc/meminfo")
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		v, _ := strconv.ParseUint(f[1], 10, 64)
		v *= 1024
		switch f[0] {
		case "MemTotal:":
			total = v
		case "MemAvailable:":
			avail = v
		case "MemFree:":
			free = v
		case "Buffers:":
			buffers = v
		case "Cached:":
			cached = v
		}
	}
	if avail == 0 {
		avail = free + buffers + cached
	}
	if total > avail {
		return total, total - avail
	}
	return total, 0
}

func hostDisk() (uint64, uint64) {
	var st syscall.Statfs_t
	if err := syscall.Statfs("/", &st); err != nil {
		return 0, 0
	}
	bs := uint64(st.Bsize)
	total := st.Blocks * bs
	free := st.Bavail * bs
	if total > free {
		return total, total - free
	}
	return total, 0
}

type hostCPUStat struct{ total, idle uint64 }

func hostReadCPUStat() hostCPUStat {
	b, _ := os.ReadFile("/proc/stat")
	for _, line := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 5 {
			return hostCPUStat{}
		}
		var vals []uint64
		for _, x := range f[1:] {
			v, _ := strconv.ParseUint(x, 10, 64)
			vals = append(vals, v)
		}
		var total uint64
		for _, v := range vals {
			total += v
		}
		idle := vals[3]
		if len(vals) > 4 {
			idle += vals[4] // iowait 计入空闲
		}
		return hostCPUStat{total, idle}
	}
	return hostCPUStat{}
}

func hostCPUPercent(d time.Duration) float64 {
	a := hostReadCPUStat()
	time.Sleep(d)
	b := hostReadCPUStat()
	if b.total <= a.total {
		return 0
	}
	dt, di := b.total-a.total, b.idle-a.idle
	if dt == 0 {
		return 0
	}
	return float64(dt-di) / float64(dt) * 100
}

func hostLoad() string {
	f := strings.Fields(hostReadTrim("/proc/loadavg"))
	if len(f) >= 3 {
		return f[0] + " / " + f[1] + " / " + f[2]
	}
	return ""
}

func hostUptimeSec() uint64 {
	f := strings.Fields(hostReadTrim("/proc/uptime"))
	if len(f) > 0 {
		if v, err := strconv.ParseFloat(f[0], 64); err == nil {
			return uint64(v)
		}
	}
	return 0
}

// isVirtualNetIf 判断 Linux 接口是否虚拟适配器（容器/网桥/隧道/虚拟设备），汇总时剔除。
func isVirtualNetIf(name string) bool {
	prefixes := []string{
		"docker", "veth", "br-", "virbr", "vnet", "tun", "tap", "dummy",
		"sit", "gre", "gretap", "ip6tnl", "ip6gre", "wg", "vxlan", "geneve",
		"cni", "flannel", "cali", "macvlan", "ipvl", "ifb", "teql", "nlmon",
		"vcan", "near", "wwan", "rmnet", "rndis", "usb", "ppp",
	}
	for _, p := range prefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// hostNetBytes 汇总全部非回环网卡的累计收发字节（/proc/net/dev），
// 并返回可读到标称速率的网卡速率合计（bit/s，/sys/class/net/<iface>/speed，单位 Mbps）。
func hostNetBytes() (uint64, uint64, uint64) {
	b, err := os.ReadFile("/proc/net/dev")
	if err != nil {
		return 0, 0, 0
	}
	var rx, tx uint64
	var ifaces []string
	for i, line := range strings.Split(string(b), "\n") {
		if i < 2 { // 前两行为表头
			continue
		}
		pos := strings.IndexByte(line, ':')
		if pos < 0 {
			continue
		}
		name := strings.TrimSpace(line[:pos])
		if name == "" || name == "lo" || strings.HasPrefix(name, "lo:") || isVirtualNetIf(name) {
			continue
		}
		f := strings.Fields(line[pos+1:])
		if len(f) < 16 {
			continue
		}
		r, _ := strconv.ParseUint(f[0], 10, 64) // receive bytes
		t, _ := strconv.ParseUint(f[8], 10, 64) // transmit bytes
		rx += r
		tx += t
		ifaces = append(ifaces, name)
	}
	var linkBps uint64
	for _, name := range ifaces {
		// 虚拟网卡常无 speed 文件，此时不计入标称速率（前端曲线仍按峰值归一化）。
		v, err := strconv.ParseUint(hostReadTrim("/sys/class/net/"+name+"/speed"), 10, 64)
		if err == nil && v > 0 && v < 1_000_000 {
			linkBps += v * 1_000_000
		}
	}
	return rx, tx, linkBps
}
