// Package agent 监控节点探测实现（ping/tcp/http/dns，含关键字与 SSL 证书检测）。
package agent

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"x-watch/internal/common"
)

// probeOut 单次探测输出。
type probeOut struct {
	ok         bool
	loss       float64
	avgMs      float64
	detail     string
	extra      string
	sslDays    int
	resolvedIP string // 本次探测该节点实际连接 / 解析到的目标 IP（CDN 下各节点不同）
	pingCount  int    // 本次 ping 实际使用的快连包数（仅 ping 任务）
}

// Probe 执行一次拨测。
func Probe(ta common.TaskAssignment) probeOut {
	target := ta.ResolvedTarget
	if target == "" {
		target = ta.Target
	}
	family := common.NormalizeIPVersion(ta.IPVersion)
	switch ta.Type {
	case "ping":
		return probePingFamily(target, ta.LossThreshold, ta.PingCount, family)
	case "tcp":
		return probeTCPFamily(target, ta.Port, family)
	case "http":
		return probeHTTPFamily(target, ta.Port, ta.Path, ta.ExpectKeyword, ta.SSLWarnDays, family)
	case "dns":
		return probeDNSFamily(target, ta.DNSServer, family)
	default:
		return probeOut{ok: false, loss: 100, detail: "未知任务类型: " + ta.Type}
	}
}

// ---------- 地址族工具 ----------

// ipFamilyFlag 返回 ping / mtr 的协议族参数；自动模式由调用方按目标字面量补 -6。
func ipFamilyFlag(family string) string {
	switch common.NormalizeIPVersion(family) {
	case common.IPVersionIPv4:
		return "-4"
	case common.IPVersionIPv6:
		return "-6"
	default:
		return ""
	}
}

// dialNetwork 返回 net.Dial 使用的网络名，强制域名只解析 A / AAAA。
func dialNetwork(family string) string {
	switch common.NormalizeIPVersion(family) {
	case common.IPVersionIPv4:
		return "tcp4"
	case common.IPVersionIPv6:
		return "tcp6"
	default:
		return "tcp"
	}
}

// lookupNetwork 返回 net.Resolver 使用的地址族名（ip4 / ip6 / ip）。
func lookupNetwork(family string) string {
	switch common.NormalizeIPVersion(family) {
	case common.IPVersionIPv4:
		return "ip4"
	case common.IPVersionIPv6:
		return "ip6"
	default:
		return "ip"
	}
}

func matchIPFamily(ip net.IP, family string) bool {
	if ip == nil {
		return false
	}
	switch common.NormalizeIPVersion(family) {
	case common.IPVersionIPv4:
		return ip.To4() != nil
	case common.IPVersionIPv6:
		return ip.To4() == nil
	default:
		return true
	}
}

// mtrFamilyFlag 返回 mtr / pathping 的协议族参数；自动模式下 IPv6 字面量仍走 -6。
func mtrFamilyFlag(target, family string) string {
	flag := ipFamilyFlag(family)
	if flag == "" && isIPv6Literal(target) {
		flag = "-6"
	}
	return flag
}

// ---------- ping ----------

var (
	// iputils: "10 packets transmitted, 10 received, 0% packet loss"
	// busybox (Alpine): "10 packets transmitted, 10 packets received, 0% packet loss"
	linuxLossRe = regexp.MustCompile(`([\d.]+)%\s*(?:packet\s*)?loss|(?:\d+\s+packets?\s+transmitted,\s*\d+\s+(?:packets?\s+)?received,\s*)([\d.]+)%`)
	linuxRTTRe  = regexp.MustCompile(`= [\d.]+/([\d.]+)/`)
	winLossRe   = regexp.MustCompile(`\((\d+)% `) // "(0% loss)" / "(0% 丢失)"
	winAvgRe    = regexp.MustCompile(`(?:Average|平均)\s*=\s*(\d+)ms`)
	genLossRe   = regexp.MustCompile(`(\d+)%`)
	// ping 失败特征（busybox / iputils）：出现这些说明未真正发包成功，不能当作 0% 丢包
	pingFailRe = regexp.MustCompile(`(?i)unknown host|bad address|network is unreachable|host unreachable|destination.*unreachable|ping: .*error|name or service not known|permission denied|operation not permitted|socket.*error|invalid option|unrecognized option|usage:`)
)

