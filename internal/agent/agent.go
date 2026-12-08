// Package agent 监控节点主循环：注册、心跳、拉取任务、执行探测与 MTR、上报。
package agent

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"x-watch/internal/common"
	"x-watch/internal/timesync"
)

// Config Agent 配置。
type Config struct {
	MasterURL   string // 如 http://1.2.3.4:18080
	Token       string
	UseWS       bool // 是否启用 WebSocket 主通道（默认开启，命令行 -ws=false 关闭）
	Name        string
	AdvertiseIP string
	IDFile      string
	ConfigPath  string // x-watch-agent.yaml 路径；升级/手动重启时保留
	PollSec     int
}

// Agent 运行时。
type Agent struct {
	cfg    Config
	id     string
	fresh  bool // 本次启动是否新生成了 id（全新安装）
	client *http.Client
	hasMTR bool

	pubMu    sync.Mutex
	pubIP    string    // 缓存的公网出口 IP
	pubNext  time.Time // 下次刷新时间
	pubIP6   string    // 缓存的 IPv6 公网出口
	pubNext6 time.Time // IPv6 出口下次刷新时间

	mu      sync.Mutex
	workers map[string]*worker // taskID -> worker

	idMu   sync.RWMutex // 保护 id / prevID：重置 ID 指令在 commandLoop 协程执行，与心跳协程并发
	prevID string       // 刚重置 ID 时携带的旧 ID，主控迁移成功（心跳 200）后清空

	resultCh chan common.ProbeResult
	mtrCh    chan common.MTRResult
	cmdCh    chan common.Command
	stopCh   chan struct{}

	tsMu     sync.Mutex
	tsReport *common.TimeSyncReport // 待随心跳上报的校时回执

	clockMu     sync.RWMutex
	clockOffset time.Duration // 本机相对主控的时间偏移；只用于心跳凭证与 ClientTS，不改系统时间

	// pending 缓冲：worker 产出先入这里，主控确认回执后才清空。
	// WS 断线切回 HTTP 时，未确认的结果随下一次心跳补发，避免丢数据。
	pendingMu      sync.Mutex
	pendingResults []common.ProbeResult
	pendingMTRs    []common.MTRResult

	// WebSocket 主通道（nil 表示未启用）。
	ws *wsState

	// 指令去重：WS 实时推送与心跳回执可能携带同一条指令。
	cmdSeenMu sync.Mutex
	cmdSeen   map[string]bool
}

// 内网节点公网出口的检测周期：成功获取后每 1 小时复查一次；仅在从未
// 拿到出口（首次查询失败）时才用短间隔重试，其余情况一律 1 小时一次。
// 抽成包级变量便于回归测试覆盖。
var (
	publicIPRefresh   = time.Hour
	publicIPRetry     = 5 * time.Minute
	privateAddrFn     = hasPrivateAddr
	fetchPublicIPFn   = fetchPublicIP
	fetchPublicIPv6Fn = fetchPublicIPv6
)

// nextPublicCheck 计算下一次公网出口检测时间：成功或已有缓存值时按 1 小时
// 周期；首次获取失败（尚无缓存）时短重试，避免节点上线后长时间没有出口。
func nextPublicCheck(now time.Time, success, hasCache bool) time.Time {
	if !success && !hasCache {
		return now.Add(publicIPRetry)
	}
	return now.Add(publicIPRefresh)
}

// publicIP 返回缓存的公网出口 IP，过期则后台异步刷新（不阻塞心跳）。
// 仅当本机持有私网地址（处于 NAT 之后）时才检测公网出口；网卡全是公网
// 地址的节点（如部分云主机）无需检测，也就不会访问外部 IP 查询服务。
// 检测成功后每 1 小时复查一次 NAT 出口是否变化，期间心跳直接复用缓存；
// 首次失败 5 分钟重试，已有缓存时失败同样按 1 小时重试并保留旧值。
func (a *Agent) publicIP() string {
	a.pubMu.Lock()
	defer a.pubMu.Unlock()
	if time.Now().After(a.pubNext) {
		a.pubNext = time.Now().Add(publicIPRefresh) // 防重复触发：默认 1 小时后才再检测
		if !privateAddrFn() {
			return a.pubIP // 无私网地址不查外网，仅 1 小时后复查网卡状态
		}
		go func() {
			ip := fetchPublicIPFn()
			a.pubMu.Lock()
			hasCache := a.pubIP != ""
			if ip != "" {
				a.pubIP = ip
			}
			a.pubNext = nextPublicCheck(time.Now(), ip != "", hasCache)
			a.pubMu.Unlock()
		}()
	}
	return a.pubIP
}

