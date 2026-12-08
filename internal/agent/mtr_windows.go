//go:build windows

// Windows MTR：内置 Go ICMP MTR（基于 icmp.dll 的 IcmpSendEcho + TTL 递减探测，
// 输出与 `mtr -n -c 100 -r` 一致的报告格式，无需管理员权限、不依赖外部工具）；
// 内置 MTR 不适用时（如 IPv6 目标）降级系统 pathping。
package agent

import (
	"encoding/binary"
	"fmt"
	"math"
	"net"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// HasMTR 检测本节点是否具备路径采集能力。
func HasMTR() bool {
	return true // Windows 已内置 Go ICMP MTR（icmp.dll），无需外部工具
}

// RunMTR 执行 MTR，返回 mtr 报告格式文本（内置 ICMP MTR，等效 mtr -n -c 100 -r）。
func RunMTR(target, family string) (string, error) {
	out, err := runGoMTR(target, family)
	if err == nil {
		return out, nil
	}
	// 降级 pathping（如目标为 IPv6 等内置 MTR 不支持的场景）
	return runPathping(target, family)
}

func runPathping(target, family string) (string, error) {
	// pathping 降级路径（仅 Windows 且内置 MTR 不适用时）：-q 每跳查询次数 -p 间隔(ms)
	args := []string{"-q", "10", "-p", "100", "-n"}
	if flag := mtrFamilyFlag(target, family); flag != "" {
		args = append(args, flag) // IPv4/IPv6 显式指定协议族
	}
	cmd := exec.Command("pathping", append(args, target)...)
	done := make(chan struct{})
	var out string
	go func() {
		o, _ := cmd.CombinedOutput()
		out = decodeOutput(o)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(120 * time.Second):
		_ = cmd.Process.Kill()
		return "", fmt.Errorf("pathping 超时")
	}
	text := strings.TrimSpace(string(out))
	if text == "" {
		return "", fmt.Errorf("pathping 无输出")
	}
	// 截取统计表部分，避免过长
	lines := strings.Split(text, "\n")
	if len(lines) > 30 {
		lines = lines[len(lines)-30:]
	}
	return "(pathping 降级)\n" + strings.Join(lines, "\n"), nil
}

var (
	procIcmpCreateFile  = windows.NewLazySystemDLL("icmp.dll").NewProc("IcmpCreateFile")
	procIcmpCloseHandle = windows.NewLazySystemDLL("icmp.dll").NewProc("IcmpCloseHandle")
	procIcmpSendEcho    = windows.NewLazySystemDLL("icmp.dll").NewProc("IcmpSendEcho")
)

// ICMP 回复状态码（iphlpapi IP_STATUS_*)
const (
	icmpStatusSuccess              = 0
	icmpStatusTTLExpiredTransit    = 11013 // IP_TTL_EXPIRED_TRANSIT
	icmpStatusTTLExpiredReassembly = 11014 // IP_TTL_EXPIRED_REASSEMBLY
)

// ipOptionInformation 对应 Windows IP_OPTION_INFORMATION（x64 下 16 字节）。
type ipOptionInformation struct {
	TTL         uint8
	TOS         uint8
	Flags       uint8
	OptionsSize uint8
	_           [4]byte
	OptionsData uintptr
}

// icmpEchoReply 对应 Windows ICMP_ECHO_REPLY（x64 下 40 字节）。
type icmpEchoReply struct {
	Address       [4]byte
	Status        uint32
	RoundTripTime uint32
	DataSize      uint16
	Reserved      uint16
	Data          uintptr
	Options       ipOptionInformation
}

// hopStat 单跳统计。
type hopStat struct {
	sent int
	rtts []float64
	ip   string
}

func (h *hopStat) reply(ip [4]byte, rtt float64) {
	h.rtts = append(h.rtts, rtt)
	if h.ip == "" {
		h.ip = ipv4String(ip)
	}
}

func ipv4String(b [4]byte) string {
	return fmt.Sprintf("%d.%d.%d.%d", b[0], b[1], b[2], b[3])
}

// runGoMTR 执行内置 MTR（等效 mtr -n -c 100 -r）：两阶段——
// 阶段一串行扫描 TTL 1..30 发现路径长度；阶段二对路径内各跳并行补充探测至总包数 100
// （每跳独立 Icmp 句柄）。静默跳单次探测存在 ~500ms 平台耗时，并行化将整体时长控制在 ~10s。
func runGoMTR(target, family string) (string, error) {
	if mtrFamilyFlag(target, family) == "-6" {
		return "", fmt.Errorf("内置 MTR 仅支持 IPv4，目标为 IPv6")
	}
	addr, err := net.ResolveIPAddr("ip4", target)
	if err != nil {
		return "", fmt.Errorf("目标解析失败（内置 MTR 仅支持 IPv4）: %v", err)
	}
	if addr.IP.To4() == nil {
		return "", fmt.Errorf("内置 MTR 仅支持 IPv4 目标")
	}
	// IPAddr 需以内存字节按网络序存放：x86/x64 为小端，故用 LittleEndian 解释 4 字节
	dst := binary.LittleEndian.Uint32(addr.IP.To4())

	const (
		maxHops      = 30
		totalProbes  = 100 // 对应 mtr -c 100
		interval     = 20 * time.Millisecond
		probeTimeout = 300 // ms；静默跳超时兜底
	)

	handle, _, _ := procIcmpCreateFile.Call()
	if handle == 0 {
		return "", fmt.Errorf("IcmpCreateFile 失败")
	}
	defer procIcmpCloseHandle.Call(handle)

	// —— 阶段一：串行扫描发现路径长度 ——
	hops := map[int]*hopStat{}
	pathLen := 0
	start := time.Now()
	for ttl := 1; ttl <= maxHops && time.Since(start) < 30*time.Second; ttl++ {
		st := &hopStat{}
		hops[ttl] = st
		st.sent++
		status, rtt, src, replied := icmpSendEcho(handle, dst, uint8(ttl), probeTimeout)
		if replied {
			if status == icmpStatusSuccess {
				st.reply(src, float64(rtt))
				pathLen = ttl // 目标响应，路径到此为止
				break
			}
			if status == icmpStatusTTLExpiredTransit || status == icmpStatusTTLExpiredReassembly {
				st.reply(src, float64(rtt))
			}
		}
		time.Sleep(interval)
	}
	if pathLen == 0 {
		// 30 跳无一响应：ICMP 大概率被安全策略过滤，退化为系统 ping 单跳报告
		if rep, err := pingFallbackReport(target); err == nil {
			return rep, nil
		}
		return "", fmt.Errorf("MTR 探测无结果（ICMP 全部无响应）")
	}

	// —— 阶段二：各跳并行补充探测至总包数 100 ——
	used := 0
	for ttl := 1; ttl <= pathLen; ttl++ {
		used += hops[ttl].sent
	}
	remain := totalProbes - used
	if remain < 0 {
		remain = 0
	}
	perHop := (remain + pathLen - 1) / pathLen
	var wg sync.WaitGroup
	for ttl := 1; ttl <= pathLen; ttl++ {
		wg.Add(1)
		go func(ttl int, st *hopStat) {
			defer wg.Done()
			h, _, _ := procIcmpCreateFile.Call()
			if h == 0 {
				return
			}
			defer procIcmpCloseHandle.Call(h)
			for i := 0; i < perHop; i++ {
				st.sent++
				status, rtt, src, replied := icmpSendEcho(h, dst, uint8(ttl), probeTimeout)
				if replied {
					if status == icmpStatusSuccess || status == icmpStatusTTLExpiredTransit || status == icmpStatusTTLExpiredReassembly {
						st.reply(src, float64(rtt))
					}
				}
				time.Sleep(interval)
			}
		}(ttl, hops[ttl])
	}
	wg.Wait()

	host, _ := os.Hostname()
	if host == "" {
		host = "x-watch-agent"
	}
	var b strings.Builder
	b.WriteString("Start: " + time.Now().Format("2006-01-02 15:04:05") + "\n")
	b.WriteString(fmt.Sprintf("HOST: %-38s Loss%%   Snt   Last   Avg  Best  Wrst StDev\n", host))
	for ttl := 1; ttl <= pathLen; ttl++ {
		st := hops[ttl]
		if st == nil {
			st = &hopStat{}
		}
		hostCol := st.ip
		if hostCol == "" {
			hostCol = "???"
		}
		lossPct := 100.0
		if st.sent > 0 {
			lossPct = float64(st.sent-len(st.rtts)) / float64(st.sent) * 100
		}
		last, avg, best, worst, sd := rttStats(st.rtts)
		b.WriteString(fmt.Sprintf("%2d.|-- %-38s %5.1f%% %5d %6.1f %6.1f %6.1f %6.1f %6.1f\n",
			ttl, hostCol, lossPct, st.sent, last, avg, best, worst, sd))
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

var (
	pingReplyRe = regexp.MustCompile(`(?i)(?:time|时间)\s*[=<]\s*(\d+)\s*ms`)
	pingLossRe  = regexp.MustCompile(`\((\d+)%\s*`)
)

// pingFallbackReport 内置 MTR 全部无响应时（ICMP 被安全策略过滤等），
// 用系统 ping 采集目标统计并生成单跳 mtr 报告。
func pingFallbackReport(target string) (string, error) {
	host, _ := os.Hostname()
	if host == "" {
		host = "x-watch-agent"
	}
	// 目标解析为 IP（失败则直接用原字符串）
	ipCol := target
	if addr, err := net.ResolveIPAddr("ip4", target); err == nil && addr.IP.To4() != nil {
		ipCol = addr.IP.String()
	}

	const sent = 20
	out, err := exec.Command("ping", "-n", strconv.Itoa(sent), "-w", "1000", target).CombinedOutput()
	if err != nil && len(out) == 0 {
		return "", fmt.Errorf("系统 ping 执行失败: %v", err)
	}
	text := decodeOutput(out)

	var rtts []float64
	for _, m := range pingReplyRe.FindAllStringSubmatch(text, -1) {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil {
			rtts = append(rtts, v)
		}
	}
	lossPct := 0.0
	if m := pingLossRe.FindStringSubmatch(text); m != nil {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil {
			lossPct = v
		}
	} else {
		lossPct = float64(sent-len(rtts)) / float64(sent) * 100
	}
	last, avg, best, worst, sd := rttStats(rtts)

	var b strings.Builder
	b.WriteString("Start: " + time.Now().Format("2006-01-02 15:04:05") + "\n")
	b.WriteString(fmt.Sprintf("HOST: %-38s Loss%%   Snt   Last   Avg  Best  Wrst StDev\n", host))
	b.WriteString(fmt.Sprintf(" 1.|-- %-38s %5.1f%% %5d %6.1f %6.1f %6.1f %6.1f %6.1f\n",
		ipCol, lossPct, sent, last, avg, best, worst, sd))
	return strings.TrimRight(b.String(), "\n"), nil
}

// icmpSendEcho 发送单个指定 TTL 的 ICMP 回显请求。
func icmpSendEcho(handle uintptr, dst uint32, ttl uint8, timeoutMs int) (status uint32, rttMs uint32, src [4]byte, replied bool) {
	req := [32]byte{} // 回显数据（与系统 ping 一致的 32 字节负载）
	opts := ipOptionInformation{TTL: ttl}
	reply := make([]byte, unsafe.Sizeof(icmpEchoReply{})+512)
	n, _, _ := procIcmpSendEcho.Call(
		handle,
		uintptr(dst),
		uintptr(unsafe.Pointer(&req[0])),
		uintptr(len(req)),
		uintptr(unsafe.Pointer(&opts)),
		uintptr(unsafe.Pointer(&reply[0])),
		uintptr(len(reply)),
		uintptr(timeoutMs),
	)
	if n == 0 {
		return 0, 0, src, false // 无回复（超时）
	}
	r := (*icmpEchoReply)(unsafe.Pointer(&reply[0]))
	return r.Status, r.RoundTripTime, r.Address, true
}

// rttStats 计算 Last/Avg/Best/Wrst/StDev（无样本时全为 0，与 mtr 输出一致）。
func rttStats(rtts []float64) (last, avg, best, worst, sd float64) {
	if len(rtts) == 0 {
		return 0, 0, 0, 0, 0
	}
	last = rtts[len(rtts)-1]
	sum := 0.0
	best, worst = math.MaxFloat64, -math.MaxFloat64
	for _, v := range rtts {
		sum += v
		if v < best {
			best = v
		}
		if v > worst {
			worst = v
		}
	}
	avg = sum / float64(len(rtts))
	if best > worst { // 理论上不会发生，防御 NaN
		best, worst = 0, 0
	}
	variance := 0.0
	for _, v := range rtts {
		variance += (v - avg) * (v - avg)
	}
	variance /= float64(len(rtts))
	sd = math.Sqrt(variance)
	// 修复浮点噪声
	if best == math.MaxFloat64 {
		best = 0
	}
	if worst == -math.MaxFloat64 {
		worst = 0
	}
	return last, avg, best, worst, sd
}