// probePing 快连探测：统计丢包率，丢包率 ≥ 阈值即判定故障（阈值 0 = 仅全丢包才判故障）。
// count 为快连包数（主控全局设置下发），缺省或非法时回退默认 10。
func probePing(target string, lossTh, count int) probeOut {
	return probePingFamily(target, lossTh, count, common.IPVersionAuto)
}

func probePingFamily(target string, lossTh, count int, family string) probeOut {
	if count < 1 || count > 100 {
		count = 10
	}
	countStr := strconv.Itoa(count)
	famFlag := ipFamilyFlag(family)
	if famFlag == "" && isIPv6Literal(target) {
		famFlag = "-6" // 自动模式下 IPv6 字面量仍显式指定协议族
	}
	resolved := cachedLookupIPsFor(target, family) // 域名目标按本节点解析结果上报（12 小时刷新一次）
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		// Windows ping 逐包等待回包，-w 300 控制单包超时；目标存活时整体 <1s，全丢时按包数线性增加
		args := []string{"-n", countStr, "-w", "300"}
		if famFlag != "" {
			args = append([]string{famFlag}, args...) // 显式地址族 / IPv6 目标指定协议族
		}
		cmd = exec.Command("ping", append(args, target)...)
	}
	// Linux: 先用快速参数（-i 0.2 -W 1），Alpine/busybox 不支持时自动降级到最通用参数。
	var text string
	if runtime.GOOS == "windows" {
		out, err := cmd.CombinedOutput()
		text = decodeOutput(out)
		if err != nil && strings.TrimSpace(text) == "" {
			return probeOut{ok: false, loss: 100, detail: "ping 执行失败: " + err.Error(), resolvedIP: resolved, pingCount: count}
		}
	} else {
		text = runLinuxPing(target, countStr, famFlag)
		if text == "" {
			return probeOut{ok: false, loss: 100, detail: "ping 执行失败（无输出）", resolvedIP: resolved, pingCount: count}
		}
	}

	loss, avg := parsePingOutput(text, runtime.GOOS == "windows")
	// 输出里出现明确失败特征，或没有任何可识别的丢包统计 → 判故障，避免误报为 0% 正常。
	if runtime.GOOS != "windows" && !pingHasStats(text) {
		return probeOut{ok: false, loss: 100, detail: "ping 无有效统计（目标不可达或命令不兼容）\n" + strings.TrimSpace(lastLines(text, 2)), resolvedIP: resolved, pingCount: count}
	}
	// 丢包率阈值判定：达到阈值即判故障（进入连续失败计数 → 事件/MTR/告警）
	ok := loss < 100
	if lossTh > 0 {
		ok = loss < float64(lossTh)
	}
	detail := fmt.Sprintf("丢包 %.0f%%（快连%d包）", loss, count)
	if !ok {
		detail += "，超过阈值判定故障"
	}
	if s := strings.TrimSpace(lastLines(text, 1)); s != "" {
		detail += "\n" + s
	}
	return probeOut{ok: ok, loss: loss, avgMs: avg, detail: detail, resolvedIP: resolved, pingCount: count}
}

func parsePingOutput(text string, windows bool) (loss, avg float64) {
	if windows {
		if m := winLossRe.FindStringSubmatch(text); m != nil {
			loss, _ = strconv.ParseFloat(m[1], 64)
		} else if m := genLossRe.FindStringSubmatch(text); m != nil {
			loss, _ = strconv.ParseFloat(m[1], 64)
		}
		if m := winAvgRe.FindStringSubmatch(text); m != nil {
			avg, _ = strconv.ParseFloat(m[1], 64)
		}
		return
	}
	if m := linuxLossRe.FindStringSubmatch(text); m != nil {
		// 捕获组 1：iputils "x% packet loss"；捕获组 2：busybox "x transmitted, y received, z%"
		g := m[1]
		if g == "" {
			g = m[2]
		}
		loss, _ = strconv.ParseFloat(g, 64)
	}
	if m := linuxRTTRe.FindStringSubmatch(text); m != nil {
		avg, _ = strconv.ParseFloat(m[1], 64)
	}
	return
}