// hasPrivateAddr 判断本机网卡是否持有私网 IPv4 地址（RFC1918 / CGNAT）。
// 私网地址意味着节点处于 NAT 之后，才有检测公网出口的必要；无法枚举
// 网卡时保守返回 true（保持原有行为）。
func hasPrivateAddr() bool {
	ifaces, err := net.Interfaces()
	if err != nil {
		return true
	}
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagLoopback != 0 || ifc.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, ad := range addrs {
			var ip net.IP
			switch v := ad.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip4 := ip.To4(); ip4 != nil && isPrivateIPv4(ip4) {
				return true
			}
		}
	}
	return false
}

// isPrivateIPv4 判断 IPv4 是否为私网地址（RFC1918 或 CGNAT 100.64.0.0/10）。
func isPrivateIPv4(ip net.IP) bool {
	if ip.IsPrivate() {
		return true
	}
	return ip[0] == 100 && ip[1] >= 64 && ip[1] <= 127
}

// localIP 返回本机真实网卡 IP：通过向公共地址（不实际发包）建立 UDP
// 连接，取内核选中的出口接口地址——即实际发出流量接口的真实 IP
// （NAT 后为私网地址，云主机公网网卡则为公网地址）。失败返回空串。
func localIP() string {
	// 先从 IPv4 出口取地址；IPv6-only 节点再尝试 IPv6 出口。
	for _, target := range []string{"223.5.5.5:80", "[2400:3200::1]:80"} {
		c, err := net.DialTimeout("udp", target, 2*time.Second)
		if err != nil {
			continue
		}
		if addr, ok := c.LocalAddr().(*net.UDPAddr); ok && addr.IP != nil {
			_ = c.Close()
			return addr.IP.String()
		}
		_ = c.Close()
	}
	return ""
}

// localIPv6 返回本机出口 IPv6 地址（无 IPv6 出口时返回空串）。
// 出口为链路本地地址时不采用（无法跨网段互拨）。
func localIPv6() string {
	c, err := net.DialTimeout("udp6", "[2400:3200::1]:80", 2*time.Second)
	if err != nil {
		return ""
	}
	defer c.Close()
	addr, ok := c.LocalAddr().(*net.UDPAddr)
	if !ok || addr.IP == nil {
		return ""
	}
	ip := addr.IP
	if ip.To4() != nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return ""
	}
	return ip.String()
}

// isGlobalIPv6 判断是否为可全球路由的 IPv6（非 ULA / 链路本地 / 环回）。
func isGlobalIPv6(s string) bool {
	ip := net.ParseIP(s)
	if ip == nil || ip.To4() != nil {
		return false
	}
	return !(ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsPrivate())
}

// publicIPv6 返回本机 IPv6 公网出口：
// 本机已是全球地址时就是自身；ULA/私网地址（NAT66）才去外部查询，
// 成功后每 1 小时复查一次，首次失败 5 分钟重试，其余情况同样 1 小时。
func (a *Agent) publicIPv6(local string) string {
	if local == "" {
		return ""
	}
	if isGlobalIPv6(local) {
		return local
	}
	a.pubMu.Lock()
	defer a.pubMu.Unlock()
	if time.Now().After(a.pubNext6) {
		a.pubNext6 = time.Now().Add(publicIPRefresh) // 防重复触发
		go func() {
			ip := fetchPublicIPv6Fn()
			a.pubMu.Lock()
			hasCache := a.pubIP6 != ""
			if ip != "" {
				a.pubIP6 = ip
			}
			a.pubNext6 = nextPublicCheck(time.Now(), ip != "", hasCache)
			a.pubMu.Unlock()
		}()
	}
	return a.pubIP6
}