// runLinuxPing 依次尝试多组参数，返回第一份含有效统计的输出。
// GNU iputils 支持 -i 小数/-W；Alpine busybox 不支持时会报 invalid option，自动降级到最通用参数。
// 这样正常发行版仍走快速探测，Alpine 走兼容模式，且不会把参数错误误判成 0% 丢包。
func runLinuxPing(target, countStr, familyFlag string) string {
	fam := func(args []string) []string {
		if familyFlag != "" {
			return append([]string{familyFlag}, args...)
		}
		return args
	}
	variants := [][]string{
		fam([]string{"-c", countStr, "-i", "0.2", "-W", "1", "-q", target}),
		fam([]string{"-c", countStr, "-q", target}), // busybox 通用回退
		fam([]string{"-c", countStr, target}),       // 再回退（去掉 -q，部分精简版无静默参数）
	}
	if isOpenWrt() {
		// OpenWrt 默认 busybox ping：-i 只接受整数、-W 为整数秒，-i 0.2 会直接报
		// invalid option。把兼容参数放首位，避免每个拨测周期都先跑一次失败命令；
		// 装了 iputils-ping 的机型仍能由最后一组的快速参数命中。
		variants = [][]string{
			fam([]string{"-c", countStr, "-W", "1", "-q", target}),
			fam([]string{"-c", countStr, "-q", target}),
			fam([]string{"-c", countStr, target}),
			fam([]string{"-c", countStr, "-i", "0.2", "-W", "1", "-q", target}),
		}
	}
	var last string
	for _, args := range variants {
		out, err := exec.Command("ping", args...).CombinedOutput()
		text := decodeOutput(out)
		if strings.TrimSpace(text) == "" {
			continue
		}
		last = text
		// 参数不兼容（invalid option / usage）或输出无统计，继续尝试下一组；
		// 有有效丢包统计（含 100% 全丢）即采纳。
		if linuxLossRe.MatchString(text) && !strings.Contains(strings.ToLower(text), "invalid option") {
			return text
		}
		if err == nil && !pingFailRe.MatchString(text) && linuxLossRe.MatchString(text) {
			return text
		}
	}
	// ESXi：管理网络 ping 不可用时，回退到 VMkernel 专用 vmkping（输出格式与 iputils 一致）。
	if isESXi() {
		for _, args := range [][]string{
			fam([]string{"-c", countStr, target}),
			fam([]string{"-c", countStr, "-I", "vmk0", target}),
		} {
			out, err := exec.Command("vmkping", args...).CombinedOutput()
			text := decodeOutput(out)
			if strings.TrimSpace(text) == "" {
				continue
			}
			last = text
			if pingHasStats(text) && err == nil {
				return text
			}
		}
	}
	return last
}

// pingHasStats 判断 ping 输出是否含有效丢包统计行；用于避免 busybox 报错文本被误判为 0% 丢包。
func pingHasStats(text string) bool {
	if pingFailRe.MatchString(text) {
		return false
	}
	return linuxLossRe.MatchString(text)
}

// ---------- tcp ----------

func probeTCP(target string, port int) probeOut {
	return probeTCPFamily(target, port, common.IPVersionAuto)
}