// fetchPublicIPv6 通过 IPv6-only 服务查询本机 IPv6 公网出口。
func fetchPublicIPv6() string {
	services := []string{
		"https://api6.ipify.org",
		"https://ipv6.icanhazip.com",
	}
	c := &http.Client{Timeout: 4 * time.Second}
	for _, u := range services {
		resp, err := c.Get(u)
		if err != nil {
			continue
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, 256))
		_ = resp.Body.Close()
		if err != nil {
			continue
		}
		s := strings.TrimSpace(string(b))
		if isGlobalIPv6(s) {
			return s
		}
	}
	return ""
}

// fetchPublicIP 通过外部服务查询本机公网出口 IP。
func fetchPublicIP() string {
	services := []string{
		"https://api.ipify.org",
		"https://ip.3322.net",
		"http://members.3322.org/dyndns/getip",
	}
	re := regexp.MustCompile(`(\d{1,3}\.){3}\d{1,3}`)
	c := &http.Client{Timeout: 3 * time.Second}
	for _, u := range services {
		resp, err := c.Get(u)
		if err != nil {
			continue
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, 256))
		_ = resp.Body.Close()
		if err != nil {
			continue
		}
		if m := re.FindString(strings.TrimSpace(string(b))); m != "" {
			return m
		}
	}
	return ""
}

type worker struct {
	task        common.TaskAssignment
	consecFails int
	consecOK    int
	stop        chan struct{}
}

// Run 启动 Agent（阻塞）。
func Run(cfg Config) error {
	if cfg.PollSec <= 0 {
		cfg.PollSec = 5
	}
	a := &Agent{
		cfg:      cfg,
		client:   &http.Client{Timeout: 15 * time.Second},
		hasMTR:   HasMTR(),
		workers:  map[string]*worker{},
		resultCh: make(chan common.ProbeResult, 256),
		mtrCh:    make(chan common.MTRResult, 64),
		cmdCh:    make(chan common.Command, 64),
		stopCh:   make(chan struct{}),
	}
	// mtr / lm-sensors 都是「锦上添花」的可选能力，绝不能阻塞首次心跳。
	// 过去这里同步安装：ARM 精简镜像常缺这两个工具，包管理器一旦卡在 dpkg 锁 /
	// 软件源不可达，loadID、时钟校准、WS、第一次 poll 全部不会执行，节点表现为
	// 「重启服务不上线」；整机重启清掉残留锁后才正常。改为后台安装，安装完再
	// 热更新 hasMTR，首份心跳立即发出。
	if !a.hasMTR {
		go func() {
			ensureMTR()
			if HasMTR() {
				a.hasMTR = true
			}
		}()
	}
	go ensureLMSensors()
	a.id, a.fresh = a.loadID()
	// 先校准心跳时钟再启动 WS/HTTP：节点重启后若 RTC 跑偏超过 5 分钟，
	// HMAC 凭证会被主控全部拒绝，节点将永远显示离线。
	// 带退避重试：ARM 板开机时网络/NTP 常未就绪，一次性校准失败会导致节点
	// 静默离线直到 10 分钟后的下一次重校；这里在后台持续重试直到成功。
	a.refreshClockOffsetWithRetry(a.stopCh)
	// WebSocket 主通道：默认启用；-ws=false 时退化为纯 HTTP 轮询。
	if cfg.UseWS {
		a.ws = &wsState{enabled: true}
		go a.wsLoop()
	}
	// 清理上次卸载/升级残留（Windows 无法删除运行中的 exe，会先改名成 .old）
	_ = os.Remove(selfPath() + ".old")

	log.Printf("[agent] 启动: id=%s name=%s master=%s mtr=%v", a.id, cfg.Name, cfg.MasterURL, a.hasMTR)

	go a.commandLoop()

	ticker := time.NewTicker(time.Duration(cfg.PollSec) * time.Second)
	defer ticker.Stop()
	// 逻辑时钟偏移需要定期重校：除校时指令外，系统时钟还可能被 Windows w32time、
	// 手工调整、虚拟机迁移等改动；旧偏移过期会让探测结果时间戳整体漂移。
	lastCalib := time.Now()
	for {
		// WS 已连接时心跳由 WS 通道负责，HTTP 轮询暂停；WS 断开立即接管。
		if !a.wsConnected() {
			if err := a.poll(); err != nil {
				log.Printf("[agent] 上报失败: %v", err)
			}
		}
		if time.Since(lastCalib) >= 10*time.Minute {
			lastCalib = time.Now()
			a.refreshClockOffset()
		}
		select {
		case <-a.stopCh:
			return nil
		case <-ticker.C:
		}
	}
}