func probeTCPFamily(target string, port int, family string) probeOut {
	addr := net.JoinHostPort(strings.Trim(target, "[]"), strconv.Itoa(port))
	network := dialNetwork(family)
	var dialed dialedIPs
	var total time.Duration
	success := 0
	tries := 2
	var lastErr string
	for i := 0; i < tries; i++ {
		start := time.Now()
		conn, err := net.DialTimeout(network, addr, 3*time.Second)
		if err == nil {
			dialed.add(conn.RemoteAddr())
			_ = conn.Close()
			total += time.Since(start)
			success++
		} else {
			lastErr = err.Error()
		}
		time.Sleep(200 * time.Millisecond)
	}
	avg := 0.0
	if success > 0 {
		avg = float64(total.Milliseconds()) / float64(success)
	}
	ok := success > 0
	detail := fmt.Sprintf("连通 %d/%d", success, tries)
	if !ok {
		detail = lastErr
	}
	resolved := dialed.text()
	if resolved == "" {
		resolved = cachedLookupIPsFor(target, family)
	}
	return probeOut{ok: ok, avgMs: avg, detail: detail, resolvedIP: resolved}
}

// ---------- 地址工具（IPv4 / IPv6 兼容） ----------

// isIPv6Literal 判断目标是否为 IPv6 字面量（含冒号且不是 域名:端口 形式）。
func isIPv6Literal(s string) bool {
	s = strings.TrimSpace(s)
	if i := strings.Index(s, "%"); i > 0 { // 去掉 zone id，如 fe80::1%eth0
		s = s[:i]
	}
	s = strings.TrimPrefix(strings.TrimSuffix(s, "]"), "[")
	if strings.Contains(s, ":") && net.ParseIP(s) != nil {
		return true
	}
	return false
}

// hostPort 组合 host:port，IPv6 字面量自动加方括号；已带端口时原样返回。
func hostPort(host string, port int) string {
	host = strings.TrimSpace(host)
	if _, _, err := net.SplitHostPort(host); err == nil {
		return host // 已含端口
	}
	h := strings.Trim(host, "[]")
	if port > 0 {
		return net.JoinHostPort(h, strconv.Itoa(port))
	}
	if isIPv6Literal(h) {
		return "[" + h + "]"
	}
	return h
}

// ---------- 实际探测 IP（按节点上报；CDN 场景下各节点解析结果可能不同） ----------

// hostOf 从任务目标（URL / host:port / 裸域名 / IPv6 字面量）中提取主机名。
func hostOf(target string) string {
	s := strings.TrimSpace(target)
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		s = s[:i]
	}
	if i := strings.LastIndex(s, "@"); i >= 0 {
		s = s[i+1:]
	}
	if strings.HasPrefix(s, "[") { // [IPv6]:443
		if i := strings.Index(s, "]"); i > 0 {
			return s[1:i]
		}
	}
	if h, p, err := net.SplitHostPort(s); err == nil {
		if _, e := strconv.Atoi(p); e == nil {
			return h
		}
	}
	return s
}

// joinResolvedIPs 去重、IPv4 优先，输出逗号分隔的 IP 列表。
func joinResolvedIPs(ips []string) string {
	seen := map[string]bool{}
	var v4, v6 []string
	for _, raw := range ips {
		ip := strings.TrimSpace(raw)
		if ip == "" {
			continue
		}
		if parsed := net.ParseIP(ip); parsed != nil {
			ip = parsed.String()
		}
		if seen[ip] {
			continue
		}
		seen[ip] = true
		if strings.Contains(ip, ":") {
			v6 = append(v6, ip)
		} else {
			v4 = append(v4, ip)
		}
	}
	return strings.Join(append(v4, v6...), ", ")
}

// lookupIPs 解析目标主机为 IP 列表；已是 IP 字面量时直接返回自身。
// 仅用于 ping 与连接失败兜底，HTTP / TCP 以实际连接到的远端 IP 为准。
func lookupIPs(target string) string {
	return lookupIPsFor(target, common.IPVersionAuto)
}

func lookupIPsFor(target, family string) string {
	host := hostOf(target)
	if host == "" {
		return ""
	}
	if ip := net.ParseIP(host); ip != nil {
		if matchIPFamily(ip, family) {
			return ip.String()
		}
		return "" // 目标字面量地址族与任务要求不一致
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return ""
	}
	list := make([]string, 0, len(addrs))
	for _, a := range addrs {
		if matchIPFamily(a.IP, family) {
			list = append(list, a.IP.String())
		}
	}
	return joinResolvedIPs(list)
}