// loadID 读取或生成节点 ID；第二个返回值表示是否为本次新生成（全新安装）。
func (a *Agent) loadID() (string, bool) {
	if b, err := os.ReadFile(a.cfg.IDFile); err == nil && len(b) >= 8 {
		return strings.TrimSpace(string(b)), false
	}
	id := newAgentID()
	_ = os.WriteFile(a.cfg.IDFile, []byte(id), 0o644)
	return id, true
}

// newAgentID 生成固定格式节点 ID：ag_xw_<8 个小写字母>_<8 个数字>。
// 使用 crypto/rand，避免同批次批量装节点时撞 ID；老节点沿用已有 agent.id，不受影响。
func newAgentID() string {
	const letters = "abcdefghijklmnopqrstuvwxyz"
	const digits = "0123456789"
	pick := func(alphabet string, n int) string {
		b := make([]byte, n)
		if _, err := rand.Read(b); err != nil {
			// 极端情况下退化到时间戳派生，仍保持固定格式
			v := uint64(time.Now().UnixNano())
			for i := range b {
				b[i] = byte(v >> (uint(i) * 8))
			}
		}
		for i := range b {
			b[i] = alphabet[int(b[i])%len(alphabet)]
		}
		return string(b)
	}
	return "ag_xw_" + pick(letters, 8) + "_" + pick(digits, 8)
}

// now 返回按主控时间校准后的当前时刻。本机 RTC 异常（重启后时钟跑偏）时，
// HMAC 心跳凭证的 ProofTS 必须落在主控 ±5 分钟窗口内，否则所有心跳都会被 401 拒绝。
func (a *Agent) now() time.Time {
	a.clockMu.RLock()
	off := a.clockOffset
	a.clockMu.RUnlock()
	return time.Now().Add(off)
}

func (a *Agent) setClockOffset(off time.Duration) {
	a.clockMu.Lock()
	a.clockOffset = off
	a.clockMu.Unlock()
}

// refreshClockOffset 从主控公开时间端点读取 ServerTS，计算本机偏移。
// 不修改系统时钟，只偏移 Agent 自己生成的 ProofTS / ClientTS，避免权限依赖。
func (a *Agent) refreshClockOffset() bool {
	client := &http.Client{Timeout: 3 * time.Second}
	u := strings.TrimRight(a.cfg.MasterURL, "/") + "/api/v1/time"
	resp, err := client.Get(u)
	if err != nil {
		log.Printf("[agent] 读取主控时间失败: %v", err)
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		log.Printf("[agent] 读取主控时间返回 %d", resp.StatusCode)
		return false
	}
	var tr struct {
		ServerTS int64 `json:"server_ts"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tr); err != nil || tr.ServerTS <= 0 {
		log.Printf("[agent] 主控时间解析失败: %v", err)
		return false
	}
	off := time.Duration(tr.ServerTS-time.Now().UnixMilli()) * time.Millisecond
	a.setClockOffset(off)
	if off > time.Second || off < -time.Second {
		log.Printf("[agent] 已校准与主控的时钟偏差 %dms（仅用于心跳凭证，不修改系统时间）", off.Milliseconds())
	}
	return true
}

// refreshClockOffsetWithRetry 启动时先同步尝试一次（成功则立即继续，不影响首份心跳时机）；
// 失败则在后台按 1s→2s→4s→8s→16s→30s 退避重试，直到成功或进程退出。
// 解决 ARM 板「重启服务不上线」：开机/重启服务时系统与网络时间尚未就绪，
// 一次性校准失败后原本要等 10 分钟才有下一次机会，期间 HMAC 心跳全被 401 拒绝。
func (a *Agent) refreshClockOffsetWithRetry(stop <-chan struct{}) {
	if a.refreshClockOffset() {
		return
	}
	go func() {
		backoff := time.Second
		for {
			timer := time.NewTimer(backoff)
			select {
			case <-stop:
				timer.Stop()
				return
			case <-timer.C:
			}
			if a.refreshClockOffset() {
				return
			}
			if backoff < 30*time.Second {
				backoff *= 2
				if backoff > 30*time.Second {
					backoff = 30 * time.Second
				}
			}
		}
	}()
}

// curID / setID / takePrevID / clearPrevID：节点 ID 与「刚重置的旧 ID」的并发安全读写。
func (a *Agent) curID() string {
	a.idMu.RLock()
	defer a.idMu.RUnlock()
	return a.id
}
func (a *Agent) setID(id string) {
	a.idMu.Lock()
	a.id = id
	a.idMu.Unlock()
}
func (a *Agent) takePrevID() string {
	a.idMu.RLock()
	defer a.idMu.RUnlock()
	return a.prevID
}
func (a *Agent) clearPrevID() {
	a.clearPrevIDIf(a.takePrevID())
}

// setPrevIDIfEmpty 仅在尚未携带未迁移的旧 ID 时记录：连续两次 reset_id 而中间
// 没有心跳时（同一批指令一次下发两条），保留最早的旧 ID——主控按「旧 ID→当前 ID」
// 一次迁移即可；中间 ID 从未在主控注册过，跳过它才是正确链路。
func (a *Agent) setPrevIDIfEmpty(id string) {
	a.idMu.Lock()
	if a.prevID == "" {
		a.prevID = id
	}
	a.idMu.Unlock()
}

// clearPrevIDIf 仅当旧 ID 未变化时清除：防止清掉心跳在途期间 reset_id 刚写入的新旧 ID 对。
func (a *Agent) clearPrevIDIf(id string) {
	a.idMu.Lock()
	if a.prevID == id {
		a.prevID = ""
	}
	a.idMu.Unlock()
}

// takeTimeSyncReport 取走待上报的校时回执（只上报一次）。
func (a *Agent) takeTimeSyncReport() *common.TimeSyncReport {
	a.tsMu.Lock()
	defer a.tsMu.Unlock()
	r := a.tsReport
	a.tsReport = nil
	return r
}

// saveTimeSyncReport 保存校时回执；并发执行时只保留最新一条。
func (a *Agent) saveTimeSyncReport(r common.TimeSyncReport) {
	a.tsMu.Lock()
	a.tsReport = &r
	a.tsMu.Unlock()
}

func sanitize(s string) string {
	var b strings.Builder
	for _, c := range strings.ToLower(s) {
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			b.WriteRune(c)
		}
	}
	r := b.String()
	if len(r) > 20 {
		r = r[:20]
	}
	if r == "" {
		r = "node"
	}
	return r
}

// buildReq 构造心跳报文：节点状态 + 系统信息 + 待上报结果 + 时间戳 + 签名。
// 结果先进入 pending 缓冲，只有主控成功回执后才清空；断线切回 HTTP 时可补发。
//
// transport 必须在 SignPoll 之前确定：HMAC 凭证绑定整个报文体（含 transport），
// 签名后再改任何字段都会让主控 VerifyPoll 校验失败返回 401，节点心跳被全量拒绝。
func (a *Agent) buildReq(transport string) common.PollReq {
	hostname, _ := os.Hostname()
	req := common.PollReq{
		AgentID:     a.curID(),
		PrevID:      a.takePrevID(),
		Name:        a.cfg.Name,
		Hostname:    hostname,
		Version:     common.Version,
		Transport:   transport,
		OS:          runtime.GOOS + "/" + runtime.GOARCH,
		AdvertiseIP: a.cfg.AdvertiseIP,
		LocalIP:     localIP(),
		PublicIP:    a.publicIP(),
		HasMTR:      a.hasMTR,
		Fresh:       a.fresh,
		SysInfo:     collectSysInfo(),
		ClientTS:    a.now().UnixMilli(),    // 逻辑时钟（已校准）：心跳凭证与结果时间轴对齐用
		SystemTS:    time.Now().UnixMilli(), // 真实系统时钟（未校准）：主控据此仲裁是否需要下发校时指令
	}
	if r := a.takeTimeSyncReport(); r != nil {
		req.TimeSyncReports = []common.TimeSyncReport{*r}
	}
	// IPv6：上报本机 IPv6 地址与公网出口（无 IPv6 出口时留空）
	ip6 := localIPv6()
	req.LocalIPv6 = ip6
	req.PublicIPv6 = a.publicIPv6(ip6)
	// 把 worker 产出收进 pending，再把整批 pending 放进本次报文
	a.pendingMu.Lock()
	for {
		select {
		case r := <-a.resultCh:
			a.pendingResults = append(a.pendingResults, r)
			continue
		case m := <-a.mtrCh:
			a.pendingMTRs = append(a.pendingMTRs, m)
			continue
		default:
		}
		break
	}
	req.Results = append(req.Results, a.pendingResults...)
	req.MTRs = append(req.MTRs, a.pendingMTRs...)
	// fresh 标记不能在构造报文时清除：若首份报文因网络/401 发送失败，后续就永远
	// 以 fresh=false 上报，已被删除（在 Removed 表里）的节点将被主控持续 410 拒绝、
	// 再也无法重新接入。改为主控成功回执后（ackSent）才清除，失败则下次继续携带。
	a.pendingMu.Unlock()
	// 令牌不上网：用一次性 HMAC 凭证代替明文 token 字段。
	if err := common.SignPollAt(&req, a.cfg.Token, a.now()); err != nil {
		log.Printf("[agent] 生成心跳凭证失败: %v", err)
	}
	return req
}

// ackSent 主控已成功接收本次心跳：清空 pending 缓冲。
func (a *Agent) ackSent() {
	a.pendingMu.Lock()
	a.pendingResults = nil
	a.pendingMTRs = nil
	a.pendingMu.Unlock()
	// 首见标记只在主控确实收到后才清除，失败重发时继续携带（详见 buildReq 注释）。
	a.fresh = false
}

// handleResp 处理主控回执（HTTP 与 WS 共用）。
func (a *Agent) handleResp(req common.PollReq, pr common.PollResp) {
	// 主控回包携带服务端时间戳：持续校准 Agent 使用的逻辑时钟。
	// 不修改系统时间，只影响后续心跳凭证与 ClientTS，避免权限不足或误改系统时间。
	if pr.ServerTS > 0 {
		off := pr.ServerTS - time.Now().UnixMilli()
		if off > 1000 || off < -1000 {
			a.setClockOffset(time.Duration(off) * time.Millisecond)
			log.Printf("[agent] 本机时钟与主控偏差 %dms，已用于心跳凭证校准", off)
		}
	}
	// 主控确认收到带旧 ID 的心跳（迁移完成）后清掉 prevID，避免反复携带；
	// 仅当值未变时清除，防止误清在途心跳期间 reset_id 刚写入的旧 ID
	a.clearPrevIDIf(req.PrevID)
	a.reconcile(pr.Tasks)
	for _, c := range pr.Commands {
		a.dispatchCommand(c)
	}
}

// pollHTTP 通过 HTTP POST 完成一次心跳（兜底通道，旧版 Agent 行为不变）。
func (a *Agent) pollHTTP() error {
	req := a.buildReq("http")
	body, _ := json.Marshal(req)
	resp, err := a.client.Post(strings.TrimRight(a.cfg.MasterURL, "/")+"/api/v1/agent/poll", "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	// 410：节点已被主控卸载删除，不再接受注册。自行清理并退出，避免被服务/计划任务重启后又连回来。
	if resp.StatusCode == http.StatusGone {
		log.Printf("[agent] 主控已移除本节点，开始自动卸载…")
		a.doUninstall()
		time.Sleep(2 * time.Second)
		os.Exit(0)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		// 401 可能是令牌错误，也可能是本机时钟跑偏导致 ProofTS 超时窗。
		// 重新读取主控时间并校准逻辑时钟，下一轮心跳用新偏移重试。
		a.refreshClockOffset()
		return fmt.Errorf("master 返回 401（已重新校准时钟；若仍失败请核对 -token）")
	}
	if resp.StatusCode != 200 {
		return fmt.Errorf("master 返回 %d", resp.StatusCode)
	}
	var pr common.PollResp
	if err := json.NewDecoder(resp.Body).Decode(&pr); err != nil {
		return err
	}
	a.handleResp(req, pr)
	a.ackSent()
	return nil
}

// poll 心跳 + 上报 + 拉取。
func (a *Agent) poll() error {
	return a.pollHTTP()
}

// reconcile 按主控下发的任务列表增删 worker。
func (a *Agent) reconcile(tasks []common.TaskAssignment) {
	a.mu.Lock()
	defer a.mu.Unlock()

	want := map[string]common.TaskAssignment{}
	for _, t := range tasks {
		want[t.ID] = t
	}
	// 停掉不再存在或已变化的 worker
	for id, w := range a.workers {
		nt, ok := want[id]
		if !ok || !sameTask(w.task, nt) {
			close(w.stop)
			delete(a.workers, id)
		}
	}
	// 启动新 worker
	for id, t := range want {
		if w, running := a.workers[id]; running {
			// 目标地址更新时热更新（含地址族，避免 v4/v6 切换后沿用旧协议）
			w.task.ResolvedTarget = t.ResolvedTarget
			w.task.IPVersion = t.IPVersion
			// 全局默认变化（Ping 快连包数 / 丢包阈值）也要热更新：
			// 主控每次 poll 下发最新有效值，不更新会一直沿用 worker 创建时的旧值，
			// 导致「监控设置」里改快连包数/丢包阈值对已在跑的任务不生效
			w.task.PingCount = t.PingCount
			w.task.LossThreshold = t.LossThreshold
			continue
		}
		w := &worker{task: t, stop: make(chan struct{})}
		a.workers[id] = w
		go a.runWorker(w)
		log.Printf("[agent] 启动拨测任务: %s(%s) -> %s 每 %ds", t.Name, t.Type, t.ResolvedTarget, t.IntervalSec)
	}
}

func sameTask(a, b common.TaskAssignment) bool {
	return a.Type == b.Type && a.ResolvedTarget == b.ResolvedTarget &&
		a.IPVersion == b.IPVersion && // 地址族变化（v4/v6）必须重建 worker，否则沿用旧协议探测
		a.Port == b.Port && a.Path == b.Path && a.IntervalSec == b.IntervalSec &&
		a.ExpectKeyword == b.ExpectKeyword && a.DNSServer == b.DNSServer
}

// runWorker 单任务探测循环。
func (a *Agent) runWorker(w *worker) {
	interval := time.Duration(w.task.IntervalSec) * time.Second
	if interval < 5*time.Second {
		interval = 5 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	a.probeOnce(w) // 启动立即探测一次
	for {
		select {
		case <-w.stop:
			return
		case <-ticker.C:
			a.probeOnce(w)
		}
	}
}

func (a *Agent) probeOnce(w *worker) {
	out := Probe(w.task)
	if out.ok {
		w.consecOK++
		w.consecFails = 0
	} else {
		w.consecFails++
		w.consecOK = 0
		log.Printf("[agent] 拨测失败: %s -> %s (%s) %s", w.task.Name, w.task.ResolvedTarget, out.detail, map[bool]string{true: "", false: fmt.Sprintf("连续失败%d", w.consecFails)}[w.consecFails <= 1])
	}
	res := common.ProbeResult{
		TaskID:      w.task.ID,
		Target:      w.task.ResolvedTarget,
		OK:          out.ok,
		LossPct:     out.loss,
		AvgMs:       out.avgMs,
		Detail:      out.detail,
		Extra:       out.extra,
		SSLLeftDays: out.sslDays,
		ResolvedIP:  out.resolvedIP,
		PingCount:   out.pingCount,
		ConsecFails: w.consecFails,
		ConsecOK:    w.consecOK,
		TS:          time.Now(),
	}
	select {
	case a.resultCh <- res:
	default:
		log.Printf("[agent] 结果队列已满，丢弃一条结果")
	}
}

// commandLoop 顺序执行主控指令（MTR 采集等）。
func (a *Agent) commandLoop() {
	for {
		select {
		case <-a.stopCh:
			return
		case c := <-a.cmdCh:
			a.handleCommand(c)
		}
	}
}

func (a *Agent) handleCommand(c common.Command) {
	switch c.Type {
	case "run_mtr":
		log.Printf("[agent] 执行 MTR: %s -> %s (%s)", c.Direction, c.Target, c.IncidentID)
		raw, err := RunMTR(c.Target, c.IPVersion)
		mtr := common.MTRResult{
			IncidentID: c.IncidentID,
			TaskID:     c.TaskID,
			AgentID:    a.curID(),
			Direction:  c.Direction,
			From:       a.selfIPFor(c.IPVersion),
			To:         c.Target,
			OK:         err == nil,
			Raw:        raw,
			TS:         time.Now(),
		}
		if err != nil {
			mtr.Raw = "MTR 采集失败: " + err.Error()
		}
		select {
		case a.mtrCh <- mtr:
		default:
			log.Printf("[agent] MTR 队列已满，丢弃")
		}
	case "time_sync":
		addr := strings.TrimSpace(c.NTPAddr)
		if addr == "" {
			break
		}
		ok, msg, off := timesync.SyncWithRetry(addr, 5*time.Second)
		log.Printf("[agent] 校时指令 %s: %s", addr, msg)
		a.saveTimeSyncReport(common.TimeSyncReport{At: time.Now().UnixMilli(), OK: ok, Msg: msg, OffsetMs: off})
		if ok {
			// NTP 刚修改了系统时钟，而 clockOffset 是按旧系统时钟算的（主控时间-旧本机时间）。
			// 不重算的话 now() = 新系统时钟 + 旧偏移，会整体偏移 NTP 的调整量，
			// 探测结果时间戳随之漂移：图表尾部出现空白、时间格误报「节点无数据」。
			a.refreshClockOffset()
		}
	case "upgrade":
		log.Printf("[agent] 收到升级指令（当前版本 v%s）", common.Version)
		a.doUpgrade()
	case "reset_id":
		// 重置节点 ID：生成新 ID 写回 ID 文件，下次心跳以新 ID 注册；
		// 主控收到带旧 ID 的新心跳时自动迁移任务引用与历史数据，无需重启进程。
		old := a.curID()
		newID := newAgentID()
		if err := os.WriteFile(a.cfg.IDFile, []byte(newID), 0o644); err != nil {
			log.Printf("[agent] 重置节点 ID 失败（无法写入 ID 文件 %s）: %v", a.cfg.IDFile, err)
			break
		}
		a.setID(newID)
		a.setPrevIDIfEmpty(old)
		log.Printf("[agent] 节点 ID 已重置: %s -> %s，下次心跳以新 ID 重新注册", old, newID)
	case "uninstall":
		a.doUninstall()
	default:
		log.Printf("[agent] 未知指令类型: %s", c.Type)
	}
}

func (a *Agent) selfIP() string {
	if a.cfg.AdvertiseIP != "" {
		return a.cfg.AdvertiseIP
	}
	if ip := localIP(); ip != "" {
		return ip
	}
	return "unknown"
}

// selfIPFor 按地址族返回本机地址：v6 MTR 起点用本机 IPv6，避免详情里 v6 任务却显示 v4 内网地址。
// 显式 AdvertiseIP 仍优先（用户指定的上报地址）；无 IPv6 时回退到 selfIP。
func (a *Agent) selfIPFor(family string) string {
	if common.NormalizeIPVersion(family) == common.IPVersionIPv6 {
		if a.cfg.AdvertiseIP != "" {
			if ip := net.ParseIP(a.cfg.AdvertiseIP); ip != nil && ip.To4() == nil {
				return a.cfg.AdvertiseIP
			}
		}
		if ip6 := localIPv6(); ip6 != "" {
			return ip6
		}
	}
	return a.selfIP()
}

var _ = exec.Command // keep import for potential future use