// 域名解析结果 12 小时刷新一次：额外的解析动作（ping 域名 / 连接失败兜底）
// 不再跟随每轮拨测反复查 DNS；HTTP / TCP 成功连接仍以每次真实远端 IP 为准，
// DNS 任务本身是解析检测，必须每次解析，不走此缓存。
var resolveCacheTTL = 12 * time.Hour

type resolveCacheEntry struct {
	ips string
	at  time.Time
}

var (
	resolveCacheMu sync.Mutex
	resolveCache   = map[string]resolveCacheEntry{}
)

func cachedLookupIPs(target string) string {
	return cachedLookupIPsFor(target, common.IPVersionAuto)
}

func cachedLookupIPsFor(target, family string) string {
	host := hostOf(target)
	if host == "" {
		return ""
	}
	if ip := net.ParseIP(host); ip != nil {
		if matchIPFamily(ip, family) {
			return ip.String()
		}
		return ""
	}
	family = common.NormalizeIPVersion(family)
	key := host + "|" + family
	resolveCacheMu.Lock()
	if e, ok := resolveCache[key]; ok && time.Since(e.at) < resolveCacheTTL {
		resolveCacheMu.Unlock()
		return e.ips
	}
	resolveCacheMu.Unlock()

	ips := lookupIPsFor(target, family)
	if ips != "" { // 解析失败不缓存，下一轮可立即重试
		resolveCacheMu.Lock()
		resolveCache[key] = resolveCacheEntry{ips: ips, at: time.Now()}
		resolveCacheMu.Unlock()
	}
	return ips
}

// dialedIPs 收集本次拨测实际连接到的远端 IP（HTTP / TCP），保证是该节点视角。
type dialedIPs struct {
	mu   sync.Mutex
	list []string
}

func (d *dialedIPs) add(addr net.Addr) {
	if addr == nil {
		return
	}
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil || host == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, x := range d.list {
		if x == host {
			return
		}
	}
	d.list = append(d.list, host)
}

func (d *dialedIPs) text() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return joinResolvedIPs(append([]string(nil), d.list...))
}

// ---------- http（含关键字匹配与 SSL 证书检测） ----------

func probeHTTP(target string, port int, path, expectKeyword string, sslWarnDays int) probeOut {
	return probeHTTPFamily(target, port, path, expectKeyword, sslWarnDays, common.IPVersionAuto)
}

func probeHTTPFamily(target string, port int, path, expectKeyword string, sslWarnDays int, family string) probeOut {
	host := target
	scheme := "http"
	// 目标可带 http:// / https:// 前缀：剥掉前缀并据此确定协议与端口
	switch {
	case strings.HasPrefix(host, "https://"):
		scheme = "https"
		host = strings.TrimPrefix(host, "https://")
		if port == 0 {
			port = 443
		}
	case strings.HasPrefix(host, "http://"):
		host = strings.TrimPrefix(host, "http://")
		if port == 0 {
			port = 80
		}
	}
	host = strings.TrimSuffix(host, "/")
	if port == 443 || strings.HasSuffix(host, ":443") || strings.HasSuffix(host, "]:443") {
		scheme = "https"
	}
	// 补端口：IPv6 字面量需要方括号（如 [2400:3200::1]:80）
	host = hostPort(host, port)
	if path == "" {
		path = "/"
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	url := fmt.Sprintf("%s://%s%s", scheme, host, path)

	out := probeOut{}
	// 记录本次 HTTP 连接真正连到的远端 IP：CDN 域名在不同节点会解析到不同地址，
	// 不能用主控侧的解析结果代替，必须按「任务 + 节点」上报。
	var dialed dialedIPs
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if common.NormalizeIPVersion(family) != common.IPVersionAuto {
			network = dialNetwork(family) // 域名目标强制只解析 A / AAAA
		}
		d := &net.Dialer{Timeout: 6 * time.Second}
		c, err := d.DialContext(ctx, network, addr)
		if err == nil {
			dialed.add(c.RemoteAddr())
		}
		return c, err
	}
	client := &http.Client{Transport: tr, Timeout: 10 * time.Second}
	start := time.Now()
	resp, err := client.Get(url)
	ms := float64(time.Since(start).Milliseconds())
	out.avgMs = ms
	out.resolvedIP = dialed.text()
	if out.resolvedIP == "" {
		out.resolvedIP = cachedLookupIPsFor(target, family) // 连接失败时退化为节点侧 DNS 解析结果（12 小时刷新）
	}
	if err != nil {
		out.detail = err.Error()
		return out
	}
	defer resp.Body.Close()
	defer tr.CloseIdleConnections()

	// SSL 证书剩余天数
	if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 {
		cert := resp.TLS.PeerCertificates[0]
		days := int(time.Until(cert.NotAfter).Hours() / 24)
		out.sslDays = days
		out.extra = fmt.Sprintf("证书 %s 剩余 %d 天", cert.Subject.CommonName, days)
	}

	// 读取响应体（最多 1MB）做关键字匹配
	body := make([]byte, 0, 4096)
	buf := make([]byte, 32*1024)
	for len(body) < 1024*1024 {
		n, err := resp.Body.Read(buf)
		body = append(body, buf[:n]...)
		if err != nil {
			break
		}
	}
	bodyText := string(body)

	statusOK := resp.StatusCode >= 200 && resp.StatusCode < 400
	out.ok = statusOK
	out.detail = fmt.Sprintf("HTTP %d", resp.StatusCode)

	if statusOK && strings.TrimSpace(expectKeyword) != "" {
		if strings.Contains(bodyText, expectKeyword) {
			out.detail += " · 关键字命中"
		} else {
			out.ok = false
			out.detail += fmt.Sprintf(" · 关键字「%s」未命中", expectKeyword)
		}
	}
	if resp.TLS != nil && out.sslDays > 0 && sslWarnDays > 0 && out.sslDays <= sslWarnDays {
		out.detail += fmt.Sprintf(" · ⚠证书仅剩 %d 天", out.sslDays)
	}
	return out
}

// ---------- dns 解析检测 ----------

func probeDNS(domain, dnsServer string) probeOut {
	return probeDNSFamily(domain, dnsServer, common.IPVersionAuto)
}

func probeDNSFamily(domain, dnsServer, family string) probeOut {
	out := probeOut{loss: 0}
	network := lookupNetwork(family)
	resolver := net.DefaultResolver
	if s := strings.TrimSpace(dnsServer); s != "" {
		server := hostPort(s, 53) // 域名/IPv4/IPv6 服务器统一补 53 端口（v6 自动加方括号）
		resolver = &net.Resolver{
			PreferGo: true,
			Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
				d := net.Dialer{Timeout: 3 * time.Second}
				return d.Dial(network, server)
			},
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	all, err := resolver.LookupIPAddr(ctx, domain)
	addrs := make([]net.IPAddr, 0, len(all))
	for _, a := range all {
		if matchIPFamily(a.IP, family) {
			addrs = append(addrs, a)
		}
	}
	ms := float64(time.Since(start).Milliseconds())
	out.avgMs = ms
	if err != nil {
		out.ok = false
		out.loss = 100
		out.detail = "解析失败: " + err.Error()
		return out
	}
	label := "记录"
	if network == "ip4" {
		label = "A 记录"
	} else if network == "ip6" {
		label = "AAAA 记录"
	}
	if len(addrs) == 0 {
		out.ok = false
		out.loss = 100
		out.detail = "未返回" + label
		return out
	}
	out.ok = true
	out.detail = fmt.Sprintf("解析 %d 条%s", len(addrs), label)
	values := make([]string, 0, len(addrs))
	for _, a := range addrs {
		values = append(values, a.IP.String())
	}
	out.extra = "解析结果: " + strings.Join(values, ", ")
	out.resolvedIP = joinResolvedIPs(values) // DNS 任务直接上报本节点实际解析结果
	return out
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
