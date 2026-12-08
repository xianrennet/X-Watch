// Package master 主控节点：HTTP 服务与业务逻辑。
package master

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"x-watch/internal/common"
)

// Server 主控服务。
type Server struct {
	store   *Store
	ui      fs.FS
	bin     fs.FS // 内嵌的各平台 Agent 二进制
	sess    *sessions
	cfg     *Config // 账号密码等来自程序目录 x-watch.yaml
	started time.Time

	// 登录安全防护：按 IP 统计失败次数、验证码、临时封禁与全站 lock 文件。
	guard     *loginGuard
	guardOnce sync.Once

	updMu sync.Mutex
	upd   UpdateState // 最近一次版本更新检测结果

	// 心跳一次性凭证去重，防止抓包重放。
	proofMu    sync.Mutex
	proofNonce map[string]time.Time

	// WebSocket 主通道：Agent 优先走 WS，断线时回退 HTTP poll。
	ws *wsHub

	// remote write 导出器：可选，把拨测与节点指标推送到 Prometheus/VictoriaMetrics。
	rwExporter *remoteWriteExporter
}

// guardRef 返回登录防护实例；New 已初始化，此处兜底兼容测试中手工构造的 Server。
func (s *Server) guardRef() *loginGuard {
	s.guardOnce.Do(func() {
		if s.guard == nil {
			s.guard = newLoginGuard(ProgramDir())
		}
	})
	return s.guard
}

// New 创建主控。
func New(store *Store, ui, bin fs.FS, cfg *Config) *Server {
	s := &Server{store: store, ui: ui, bin: bin, sess: newSessions(), cfg: cfg, started: time.Now(),
		guard: newLoginGuard(ProgramDir()), proofNonce: make(map[string]time.Time), ws: newWSHub()}
	// 恢复上次启用的本地 ip2region 库（IPv4 / IPv6 两个文件各一份）；加载失败不影响启动，该族归属地显示未知
	for _, fam := range []string{"v4", "v6"} {
		p := strings.TrimSpace(store.Data.Settings.IP2RegionPathV4)
		if fam == "v6" {
			p = strings.TrimSpace(store.Data.Settings.IP2RegionPathV6)
		}
		if p == "" {
			continue
		}
		if _, err := loadGeoLocal(fam, p); err != nil {
			log.Printf("[geo] 启动加载 IPv%s 本地库失败（该族归属地显示未知）: %v", strings.TrimPrefix(fam, "v"), err)
		}
	}
	// 兼容旧版单库配置：按文件头自动识别 IP 族并迁移到对应字段
	if old := strings.TrimSpace(store.Data.Settings.IP2RegionPath); old != "" &&
		strings.TrimSpace(store.Data.Settings.IP2RegionPathV4) == "" &&
		strings.TrimSpace(store.Data.Settings.IP2RegionPathV6) == "" {
		if fam, err := loadGeoLocal("auto", old); err != nil {
			log.Printf("[geo] 旧版单库配置加载失败（归属地显示未知）: %v", err)
		} else {
			store.Lock()
			if fam == "v6" {
				store.Data.Settings.IP2RegionPathV6 = old
			} else {
				store.Data.Settings.IP2RegionPathV4 = old
			}
			store.Data.Settings.IP2RegionPath = ""
			store.Unlock()
			log.Printf("[geo] 旧版单库配置已迁移为 IPv%s 库: %s", strings.TrimPrefix(fam, "v"), old)
		}
	}
	// 未配置路径时，自动检测主控数据目录下的默认库文件（存在即启用，不内置、不释放）
	s.autoDetectGeoLibs()
	// 主控本机资源监控：恢复 12 小时历史后开始每分钟采样
	hostMon.load(store)
	go s.hostWatcher()
	go s.retentionJanitor()
	go s.offlineWatcher()
	go s.updateWatcher()
	go s.timeSyncWatcher()
	s.startRemoteWrite()
	return s
}

// offlineWatcher 节点离线监测：超过 40 秒（与前端判定一致）未收到心跳则告警，恢复后发恢复通知。
// 主控启动后 45 秒内为宽限期，等待节点首轮心跳重连，避免重启误报。
func (s *Server) offlineWatcher() {
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for range t.C {
		var jobs []func()
		s.store.Lock()
		if time.Since(s.started) < 45*time.Second {
			s.store.Unlock()
			continue
		}
		now := time.Now()
		offlineChannels := s.store.Data.Settings.OfflineAlertChannels
		for id, a := range s.store.Data.Agents {
			st, ok := s.store.Data.AgentAlerts[id]
			if !ok {
				st = &AgentAlertState{}
				s.store.Data.AgentAlerts[id] = st
			}
			offline := a.LastSeen.IsZero() || now.Sub(a.LastSeen) >= 40*time.Second
			name := s.store.Data.AgentName(id)
			if offline && !st.OfflineAlerted {
				st.OfflineAlerted = true
				msg := fmt.Sprintf("节点离线：**%s**\n节点 %s 超过 40 秒未上报心跳，请检查节点运行状态与网络连通性", name, nodeIPDesc(a))
				jobs = append(jobs, func() { s.sendAlertTo("offline", "", name, msg, "", offlineChannels) })
			} else if !offline && st.OfflineAlerted {
				st.OfflineAlerted = false
				msg := fmt.Sprintf("节点恢复：**%s**\n节点 %s 心跳已恢复正常上报", name, nodeIPDesc(a))
				jobs = append(jobs, func() { s.sendAlertTo("recover", "", name, msg, "", offlineChannels) })
			}
		}
		s.store.Unlock()
		for _, j := range jobs {
			go j()
		}
	}
}

// retentionJanitor 定期按保留时长清理过期监测数据。
func (s *Server) retentionJanitor() {
	t := time.NewTicker(5 * time.Minute)
	for range t.C {
		s.store.Lock()
		if n := s.store.Data.ApplyRetention(); n > 0 {
			log.Printf("[retention] 清理过期监测数据 %d 条", n)
		}
		s.store.Unlock()
	}
}

func genID(prefix string) string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return prefix + strconv.FormatInt(time.Now().UnixNano()%100000, 10) + hex.EncodeToString(b)[:4]
}

// Handler 注册全部路由（外层做登录验证网关）。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/time", s.handleServerTime)  // 公开主控时间：Agent 重启后校准心跳凭证时钟
	mux.HandleFunc("/api/v1/agent/poll", s.handlePoll)  // Agent 令牌认证（HTTP 兜底通道）
	mux.HandleFunc("/api/v1/agent/ws", s.handleAgentWS) // Agent WebSocket 主通道
	mux.HandleFunc("/api/v1/agent/reverse", s.handleAgentReverse)
	mux.HandleFunc("/api/v1/agent/rename", s.handleAgentRename)
	mux.HandleFunc("/api/v1/agent/note", s.handleAgentNote)
	mux.HandleFunc("/api/v1/agent/group", s.handleAgentGroup) // 节点标签（界面设置，心跳不会覆盖）
	mux.HandleFunc("/api/v1/agent/delete", s.handleAgentDelete)
	mux.HandleFunc("/api/v1/agent/removed", s.handleAgentRemoved) // 已卸载节点记录（查看/清除）
	mux.HandleFunc("/api/v1/agent/upgrade", s.handleAgentUpgrade)
	mux.HandleFunc("/api/v1/agent/reset-id", s.handleAgentResetID)
	mux.HandleFunc("/api/v1/agent/timesync", s.handleAgentTimesync) // 手动下发校时指令（节点列表「时间校准」按钮）
	mux.HandleFunc("/api/v1/login", s.handleLogin)
	mux.HandleFunc("/api/v1/login-info", s.handleLoginInfo)
	mux.HandleFunc("/api/v1/login-state", s.handleLoginState) // 登录防护状态（验证码/封禁/全站锁定）
	mux.HandleFunc("/api/v1/captcha", s.handleCaptcha)        // 一次性图片验证码
	mux.HandleFunc("/api/v1/logout", s.handleLogout)
	mux.HandleFunc("/login", s.handleLoginPage)
	mux.HandleFunc("/api/v1/overview", s.handleOverview)
	mux.HandleFunc("/api/v1/task-history", s.handleTaskHistory)
	mux.HandleFunc("/api/v1/agent-history", s.handleAgentHistory) // 节点资源历史趋势
	mux.HandleFunc("/api/v1/tasks", s.handleTasks)
	mux.HandleFunc("/api/v1/tasks/batch", s.handleTasks)
	mux.HandleFunc("/api/v1/tasks/apply-defaults", s.handleApplyDefaults)
	mux.HandleFunc("/api/v1/mtr/manual", s.handleManualMTR) // 手动立即采集 MTR（前端按钮触发）
	mux.HandleFunc("/api/v1/mesh", s.handleMesh)
	mux.HandleFunc("/api/v1/incidents", s.handleIncidents)
	mux.HandleFunc("/api/v1/alerts", s.handleAlerts)
	mux.HandleFunc("/api/v1/logs", s.handleLogs)              // 系统日志（查询 / 清空）
	mux.HandleFunc("/api/v1/logs/export", s.handleLogsExport) // 系统日志 CSV 导出
	mux.HandleFunc("/api/v1/settings", s.handleSettings)
	mux.HandleFunc("/api/v1/timesync", s.handleTimeSync)          // 系统时间同步：GET 状态 / POST 立即同步
	mux.HandleFunc("/api/v1/remotewrite", s.handleRemoteWrite)    // remote write：POST 立即推送测试
	mux.HandleFunc("/api/v1/settings/token", s.handleRevealToken) // 管理员确认后单独取明文令牌
	mux.HandleFunc("/api/v1/settings/test", s.handleTestAlert)
	mux.HandleFunc("/api/v1/settings/offline-channels", s.handleOfflineChannels) // 节点离线告警渠道（节点页工具栏独立配置）
	mux.HandleFunc("/api/v1/update", s.handleUpdate)                             // 版本更新检测（GET 查询 / POST 立即检查）
	mux.HandleFunc("/api/v1/host", s.handleHostInfo)                             // 主控本机系统信息与 12 小时资源监控（含带宽）
	mux.HandleFunc("/api/v1/admin/password", s.handleAdminPassword)
	mux.HandleFunc("/api/v1/geo", s.handleGeo)                           // IP 归属地服务端代理（缓存，本地库优先）
	mux.HandleFunc("/api/v1/geo/ip2region", s.handleGeoLib)              // 本地 IP 库状态 / 路径配置
	mux.HandleFunc("/api/v1/geo/ip2region/check", s.handleGeoLibCheck)   // 路径存在性校验（只读）
	mux.HandleFunc("/api/v1/geo/ip2region/upload", s.handleGeoLibUpload) // 上传 xdb
	mux.HandleFunc("/api/v1/geo/ip2region/test", s.handleGeoLibTest)     // 单 IP 查询测试
	mux.HandleFunc("/api/v1/geo/ip2region/fetch", s.handleGeoLibFetch)   // 在线获取官方 xdb
	mux.HandleFunc("/api/v1/download/agent/", s.handleDownload)
	mux.HandleFunc("/install.sh", s.handleInstallSh)
	mux.HandleFunc("/install.ps1", s.handleInstallPs1)
	mux.HandleFunc("/", s.handleUI)

	return logMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		// 公开端点：登录页/登录接口/验证码/登录状态/Agent心跳(令牌在业务层)/Agent安装(令牌在业务层)
		if p == "/login" || p == "/api/v1/login" || p == "/api/v1/login-info" ||
			p == "/api/v1/login-state" || p == "/api/v1/captcha" || p == "/api/v1/logout" ||
			p == "/api/v1/time" || p == "/api/v1/agent/poll" || p == "/api/v1/agent/ws" || p == "/install.sh" || p == "/install.ps1" || strings.HasPrefix(p, "/api/v1/download/agent/") {
			mux.ServeHTTP(w, r)
			return
		}
		// 全站锁定：程序目录下存在 lock 文件时，禁止任何人登录（已有会话与 Basic Auth 同样失效）。
		// 登录页、验证码、登录状态与 Agent 令牌接口仍可访问，便于展示锁定提示且不中断监控采集。
		if s.guardRef().siteLocked() {
			if strings.HasPrefix(p, "/api/") {
				fail(w, 403, "全站已锁定：请管理员手动删除程序目录下的 "+loginLockFileName+" 文件后重试")
			} else {
				http.Redirect(w, r, "/login", http.StatusFound)
			}
			return
		}
		if !s.authCheck(r) {
			switch {
			case p == "/install.sh" || p == "/install.ps1":
				// 脚本含令牌，要求 Basic Auth（curl -u）
				w.Header().Set("WWW-Authenticate", `Basic realm="x-watch"`)
				http.Error(w, "需要认证：curl -u 用户名:密码", http.StatusUnauthorized)
			case strings.HasPrefix(p, "/api/"):
				fail(w, 401, "未登录")
			default:
				http.Redirect(w, r, "/login", http.StatusFound)
			}
			return
		}
		// 监控采集、页面查看、登录全部照常。
		mux.ServeHTTP(w, r)
	}))
}

func logMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		if strings.HasPrefix(r.URL.Path, "/api/") {
			log.Printf("%s %s (%s)", r.Method, r.URL.Path, time.Since(start).Round(time.Millisecond))
		}
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

// ---------- Agent 协议 ----------

// alertJob 解锁后异步执行。
type alertJob func()

// takeProofNonce 拒绝重复使用的心跳凭证，并顺带清理过期记录。
func (s *Server) takeProofNonce(nonce string) bool {
	s.proofMu.Lock()
	defer s.proofMu.Unlock()
	if s.proofNonce == nil {
		s.proofNonce = map[string]time.Time{}
	}
	now := time.Now()
	for k, exp := range s.proofNonce {
		if now.After(exp) {
			delete(s.proofNonce, k)
		}
	}
	if _, used := s.proofNonce[nonce]; used {
		return false
	}
	s.proofNonce[nonce] = now.Add(common.ProofMaxSkew)
	return true
}

// pollOutcome 是心跳业务处理的统一结果：HTTP 与 WebSocket 两条传输共用同一份业务逻辑。
// Code/Err 非零表示拒绝（401 令牌无效 / 410 已卸载节点）；Jobs 由调用方在锁外异步执行。
type pollOutcome struct {
	Resp common.PollResp
	Jobs []alertJob
	Code int
	Err  string
}

func (s *Server) applyPoll(req *common.PollReq, remoteAddr string, now time.Time) pollOutcome {
	// 心跳/资源采样用主控时间；拨测结果的 TS 由 Agent 本机时钟生成。
	// 新版报文带 ClientTS（毫秒），老版用 ProofTS（秒），主控据此仲裁并
	// 把结果时间校正到主控时间轴，避免节点慢时钟导致图表整体滞后。
	var clockSkew time.Duration
	hasTimeBase := false
	switch {
	case req.ClientTS > 0:
		clockSkew = time.Duration(now.UnixMilli()-req.ClientTS) * time.Millisecond
		hasTimeBase = true
	case req.ProofTS > 0:
		clockSkew = time.Duration(now.Unix()-req.ProofTS) * time.Second
		hasTimeBase = true
	}
	if hasTimeBase {
		if clockSkew > common.ProofMaxSkew {
			clockSkew = common.ProofMaxSkew
		}
		if clockSkew < -common.ProofMaxSkew {
			clockSkew = -common.ProofMaxSkew
		}
	}
	// 校时仲裁必须用「真实系统时钟」(SystemTS)：ClientTS 已被 Agent 按主控逻辑校准，
	// 偏差恒≈0，若用它判断则「节点时间同步」开关永不生效（历史 bug）。
	// 旧版 Agent 无 SystemTS 时回退到 ClientTS，保持向后兼容。
	systemSkew := clockSkew
	if req.SystemTS > 0 {
		systemSkew = time.Duration(now.UnixMilli()-req.SystemTS) * time.Millisecond
		if systemSkew > common.ProofMaxSkew {
			systemSkew = common.ProofMaxSkew
		}
		if systemSkew < -common.ProofMaxSkew {
			systemSkew = -common.ProofMaxSkew
		}
	}
	normalizeTS := func(ts time.Time) time.Time {
		if ts.IsZero() || !hasTimeBase {
			return now
		}
		ts = ts.Add(clockSkew)
		// 校正后仍明显偏离收包时刻（时钟跳变/长时间积压）时，直接以收包时间为准。
		if ts.After(now.Add(5*time.Second)) || ts.Before(now.Add(-15*time.Minute)) {
			return now
		}
		return ts
	}
	var jobs []alertJob
	var resp common.PollResp

	s.store.Lock()
	d := s.store.Data

	if req.Proof != "" {
		// 新版 Agent：令牌不上网，只校验一次性 HMAC 凭证。
		if !common.VerifyPoll(req, d.Settings.Token) || !s.takeProofNonce(req.ProofNonce) {
			s.store.Unlock()
			return pollOutcome{Code: 401, Err: "invalid token proof"}
		}
	} else if subtle.ConstantTimeCompare([]byte(req.Token), []byte(d.Settings.Token)) != 1 {
		// 兼容旧版 Agent 的明文令牌心跳。
		s.store.Unlock()
		return pollOutcome{Code: 401, Err: "invalid token"}
	}

	// 节点重置 ID：Agent 执行 reset_id 指令后以新 ID 心跳并携带旧 ID，
	// 把旧条目迁移到新 ID（保留自定义名称/首见时间），任务引用、监控历史与
	// 状态键同步改键，待执行指令一并转移——对主控而言还是同一个节点。
	if req.PrevID != "" && req.PrevID != req.AgentID && req.AgentID != "" {
		if old, ok := d.Agents[req.PrevID]; ok {
			if _, exists := d.Agents[req.AgentID]; !exists {
				d.Agents[req.AgentID] = &common.Agent{ID: req.AgentID, CustomName: old.CustomName, Note: old.Note, Group: old.Group, FirstSeen: now}
			}
			delete(d.Agents, req.PrevID)
			delete(d.Removed, req.PrevID)
			for _, t := range d.Tasks {
				for i, src := range t.Sources {
					if src == req.PrevID {
						t.Sources[i] = req.AgentID
					}
				}
				// 节点互拨任务的 Target 形如 node:<agentID>：目标是被重置节点时必须同步
				// 改指新 ID，否则互拨任务解析不到目标节点，拨测会静默失效（无数据）。
				if t.Target == "node:"+req.PrevID {
					t.Target = "node:" + req.AgentID
				}
				// 被删节点 ID 快照同步迁移，避免重置 ID 后胶囊标记对不上。
				for i, id := range t.DeletedNodeIDs {
					if id == req.PrevID {
						t.DeletedNodeIDs[i] = req.AgentID
					}
				}
			}
			rekey := func(m map[string][]common.ProbeResult) {
				for k, v := range m {
					if i := strings.LastIndex(k, "|"); i >= 0 && k[i+1:] == req.PrevID {
						delete(m, k)
						m[k[:i+1]+req.AgentID] = v
					}
				}
			}
			rekey(d.Results)
			for k, v := range d.FailStates {
				if i := strings.LastIndex(k, "|"); i >= 0 && k[i+1:] == req.PrevID {
					delete(d.FailStates, k)
					d.FailStates[k[:i+1]+req.AgentID] = v
				}
			}
			if cs, ok := d.Commands[req.PrevID]; ok {
				delete(d.Commands, req.PrevID)
				d.Commands[req.AgentID] = append(d.Commands[req.AgentID], cs...)
			}
			if v, ok := d.AgentAlerts[req.PrevID]; ok {
				delete(d.AgentAlerts, req.PrevID)
				d.AgentAlerts[req.AgentID] = v
			}
			if ts, ok := d.agentSampleAt[req.PrevID]; ok {
				delete(d.agentSampleAt, req.PrevID)
				d.agentSampleAt[req.AgentID] = ts
			}
			log.Printf("[agent] 节点重置 ID: %s -> %s（任务引用与历史数据已迁移）", req.PrevID, req.AgentID)
		}
	}

	// 节点已被删除：只回执待执行指令（卸载），且永远不会重新注册
	if _, alive := d.Agents[req.AgentID]; !alive {
		removedTs := d.Removed[req.AgentID]
		cs := d.PopCommands(req.AgentID)
		if len(cs) > 0 {
			s.store.Unlock()
			return pollOutcome{Resp: common.PollResp{Commands: cs, ServerTS: now.UnixMilli()}}
		}
		if removedTs > 0 {
			// 全新安装（本机没有历史 id 文件）视为重新接入，清掉卸载记录后正常注册；
			// 只有沿用旧 id 的心跳才拒绝，避免卸载不彻底的节点自己"回魂"。
			if !req.Fresh {
				s.store.Unlock()
				log.Printf("[agent] 拒绝已卸载节点重新注册: %s (%s)", req.AgentID, toUTF8(req.Name))
				return pollOutcome{Code: 410, Err: "该节点已被卸载删除，拒绝重新注册"}
			}
			delete(d.Removed, req.AgentID)
			log.Printf("[agent] 已卸载节点以全新安装重新接入: %s (%s)", req.AgentID, toUTF8(req.Name))
		}
	}

	// 注册/更新节点
	agent, ok := d.Agents[req.AgentID]
	if !ok {
		agent = &common.Agent{ID: req.AgentID, FirstSeen: now}
		d.Agents[req.AgentID] = agent
		log.Printf("[agent] 新节点注册: %s (%s)", toUTF8(req.Name), toUTF8(req.Hostname))
	}
	// 节点名可能来自 GBK 终端（Windows CMD / 旧版 SSH 客户端），统一转成 UTF-8 再入库
	req.Name = toUTF8(req.Name)
	req.Hostname = toUTF8(req.Hostname)
	name := req.Name
	if agent.CustomName != "" {
		name = agent.CustomName
	}
	if name == "" {
		name = req.Hostname
	}
	agent.Name = name
	agent.Hostname = req.Hostname
	agent.Version = req.Version
	agent.OS = req.OS
	if req.Transport != "" {
		agent.Transport = req.Transport
	}
	agent.LastSeen = now
	agent.Online = true
	agent.HasMTR = req.HasMTR
	if req.SysInfo != nil {
		agent.SysInfo = req.SysInfo
		// 资源历史：心跳每 5 秒一次，主控按整分钟归并后落库，保留时长跟随监控数据设置。
		d.AppendAgentSample(req.AgentID, req.SysInfo, now)
	}
	agent.Addr = remoteAddr
	prevPublic := agent.PublicIP
	if host, _, err := net.SplitHostPort(remoteAddr); err == nil {
		if ip := net.ParseIP(host); ip != nil && ip.To4() == nil {
			// 通过 IPv6 接入：来源地址是 IPv6 出口，不能覆盖 IPv4 出口字段
			agent.PublicIP6 = host
			if req.AdvertiseIP == "" && req.LocalIPv6 == "" {
				agent.IP6 = host
			}
		} else {
			// 主控观测到的来源地址（经过 NAT 时即为节点公网出口，每次心跳跟随实际出口变化）
			agent.PublicIP = host
			// 旧版 Agent 不上报本机真实 IP 时，退回用观测来源作为节点 IP（保持兼容）
			if req.AdvertiseIP == "" && req.LocalIP == "" {
				agent.IP = host
			}
		}
	}
	// 节点 IP 显示真实地址：显式指定的宣告 IP 优先，其次 Agent 上报的本机
	// 真实网卡 IP（实际发出流量接口的地址），不再用主控观测到的来源地址
	if req.AdvertiseIP != "" {
		agent.IP = req.AdvertiseIP
	} else if req.LocalIP != "" {
		agent.IP = req.LocalIP
	}
	// IPv6：本机地址与公网出口（无 IPv6 的节点两个字段都为空，界面不展示）
	if req.LocalIPv6 != "" {
		agent.IP6 = req.LocalIPv6
	}
	if req.PublicIPv6 != "" && !isPrivateIP(req.PublicIPv6) {
		agent.PublicIP6 = req.PublicIPv6
	}
	if agent.IP6 != "" && agent.PublicIP6 == "" {
		agent.PublicIP6 = agent.IP6
	}
	// Agent 自行探测的公网出口 IP 更真实（观测来源为内网/环回时优先采用）
	if req.PublicIP != "" && !isPrivateIP(req.PublicIP) &&
		(agent.PublicIP == "" || isPrivateIP(agent.PublicIP) || agent.PublicIP == agent.IP) {
		agent.PublicIP = req.PublicIP
	}
	// 公网出口变化提示（每次心跳都会跟随实际出口，这里只做日志记录）
	if agent.PublicIP != prevPublic && prevPublic != "" &&
		!isPrivateIP(prevPublic) && agent.PublicIP != "" && !isPrivateIP(agent.PublicIP) {
		log.Printf("[agent] 节点 %s 公网出口变化: %s → %s", agent.Name, prevPublic, agent.PublicIP)
	}

	// 时钟仲裁：记录节点真实系统时钟偏差、处理校时回执，必要时下发校时指令。
	if req.SystemTS > 0 {
		agent.ClockOffsetMs = systemSkew.Milliseconds()
	} else if hasTimeBase {
		agent.ClockOffsetMs = clockSkew.Milliseconds()
	}
	for _, rep := range req.TimeSyncReports {
		agent.TimeSyncLastAt = time.UnixMilli(rep.At).Format("01-02 15:04:05")
		agent.TimeSyncLastOK = rep.OK
		agent.TimeSyncLastMsg = rep.Msg
		if rep.OK {
			agent.ClockOffsetMs = 0
		}
		log.Printf("[timesync] 节点 %s 校时回执: %s", agent.Name, rep.Msg)
	}
	if d.Settings.AgentTimeSyncEnabled &&
		(systemSkew > agentSyncThreshold || systemSkew < -agentSyncThreshold) &&
		now.Sub(agent.TimeSyncLastCmd) > 10*time.Minute {
		if addr, err := ntpServerAddr(d.Settings.TimeSyncServer, d.Settings.TimeSyncCustom); err == nil {
			d.PushCommand(req.AgentID, common.Command{ID: genID("cmd"), Type: "time_sync", NTPAddr: addr})
			s.pushCommandWS(req.AgentID, d.Commands[req.AgentID][len(d.Commands[req.AgentID])-1])
			agent.TimeSyncLastCmd = now
			log.Printf("[timesync] 节点 %s 系统时钟偏差 %dms，下发校时 %s", agent.Name, systemSkew.Milliseconds(), addr)
		}
	}

	// 处理拨测结果
	for _, res := range req.Results {
		task, ok := d.Tasks[res.TaskID]
		if !ok {
			continue
		}
		res.AgentID = req.AgentID
		res.TS = normalizeTS(res.TS)
		d.AppendResult(res)
		jobs = append(jobs, s.evaluateResult(d, task, agent, res)...)
	}

	// 处理 MTR 上报
	for i := range req.MTRs {
		mtr := req.MTRs[i]
		mtr.TS = normalizeTS(mtr.TS) // 与拨测结果统一时间基准
		// 手动立即采集会话：IncidentID 以 mjob: 开头，写入对应会话而非故障事件。
		if strings.HasPrefix(mtr.IncidentID, "mjob:") {
			if job := d.ManualMTRs[mtr.IncidentID]; job != nil {
				job.Results = append(job.Results, mtr)
			}
			continue
		}
		for _, inc := range d.Incidents {
			if inc.ID != mtr.IncidentID {
				continue
			}
			copyM := mtr
			if mtr.Direction == "reverse" {
				if inc.Reverse == nil {
					inc.Reverse = &copyM
				}
			} else {
				if inc.Forward == nil {
					inc.Forward = &copyM
				}
			}
		}
	}
	// 手动采集会话过期清理（超过 30 分钟），避免内存无限增长。
	for id, job := range d.ManualMTRs {
		if now.Sub(job.CreatedAt) > 30*time.Minute {
			delete(d.ManualMTRs, id)
		}
	}

	// 检查待发 MTR 汇总告警（双向齐了，或超时 3 分钟用已有数据）
	for _, inc := range d.Incidents {
		if !inc.Alerted || inc.MTRSent || inc.Forward == nil {
			continue
		}
		if inc.Reverse != nil || time.Since(inc.StartedAt) > 3*time.Minute {
			inc.MTRSent = true
			inc2 := inc
			jobs = append(jobs, func() { s.sendIncidentMTR(inc2) })
		}
	}

	// 组装任务下发
	for _, t := range d.Tasks {
		if !t.Enabled {
			continue
		}
		for _, src := range t.Sources {
			if src != req.AgentID {
				continue
			}
			ta := common.TaskAssignment{Task: *t}
			if ta.Task.LossThreshold <= 0 {
				ta.Task.LossThreshold = d.Settings.LossThreshold // 下发有效丢包阈值（任务未配置时用全局默认）
			}
			ta.PingCount = clampPingCount(d.Settings.PingCount) // 下发 Ping 快连包数（全局设置，默认 10）
			if resolved, _, _ := d.ResolveTargetForFamily(t.Target, req.AgentID, t.IPVersion); resolved != "" {
				ta.ResolvedTarget = resolved
				resp.Tasks = append(resp.Tasks, ta)
			}
		}
	}
	resp.Commands = d.PopCommands(req.AgentID)
	s.store.Unlock()

	resp.ServerTS = now.UnixMilli()
	return pollOutcome{Resp: resp, Jobs: jobs}
}

// handleServerTime 向 Agent 提供公开的主控时间，用于重启后校准心跳凭证时钟。
// 仅返回时间，不含任何业务数据；即使全站锁定也允许访问，避免节点因 RTC 偏差永久离线。
func (s *Server) handleServerTime(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		fail(w, 405, "method not allowed")
		return
	}
	writeJSON(w, 200, map[string]int64{"server_ts": time.Now().UnixMilli()})
}

func (s *Server) handlePoll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fail(w, 405, "method not allowed")
		return
	}
	var req common.PollReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, 400, "bad json: "+err.Error())
		return
	}
	out := s.applyPoll(&req, r.RemoteAddr, time.Now())
	if out.Code != 0 {
		fail(w, out.Code, out.Err)
		return
	}
	for _, j := range out.Jobs {
		go j()
	}
	writeJSON(w, 200, out.Resp)
}

// snapshotIncidentNames 在故障发生时冻结节点名/任务名/目标名与地址，供故障事件页展示"当时的名称"。
// 调用方需持有 store 锁。
func snapshotIncidentNames(d *Data, task *common.Task, agent *common.Agent, inc *common.Incident) {
	inc.AgentNameSnap = d.AgentName(agent.ID)
	if task != nil {
		inc.TaskNameSnap = task.Name
		inc.TargetNameSnap, inc.TargetIPSnap = task.Target, task.Target
		if addr, name, _ := d.ResolveTargetForFamily(task.Target, "", task.IPVersion); addr != "" {
			inc.TargetIPSnap = addr
			if name != "" {
				inc.TargetNameSnap = name
			}
		}
	}
	// 节点 IP 快照按任务地址族选：v6 任务取节点 IPv6，v4/自动沿用 IPv4 优先。
	if task != nil && common.NormalizeIPVersion(task.IPVersion) == common.IPVersionIPv6 {
		inc.AgentIPSnap = agent.IP6
		if inc.AgentIPSnap == "" {
			inc.AgentIPSnap = agent.PublicIP6
		}
	} else {
		inc.AgentIPSnap = agent.IP
		if inc.AgentIPSnap == "" {
			inc.AgentIPSnap = agent.PublicIP
		}
	}
	if inc.AgentIPSnap == "" {
		inc.AgentIPSnap = agent.Addr
	}
}

// evaluateResult 根据一次拨测结果更新告警状态，返回需要异步执行的告警任务。
// 调用方需持有 store 锁。
func (s *Server) evaluateResult(d *Data, task *common.Task, agent *common.Agent, res common.ProbeResult) []alertJob {
	key := task.ID + "|" + agent.ID
	fsState, ok := d.FailStates[key]
	if !ok {
		fsState = &FailState{}
		d.FailStates[key] = fsState
	}
	var jobs []alertJob
	targetName := res.Target

	if !res.OK {
		// >= 判定：中间任何一次结果丢失（队列满/上报失败）计数跳变时仍能触发告警
		if res.ConsecFails >= task.FailThreshold && !fsState.Alerted {
			inc := &common.Incident{
				ID:        genID("inc"),
				TaskID:    task.ID,
				AgentID:   agent.ID,
				StartedAt: time.Now(),
			}
			snapshotIncidentNames(d, task, agent, inc)
			d.AddIncident(inc)
			fsState.Alerted = true
			fsState.IncidentID = inc.ID
			pushIncidentMTR(d, task, agent, res.Target, inc, s.pushCommandWS)
			msg := fmt.Sprintf("拨测异常：**%s**\n节点 **%s** → 目标 **%s**（%s）连续 %d 次失败\n丢包 %.0f%% / 时延 %.1fms / %s",
				task.Name, agent.Name, targetName, task.Type, res.ConsecFails, res.LossPct, res.AvgMs, res.Detail)
			detail := "事件ID: " + inc.ID
			if task.Type == "ping" {
				detail = "正在采集双向 MTR 路径数据，采集完成后将补充推送。事件ID: " + inc.ID
			}
			jobs = append(jobs, func() {
				s.sendAlertTo("fail", task.Name, agent.Name, msg, detail, common.TaskAlertChannels(task.AlertChannels))
			})
		}
	} else if fsState.Alerted {
		if res.ConsecOK >= task.SuccessThreshold {
			fsState.Alerted = false
			if inc := s.findIncident(d, fsState.IncidentID); inc != nil && inc.ResolvedAt == nil {
				n := time.Now()
				inc.ResolvedAt = &n
			}
			msg := fmt.Sprintf("拨测恢复：**%s**\n节点 **%s** → 目标 **%s**（%s）已恢复正常\n时延 %.1fms",
				task.Name, agent.Name, targetName, task.Type, res.AvgMs)
			jobs = append(jobs, func() {
				s.sendAlertTo("recover", task.Name, agent.Name, msg, "", common.TaskAlertChannels(task.AlertChannels))
			})
		}
	}

	// 延迟阈值告警（独立状态，仅任务配置了 latency_ms 时生效）
	if task.LatencyMs > 0 && res.OK {
		if res.AvgMs > float64(task.LatencyMs) && !fsState.LatAlerted {
			fsState.LatAlerted = true
			msg := fmt.Sprintf("时延超阈值：**%s**\n节点 **%s** → 目标 **%s**（%s）\n当前时延 %.1fms 超过阈值 %dms",
				task.Name, agent.Name, targetName, task.Type, res.AvgMs, task.LatencyMs)
			jobs = append(jobs, func() {
				s.sendAlertTo("latency", task.Name, agent.Name, msg, "", common.TaskAlertChannels(task.AlertChannels))
			})
		} else if res.AvgMs <= float64(task.LatencyMs)*0.9 && fsState.LatAlerted {
			fsState.LatAlerted = false
			msg := fmt.Sprintf("时延恢复：**%s**\n节点 **%s** → 目标 **%s**（%s）\n当前时延 %.1fms 已低于阈值 %dms",
				task.Name, agent.Name, targetName, task.Type, res.AvgMs, task.LatencyMs)
			jobs = append(jobs, func() {
				s.sendAlertTo("recover", task.Name, agent.Name, msg, "", common.TaskAlertChannels(task.AlertChannels))
			})
		}
	}

	// SSL 证书剩余天数告警（https 任务配置了 ssl_warn_days 时生效）
	if task.SSLWarnDays > 0 && res.OK && res.SSLLeftDays > 0 {
		if res.SSLLeftDays <= task.SSLWarnDays && !fsState.SSLAlerted {
			fsState.SSLAlerted = true
			msg := fmt.Sprintf("证书即将过期：**%s**\n节点 **%s** → 目标 **%s**\nSSL 证书仅剩 %d 天（阈值 %d 天）",
				task.Name, agent.Name, targetName, res.SSLLeftDays, task.SSLWarnDays)
			jobs = append(jobs, func() {
				s.sendAlertTo("ssl", task.Name, agent.Name, msg, res.Extra, common.TaskAlertChannels(task.AlertChannels))
			})
		} else if res.SSLLeftDays > task.SSLWarnDays && fsState.SSLAlerted {
			fsState.SSLAlerted = false
			msg := fmt.Sprintf("证书已更新：**%s**\n节点 **%s** → 目标 **%s**\nSSL 证书剩余 %d 天",
				task.Name, agent.Name, targetName, res.SSLLeftDays)
			jobs = append(jobs, func() {
				s.sendAlertTo("recover", task.Name, agent.Name, msg, "", common.TaskAlertChannels(task.AlertChannels))
			})
		}
	}

	// 丢包率阈值判定：丢包超过 N% 判定异常，连续达标次数后抓取双向 MTR 并告警。
	// 任务级 loss_threshold 优先，未配置（0）时使用全局默认；全局也为 0 则不判定。
	lossTh := task.LossThreshold
	if lossTh <= 0 {
		lossTh = d.Settings.LossThreshold
	}
	if lossTh > 0 && res.OK && res.LossPct > float64(lossTh) {
		fsState.LossStreak++
		if fsState.LossStreak >= task.FailThreshold && !fsState.LossAlerted {
			fsState.LossAlerted = true
			inc := &common.Incident{
				ID:        genID("inc"),
				TaskID:    task.ID,
				AgentID:   agent.ID,
				StartedAt: time.Now(),
			}
			snapshotIncidentNames(d, task, agent, inc)
			d.AddIncident(inc)
			fsState.LossIncidentID = inc.ID
			pushIncidentMTR(d, task, agent, res.Target, inc, s.pushCommandWS)
			mtrHint := ""
			if task.Type == "ping" {
				mtrHint = "，正在采集双向 MTR 路径数据"
			}
			msg := fmt.Sprintf("丢包异常：**%s**\n节点 **%s** → 目标 **%s**（%s）丢包 %.0f%% 连续 %d 次超过阈值 %d%%\n时延 %.1fms%s",
				task.Name, agent.Name, targetName, task.Type, res.LossPct, fsState.LossStreak, lossTh, res.AvgMs, mtrHint)
			detail := "事件ID: " + inc.ID + "（丢包率超阈值触发）"
			if task.Type == "ping" {
				detail = "事件ID: " + inc.ID + "（丢包率超阈值触发，MTR 采集完成后补充推送）"
			}
			jobs = append(jobs, func() {
				s.sendAlertTo("loss", task.Name, agent.Name, msg, detail, common.TaskAlertChannels(task.AlertChannels))
			})
		}
	} else {
		if fsState.LossAlerted && res.OK && lossTh > 0 && res.LossPct <= float64(lossTh) {
			fsState.LossAlerted = false
			if inc := s.findIncident(d, fsState.LossIncidentID); inc != nil && inc.ResolvedAt == nil {
				n := time.Now()
				inc.ResolvedAt = &n
			}
			msg := fmt.Sprintf("丢包恢复：**%s**\n节点 **%s** → 目标 **%s**（%s）丢包 %.0f%% 已低于阈值 %d%%",
				task.Name, agent.Name, targetName, task.Type, res.LossPct, lossTh)
			jobs = append(jobs, func() {
				s.sendAlertTo("recover", task.Name, agent.Name, msg, "", common.TaskAlertChannels(task.AlertChannels))
			})
		}
		fsState.LossStreak = 0
	}
	return jobs
}

// pushIncidentMTR 为 Ping 任务事件下发双向 MTR 采集指令：去程（源→目标）+ 回程（目标→源，仅节点互拨）。
// 调用方需持有 store 锁。
func pushIncidentMTR(d *Data, task *common.Task, agent *common.Agent, target string, inc *common.Incident, pushWS ...func(string, common.Command)) {
	notify := func(id string, c common.Command) {
		for _, f := range pushWS {
			if f != nil {
				f(id, c)
			}
		}
	}
	// 仅 ICMP Ping 任务采集 MTR：MTR 基于 ICMP 路径探测，对 TCP 端口 / HTTP(S) / DNS 类故障无参考价值，
	// 且不少目标不响应 ICMP。非 Ping 任务不下发采集指令，也不产生「采集中」状态。
	if task == nil || task.Type != "ping" {
		return
	}
	// 去程 MTR：源节点 → 目标
	if agent.HasMTR {
		d.PushCommand(agent.ID, common.Command{
			ID: genID("cmd"), Type: "run_mtr", IncidentID: inc.ID,
			TaskID: task.ID, Target: target, Direction: "forward", IPVersion: task.IPVersion,
		})
		notify(agent.ID, d.Commands[agent.ID][len(d.Commands[agent.ID])-1])
	}
	// 回程 MTR：目标节点 → 源节点（仅节点互拨）
	if len(task.Target) > 5 && task.Target[:5] == "node:" {
		targetID := task.Target[5:]
		if ta, ok := d.Agents[targetID]; ok && ta.HasMTR {
			revAddr, usedPublic := pickReverseAddr(d, agent, task.IPVersion)
			inc.ReverseTarget = revAddr
			if usedPublic {
				inc.ReverseTarget += "（源节点为内网地址，已自动改用其公网出口）"
			}
			d.PushCommand(targetID, common.Command{
				ID: genID("cmd"), Type: "run_mtr", IncidentID: inc.ID,
				TaskID: task.ID, Target: revAddr, Direction: "reverse", IPVersion: task.IPVersion,
			})
			notify(targetID, d.Commands[targetID][len(d.Commands[targetID])-1])
		}
	}
}

// handleManualMTR 手动立即采集 MTR（任务列表操作列的「正向/反向/双向 MTR」按钮触发）。
//
//	POST /api/v1/mtr/manual  body {"task_id":"..","direction":"forward|reverse|both"}
//	    → {"job_id":"..","expected":N,"note":".."}，并向相关节点下发 run_mtr 指令。
//	GET  /api/v1/mtr/manual?job_id=..  → 返回采集会话（含已上报 results），供前端轮询。
//
// 复用现有 Command/MTRResult 链路：IncidentID 用 "mjob:" 前缀标记手动会话，
// Agent 无需任何改动，上报时在 handlePoll 中按前缀分流到会话而非故障事件。
func (s *Server) handleManualMTR(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		id := r.URL.Query().Get("job_id")
		s.store.Lock()
		defer s.store.Unlock()
		d := s.store.Data
		job := d.ManualMTRs[id]
		if job == nil {
			fail(w, 404, "采集会话不存在或已过期，请重新点击按钮发起采集")
			return
		}
		// 公网地址取值：按任务地址族选——v6 任务取 IPv6 公网出口/地址，v4/自动优先 IPv4 再 IPv6。
		// 仅当值为公网（非内网/环回）时附带，避免 v6 互拨详情却显示 v4 出口。
		pubOf := func(a *common.Agent) string {
			if a == nil {
				return ""
			}
			if common.NormalizeIPVersion(job.IPVersion) == common.IPVersionIPv6 {
				if a.PublicIP6 != "" && !isPrivateIP(a.PublicIP6) {
					return a.PublicIP6
				}
				if a.IP6 != "" && !isPrivateIP(a.IP6) && isIPv6Addr(a.IP6) {
					return a.IP6
				}
				return ""
			}
			if a.PublicIP != "" && !isPrivateIP(a.PublicIP) {
				return a.PublicIP
			}
			if a.PublicIP6 != "" && !isPrivateIP(a.PublicIP6) {
				return a.PublicIP6
			}
			return ""
		}
		view := &manualMTRJobView{
			ID: job.ID, TaskID: job.TaskID, TaskName: job.TaskName,
			Direction: job.Direction, Target: job.Target, Sources: job.Sources,
			CreatedAt: job.CreatedAt, Expected: job.Expected, Note: job.Note,
			Results: make([]manualMTRResultView, 0, len(job.Results)),
		}
		for _, mtr := range job.Results {
			rv := manualMTRResultView{MTRResult: mtr}
			// 执行采集节点：取节点名与公网出口。
			if a, ok := d.Agents[mtr.AgentID]; ok {
				rv.FromName = d.AgentName(mtr.AgentID)
				rv.FromPublic = pubOf(a)
			}
			// 目标节点：去程为 node: 目标；回程为源节点地址，反查对应节点。
			var targetAgent *common.Agent
			if strings.HasPrefix(job.Target, "node:") && mtr.Direction != "reverse" {
				targetAgent = d.Agents[strings.TrimPrefix(job.Target, "node:")]
			} else {
				for _, src := range job.Sources {
					if a, ok := d.Agents[src]; ok {
						rev, _ := pickReverseAddr(d, a, job.IPVersion)
						if rev != "" && rev == mtr.To {
							targetAgent = a
							break
						}
					}
				}
			}
			if targetAgent != nil {
				rv.ToName = d.AgentName(targetAgent.ID)
				rv.ToPublic = pubOf(targetAgent)
			}
			view.Results = append(view.Results, rv)
		}
		writeJSON(w, 200, view)
	case http.MethodPost:
		var req struct {
			TaskID    string `json:"task_id"`
			Direction string `json:"direction"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			fail(w, 400, "bad json: "+err.Error())
			return
		}
		if req.Direction != "forward" && req.Direction != "reverse" && req.Direction != "both" {
			fail(w, 400, "direction 须为 forward / reverse / both")
			return
		}
		s.store.Lock()
		defer s.store.Unlock()
		d := s.store.Data
		task, ok := d.Tasks[req.TaskID]
		if !ok {
			fail(w, 404, "任务不存在")
			return
		}
		jobID := "mjob:" + genID("m")
		job := &ManualMTRJob{
			ID:        jobID,
			TaskID:    task.ID,
			TaskName:  task.Name,
			Direction: req.Direction,
			Target:    task.Target,
			IPVersion: task.IPVersion,
			Sources:   append([]string(nil), task.Sources...),
			CreatedAt: time.Now(),
			Results:   []common.MTRResult{},
		}
		notes := []string{}
		// 正向：每个具备 MTR 能力的源节点 → 目标解析地址。
		if req.Direction == "forward" || req.Direction == "both" {
			for _, src := range task.Sources {
				a, exists := d.Agents[src]
				if !exists || !a.HasMTR {
					continue
				}
				resolved, _, _ := d.ResolveTargetForFamily(task.Target, src, task.IPVersion)
				if resolved == "" {
					continue
				}
				d.PushCommand(src, common.Command{
					ID: genID("cmd"), Type: "run_mtr", IncidentID: jobID,
					TaskID: task.ID, Target: resolved, Direction: "forward", IPVersion: task.IPVersion,
				})
				s.pushCommandWS(src, d.Commands[src][len(d.Commands[src])-1])
				job.Expected++
			}
			if job.Expected == 0 {
				notes = append(notes, "无可用源节点（节点离线或不支持 MTR）")
			}
		}
		// 反向：仅 node: 互拨任务有意义，目标节点 → 各源节点地址。
		if req.Direction == "reverse" || req.Direction == "both" {
			if len(task.Target) > 5 && task.Target[:5] == "node:" {
				targetID := task.Target[5:]
				ta, exists := d.Agents[targetID]
				if exists && ta.HasMTR {
					for _, src := range task.Sources {
						sa, srcExists := d.Agents[src]
						if !srcExists {
							continue
						}
						revAddr, _ := pickReverseAddr(d, sa, task.IPVersion)
						if revAddr == "" {
							continue
						}
						d.PushCommand(targetID, common.Command{
							ID: genID("cmd"), Type: "run_mtr", IncidentID: jobID,
							TaskID: task.ID, Target: revAddr, Direction: "reverse", IPVersion: task.IPVersion,
						})
						s.pushCommandWS(targetID, d.Commands[targetID][len(d.Commands[targetID])-1])
						job.Expected++
					}
				} else {
					notes = append(notes, "目标节点不支持或未安装 MTR，无回程采集")
				}
			} else {
				notes = append(notes, "目标为外部地址，无法从目标节点发起回程采集")
			}
		}
		job.Note = strings.Join(notes, "；")
		d.ManualMTRs[jobID] = job
		writeJSON(w, 200, map[string]any{
			"job_id": jobID, "expected": job.Expected, "note": job.Note,
		})
	default:
		fail(w, 405, "method not allowed")
	}
}

// pickReverseAddr 选择回程 MTR 的探测地址。
// 源节点上报内网地址（NAT 后）且回程公网探测开启（节点级设置优先，否则用全局开关）时，
// 改用主控观测到的公网出口地址。调用方需持有 store 锁。返回 (地址, 是否使用了公网地址)。
func pickReverseAddr(d *Data, agent *common.Agent, ipVersion string) (string, bool) {
	enabled := d.Settings.ReversePublic
	if agent.ReversePublic != nil {
		enabled = *agent.ReversePublic
	}
	family := common.NormalizeIPVersion(ipVersion)
	// 按任务地址族选回程地址：v6 任务只取节点 IPv6，v4 任务只取 IPv4；
	// 自动模式沿用旧的 IPv4 优先、IPv6-only 回退策略。
	ip := ""
	switch family {
	case common.IPVersionIPv6:
		ip = agent.IP6
	case common.IPVersionIPv4:
		ip = agent.IP
	default:
		ip = agent.IP
		if ip == "" {
			ip = agent.IP6
		}
	}
	if ip == "" {
		return "", false
	}
	if !isIPv6Addr(ip) {
		family = common.IPVersionIPv4 // 兜底：确保选公网出口时地址族与 ip 一致
	} else {
		family = common.IPVersionIPv6
	}
	if enabled && isPrivateIP(ip) {
		if pub := pickPublicIP(agent, family, ip); pub != "" && !isPrivateIP(pub) {
			return pub, true
		}
	}
	return ip, false
}

// isPrivateIP 判断是否为内网/环回/链路本地地址。
func isPrivateIP(s string) bool {
	ip := net.ParseIP(strings.TrimSpace(s))
	if ip == nil {
		return false
	}
	if v4 := ip.To4(); v4 != nil && v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
		return true // CGNAT 100.64/10（运营商 NAT 后，与 Agent 判定口径一致）
	}
	return ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast()
}

// nodeIPDesc 返回节点 IP 描述：节点 IP 为内网地址时，附带其公网出口，
// 便于在报警/通知中直接从公网定位或登录该节点（内网 IP 无法直接访问）。
func nodeIPDesc(a *common.Agent) string {
	if a == nil {
		return "-"
	}
	ip := a.IP
	if ip == "" {
		ip = a.IP6
	}
	if ip == "" {
		ip = a.PublicIP
	}
	if ip == "" {
		ip = a.PublicIP6
	}
	if ip == "" {
		return "-"
	}
	family := common.IPVersionIPv4
	if isIPv6Addr(ip) {
		family = common.IPVersionIPv6
	}
	if isPrivateIP(ip) {
		if pub := pickPublicIP(a, family, ip); pub != "" && !isPrivateIP(pub) {
			return fmt.Sprintf("%s（公网出口：%s）", ip, pub)
		}
	}
	return ip
}

func (s *Server) findIncident(d *Data, id string) *common.Incident {
	for _, inc := range d.Incidents {
		if inc.ID == id {
			return inc
		}
	}
	return nil
}

// sendIncidentMTR 双向 MTR 齐备后推送路径详情。
func (s *Server) sendIncidentMTR(inc *common.Incident) {
	s.store.Lock()
	task := s.store.Data.Tasks[inc.TaskID]
	taskName := "未知任务"
	var taskChannels []string
	if task != nil {
		taskName = task.Name
		taskChannels = task.AlertChannels
	}
	agentName := s.store.Data.AgentName(inc.AgentID)
	s.store.Unlock()

	var b strings.Builder
	fmt.Fprintf(&b, "故障事件 %s（任务 **%s** / 节点 %s）双向 MTR 采集结果：", inc.ID, taskName, agentName)
	if inc.Forward != nil {
		b.WriteString("\n**去程 MTR**\n```\n" + inc.Forward.Raw + "\n```")
	}
	if inc.Reverse != nil {
		b.WriteString("\n**回程 MTR**\n```\n" + inc.Reverse.Raw + "\n```")
	}
	s.sendAlertTo("info", taskName, agentName, b.String(), "", common.TaskAlertChannels(taskChannels))
}

// ---------- Web API ----------

// overviewHist 总览接口每个 任务+节点 随身携带的最近采样条数。
// 心跳条固定 30 格、悬停最近采样详情也只需这 30 个点，更长的历史请走 /api/v1/task-history。
const overviewHist = 30

// writeJSONGzip 大数据量响应：浏览器支持时 gzip 压缩传输，降低网络往返时间。
// 调用方必须先释放 store 锁，避免慢客户端把心跳写入一起卡住。
func writeJSONGzip(w http.ResponseWriter, r *http.Request, code int, v any) {
	if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		if gz, err := gzip.NewWriterLevel(w, gzip.BestSpeed); err == nil {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Vary", "Accept-Encoding")
			w.WriteHeader(code)
			_ = json.NewEncoder(gz).Encode(v)
			_ = gz.Close()
			return
		}
	}
	writeJSON(w, code, v)
}

// writeOverviewJSON 总览响应走统一的 gzip 路径。
func writeOverviewJSON(w http.ResponseWriter, r *http.Request, ov *common.Overview) {
	writeJSONGzip(w, r, http.StatusOK, ov)
}

// handleTaskHistory 单个 任务+节点 的完整拨测历史（最多 maxResultsPerKey 条），
// 供大图详情按查看时段渲染长周期数据。
func (s *Server) handleTaskHistory(w http.ResponseWriter, r *http.Request) {
	taskID := r.URL.Query().Get("task_id")
	agentID := r.URL.Query().Get("agent_id")
	if taskID == "" || agentID == "" {
		fail(w, 400, "task_id 与 agent_id 必填")
		return
	}
	s.store.Lock()
	rs := s.store.Data.Results[taskID+"|"+agentID]
	pts := make([]common.ProbePoint, 0, len(rs))
	for _, rr := range rs {
		pts = append(pts, common.ProbePoint{OK: rr.OK, Ms: rr.AvgMs, Loss: rr.LossPct, TS: rr.TS.UnixMilli(), SSL: rr.SSLLeftDays, Extra: rr.Extra, ResolvedIP: rr.ResolvedIP, PingCount: rr.PingCount})
	}
	s.store.Unlock()
	writeJSON(w, 200, map[string]any{"task_id": taskID, "agent_id": agentID, "points": pts})
}

// handleAgentHistory 单个节点的资源历史（CPU / 内存 / 网络 / 磁盘 IO）。
func (s *Server) handleAgentHistory(w http.ResponseWriter, r *http.Request) {
	agentID := r.URL.Query().Get("agent_id")
	if agentID == "" {
		fail(w, 400, "agent_id 必填")
		return
	}
	q := r.URL.Query()
	parse := func(k string) int64 {
		v, _ := strconv.ParseInt(q.Get(k), 10, 64)
		if v < 0 {
			return 0
		}
		return v
	}
	from, to := parse("from"), parse("to")
	limit := int(parse("limit"))
	if limit <= 0 || limit > 5000 {
		limit = 1800 // 默认最多返回 1800 点，前端再按宽度抽样
	}
	samples, err := s.store.QueryAgentSamples(agentID, from, to, limit)
	if err != nil {
		fail(w, 500, "查询节点历史失败: "+err.Error())
		return
	}
	if samples == nil {
		samples = []common.AgentSample{}
	}
	// 以最新样本出现的网卡 / 磁盘为准裁剪历史序列：Agent 升级剔除虚拟网卡后，
	// 旧样本里遗留的「网卡-XXXXXXXX」等虚拟设备不再返回，图例立即干净；
	// 已拔除的磁盘 / 临时接口同理。每 5 秒采样、保留期可达数天，全量过滤成本低（≤1800 点）。
	if len(samples) > 0 {
		cur := map[string]bool{}
		for _, v := range samples[len(samples)-1].NetIfs {
			cur["n:"+v.Name] = true
		}
		for _, v := range samples[len(samples)-1].Disks {
			cur["d:"+v.Name] = true
		}
		for _, v := range samples[len(samples)-1].DiskUsage {
			cur["u:"+v.Name] = true
		}
		if len(cur) > 0 {
			for i := range samples {
				ni := samples[i].NetIfs[:0:0]
				for _, v := range samples[i].NetIfs {
					if cur["n:"+v.Name] {
						ni = append(ni, v)
					}
				}
				samples[i].NetIfs = ni
				di := samples[i].Disks[:0:0]
				for _, v := range samples[i].Disks {
					if cur["d:"+v.Name] {
						di = append(di, v)
					}
				}
				samples[i].Disks = di
				du := samples[i].DiskUsage[:0:0]
				for _, v := range samples[i].DiskUsage {
					if cur["u:"+v.Name] {
						du = append(du, v)
					}
				}
				samples[i].DiskUsage = du
			}
		}
	}
	s.store.Lock()
	days := s.store.Data.Settings.RetentionDays
	s.store.Unlock()
	writeJSONGzip(w, r, 200, map[string]any{
		"agent_id":       agentID,
		"samples":        samples,
		"retention_days": days,
	})
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	s.store.Lock()
	d := s.store.Data

	ov := common.Overview{
		Agents:     []common.Agent{},
		Tasks:      []common.TaskView{},
		Alerts:     []common.Alert{},
		ServerTime: time.Now().UnixMilli(), // 统一时间基准：前端不得用本地 Date.now() 对齐服务器时间戳
		Removed:    len(d.Removed),
		Setting: common.SettingsMasked{
			Token:         maskToken(d.Settings.Token),
			WebhookURL:    d.Settings.WebhookURL,
			SystemName:    d.Settings.SystemName,
			AdminUser:     s.cfg.User(),
			DefaultPass:   s.cfg.PasswordIsDefault(),
			ConfigPath:    UIPath(s.cfg.Path()),
			AdminInConfig: true,
			MasterVersion: common.Version,
		},
	}

	ids := make([]string, 0, len(d.Agents))
	for id := range d.Agents {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		a := d.Agents[id]
		a.Online = time.Since(a.LastSeen) < 40*time.Second
		ov.Agents = append(ov.Agents, *a)
	}

	taskIDs := make([]string, 0, len(d.Tasks))
	for id := range d.Tasks {
		taskIDs = append(taskIDs, id)
	}
	sort.Strings(taskIDs)
	for _, id := range taskIDs {
		t := d.Tasks[id]
		tv := common.TaskView{Task: *t, History: map[string][]common.ProbePoint{}}
		// 解锁后还要序列化，Sources 可能与节点下线时的原地裁剪共享底层数组，独立拷贝一份。
		tv.Task.Sources = append([]string(nil), t.Sources...)
		resolved, name, usedPublic := d.ResolveTargetForFamily(t.Target, "", t.IPVersion)
		if resolved != "" {
			if len(t.Target) > 5 && t.Target[:5] == "node:" {
				if usedPublic {
					tv.Resolved = name + " (公网出口 " + resolved + ")"
				} else {
					tv.Resolved = name + " (" + resolved + ")"
				}
			} else {
				tv.Resolved = resolved
			}
		} else {
			tv.Resolved = name + " (未上线)"
		}
		// 被删节点 ID 快照：优先用任务自身的稳定记录，d.Removed 作为存量数据兜底。
		deletedIDs := map[string]bool{}
		for _, id := range t.DeletedNodeIDs {
			deletedIDs[id] = true
		}
		// 存量任务兜底：旧版本删除节点时只写了 IssueNodeDeleted（名字快照），
		// 没有 DeletedNodeIDs。删除时节点若已不在 Agents 里，名字快照存的就是 ID。
		// 把这些名字/ID 也视为被删标记，确保升级后老任务的胶囊同样能显示「节点已删除」。
		deletedNames := map[string]bool{}
		for _, n := range t.IssueNodeDeleted {
			deletedNames[n] = true
		}
		for _, src := range t.Sources {
			key := t.ID + "|" + src
			agentName := d.AgentName(src)
			ps := common.ProbeStatus{AgentID: src, Agent: agentName, OK: true, HasData: false}
			// 被删节点仍保留在任务 Sources 里占位，前端据此在对应时延胶囊上标记异常。
			// 判定优先级：任务里的 ID 快照 > d.Removed 卸载记录 > IssueNodeDeleted 名字快照
			//（存量兜底）> 节点不在 Agents 表（终极兜底：在线/离线节点都保留在 Agents 里，
			// 只有被删除的节点才会消失；此时 AgentName 返回原始 ID，正好与截图现象吻合）。
			_, inRemoved := d.Removed[src]
			_, alive := d.Agents[src]
			ps.NodeDeleted = deletedIDs[src] || inRemoved || deletedNames[src] || deletedNames[agentName] || !alive
			if fsState, ok := d.FailStates[key]; ok {
				ps.Alerting = fsState.Alerted
			}
			if rs, ok := d.Results[key]; ok && len(rs) > 0 {
				last := rs[len(rs)-1]
				ps.OK = last.OK
				ps.LossPct = last.LossPct
				ps.AvgMs = last.AvgMs
				ps.LastTS = last.TS.Format("01-02 15:04:05")
				ps.HasData = true
				// 该节点最近一次上报的实际探测 IP；旧版 Agent 可能缺失，向前回溯最近一条有效值。
				// 只在最近一小段窗口内回溯：更早的值界面上不会展示，全量扫描在任务多时白白耗时。
				ps.ResolvedIP = last.ResolvedIP
				if ps.ResolvedIP == "" {
					lo := len(rs) - 1 - overviewHist*2
					if lo < 0 {
						lo = 0
					}
					for i := len(rs) - 2; i >= lo; i-- {
						if rs[i].ResolvedIP != "" {
							ps.ResolvedIP = rs[i].ResolvedIP
							break
						}
					}
				}
				// 只构造最近 overviewHist 条：历史缓存最多 2880 条，
				// 先全量复制再截断会让任务多时每次刷新都产生数十万次分配。
				start := len(rs) - overviewHist
				if start < 0 {
					start = 0
				}
				hist := make([]common.ProbePoint, 0, len(rs)-start)
				for _, rr := range rs[start:] {
					hist = append(hist, common.ProbePoint{OK: rr.OK, Ms: rr.AvgMs, Loss: rr.LossPct, TS: rr.TS.UnixMilli(), SSL: rr.SSLLeftDays, Extra: rr.Extra, ResolvedIP: rr.ResolvedIP, PingCount: rr.PingCount})
				}
				tv.History[src] = hist
			}
			tv.Probes = append(tv.Probes, ps)
		}
		ov.Tasks = append(ov.Tasks, tv)
	}
	// 只复制前端要展示的 50 条，避免告警积累后每次刷新都全量拷贝。
	alertN := len(d.Alerts)
	if alertN > 50 {
		alertN = 50
	}
	ov.Alerts = append(ov.Alerts, d.Alerts[:alertN]...)

	// 先解锁再序列化：总览 JSON 体积大，若客户端接收慢，不能让心跳写入一起排队。
	s.store.Unlock()
	writeOverviewJSON(w, r, &ov)
}

func maskToken(t string) string {
	if len(t) <= 8 {
		return "****"
	}
	return t[:4] + "****" + t[len(t)-4:]
}

func (s *Server) handleTasks(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.store.Lock()
		tasks := make([]*common.Task, 0, len(s.store.Data.Tasks))
		for _, t := range s.store.Data.Tasks {
			tasks = append(tasks, t)
		}
		s.store.Unlock()
		sort.Slice(tasks, func(i, j int) bool { return tasks[i].Name < tasks[j].Name })
		writeJSON(w, 200, tasks)
	case http.MethodDelete:
		ids := batchIDs(r)
		s.store.Lock()
		for _, id := range ids {
			delete(s.store.Data.Tasks, id)
			s.purgeTaskState(s.store.Data, id)
		}
		s.store.Unlock()
		log.Printf("[task] 删除拨测任务 %d 个（来源 IP %s）", len(ids), clientIP(r))
		writeJSON(w, 200, map[string]any{"ok": "1", "deleted": len(ids)})
	case http.MethodPost:
		// 批量操作：/api/v1/tasks/batch {"action":"delete|enable|disable|patch","ids":[...]}
		// patch 附带 fields：仅提交的字段会被修改（指针区分「未提交」与「设为 0」）
		if strings.HasSuffix(r.URL.Path, "/batch") {
			var req struct {
				Action string          `json:"action"`
				IDs    json.RawMessage `json:"ids"`
				Fields *struct {
					Interval    *int     `json:"interval"`     // 拨测间隔（秒）
					Latency     *int     `json:"latency"`      // 延迟阈值（ms）
					Loss        *int     `json:"loss"`         // 丢包率阈值（%）
					SSL         *int     `json:"ssl"`          // SSL 剩余告警（天）
					Fail        *int     `json:"fail"`         // 连续失败 N 次告警
					Ok          *int     `json:"ok"`           // 连续成功 N 次恢复
					SetChannels *bool    `json:"set_channels"` // true=用 channels 覆盖推送渠道
					Channels    []string `json:"channels"`
					SetGroup    *bool    `json:"set_group"` // true=用 group 覆盖标签（空串=清除标签）
					Group       string   `json:"group"`
				} `json:"fields"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				fail(w, 400, "bad json: "+err.Error())
				return
			}
			// 兼容 "id1,id2"、["id1","id2"] 与 ["id1,id2"] 三种传参
			var reqIDs []string
			var one string
			if err := json.Unmarshal(req.IDs, &reqIDs); err != nil {
				reqIDs = nil
				if err2 := json.Unmarshal(req.IDs, &one); err2 != nil {
					fail(w, 400, "bad ids")
					return
				}
				reqIDs = []string{one}
			}
			if len(parseIDList(reqIDs)) == 0 {
				fail(w, 400, "未选择任务")
				return
			}
			ids := parseIDList(reqIDs)
			if req.Action == "patch" && req.Fields == nil {
				fail(w, 400, "缺少要批量设置的参数（fields）")
				return
			}
			s.store.Lock()
			n := 0
			for _, id := range ids {
				switch req.Action {
				case "delete":
					if _, ok := s.store.Data.Tasks[id]; ok {
						delete(s.store.Data.Tasks, id)
						s.purgeTaskState(s.store.Data, id)
						n++
					}
				case "enable":
					if t, ok := s.store.Data.Tasks[id]; ok {
						t.Enabled = true
						n++
					}
				case "disable":
					if t, ok := s.store.Data.Tasks[id]; ok {
						t.Enabled = false
						n++
					}
				case "patch":
					// 批量设置：只覆盖显式提交的字段；0 的语义与单任务编辑一致
					// （间隔/失败/恢复次数 0=跟随全局默认；延迟/丢包/SSL 0=不检测不判定）
					if t, ok := s.store.Data.Tasks[id]; ok {
						f := req.Fields
						if f.Interval != nil {
							if *f.Interval < 5 {
								t.IntervalSec = clampInterval(s.store.Data.Settings.DefaultInterval)
							} else {
								t.IntervalSec = *f.Interval
							}
						}
						if f.Latency != nil {
							if *f.Latency < 0 {
								t.LatencyMs = 0
							} else {
								t.LatencyMs = *f.Latency
							}
						}
						if f.Loss != nil {
							if *f.Loss < 0 {
								t.LossThreshold = 0
							} else {
								t.LossThreshold = *f.Loss
							}
						}
						if f.SSL != nil {
							if *f.SSL < 0 {
								t.SSLWarnDays = 0
							} else {
								t.SSLWarnDays = *f.SSL
							}
						}
						if f.Fail != nil {
							if *f.Fail < 1 {
								t.FailThreshold = clampCount(s.store.Data.Settings.DefaultFail, 3)
							} else {
								t.FailThreshold = *f.Fail
							}
						}
						if f.Ok != nil {
							if *f.Ok < 1 {
								t.SuccessThreshold = clampCount(s.store.Data.Settings.DefaultOK, 2)
							} else {
								t.SuccessThreshold = *f.Ok
							}
						}
						if f.SetChannels != nil && *f.SetChannels {
							t.AlertChannels = common.NormalizeAlertChannels(f.Channels) // 空切片=不推送任何告警
						}
						if f.SetGroup != nil && *f.SetGroup {
							g := strings.TrimSpace(f.Group)
							if g != "" {
								g = toUTF8(g)
								if runes := []rune(g); len(runes) > 32 {
									g = string(runes[:32])
								}
							}
							t.Group = g // 空=清除标签
						}
						n++
					}
				default:
					s.store.Unlock()
					fail(w, 400, "未知操作: "+req.Action)
					return
				}
			}
			s.store.Unlock()
			if req.Action == "patch" {
				log.Printf("[task] 批量设置拨测任务参数：影响 %d 个（来源 IP %s）", n, clientIP(r))
			} else {
				log.Printf("[task] 批量%s拨测任务：影响 %d 个（来源 IP %s）",
					map[string]string{"delete": "删除", "enable": "启用", "disable": "停用"}[req.Action], n, clientIP(r))
			}
			writeJSON(w, 200, map[string]any{"ok": "1", "affected": n})
			return
		}
		var t common.Task
		if err := json.NewDecoder(r.Body).Decode(&t); err != nil {
			fail(w, 400, "bad json: "+err.Error())
			return
		}
		if err := s.saveTask(&t); err != nil {
			fail(w, 400, err.Error())
			return
		}
		log.Printf("[task] 保存拨测任务「%s」类型=%s 目标=%s（来源 IP %s）", t.Name, t.Type, t.Target, clientIP(r))
		writeJSON(w, 200, t)
	default:
		fail(w, 405, "method not allowed")
	}
}

// batchIDs 从查询参数提取批量 ID（支持 id 与 ids，逗号分隔）。
func batchIDs(r *http.Request) []string {
	var ids []string
	for _, k := range []string{"id", "ids"} {
		for _, v := range r.URL.Query()[k] {
			for _, p := range strings.Split(v, ",") {
				if p = strings.TrimSpace(p); p != "" {
					ids = append(ids, p)
				}
			}
		}
	}
	return ids
}

// parseIDList 拆分 ["id1,id2"] / ["id1","id2"] 形式的 ID 列表。
func parseIDList(in []string) []string {
	var ids []string
	for _, v := range in {
		for _, p := range strings.Split(v, ",") {
			if p = strings.TrimSpace(p); p != "" {
				ids = append(ids, p)
			}
		}
	}
	return ids
}

// purgeTaskState 清理任务相关的状态数据（失败状态、结果缓存）。
func (s *Server) purgeTaskState(d *Data, taskID string) {
	for k := range d.FailStates {
		if len(k) > len(taskID)+1 && k[:len(taskID)+1] == taskID+"|" {
			delete(d.FailStates, k)
		}
	}
	for k := range d.Results {
		if len(k) > len(taskID)+1 && k[:len(taskID)+1] == taskID+"|" {
			delete(d.Results, k)
		}
	}
}

func (s *Server) saveTask(t *common.Task) error {
	if strings.TrimSpace(t.Name) == "" {
		return fmt.Errorf("任务名称不能为空")
	}
	if t.Type != "ping" && t.Type != "tcp" && t.Type != "http" && t.Type != "dns" {
		return fmt.Errorf("任务类型必须是 ping/tcp/http/dns")
	}
	if strings.TrimSpace(t.Target) == "" {
		return fmt.Errorf("拨测目标不能为空")
	}
	t.IPVersion = common.NormalizeIPVersion(t.IPVersion)
	// 任务标签：编辑表单必须回显，否则一次编辑就会把标签清空
	t.Group = strings.TrimSpace(t.Group)
	if t.Group != "" {
		t.Group = toUTF8(t.Group)
		if runes := []rune(t.Group); len(runes) > 32 {
			t.Group = string(runes[:32])
		}
	}
	// 目标别名：仅大屏飞线终点节点名称使用，其它界面仍显示真实 target；最多 32 字。
	t.TargetAlias = strings.TrimSpace(t.TargetAlias)
	if t.TargetAlias != "" {
		t.TargetAlias = toUTF8(t.TargetAlias)
		if runes := []rune(t.TargetAlias); len(runes) > 32 {
			t.TargetAlias = string(runes[:32])
		}
	}
	// 任务告警渠道（多选，过滤非法值并去重；空=所有已启用渠道）
	t.AlertChannels = common.NormalizeAlertChannels(t.AlertChannels)
	// 剔除"自己测自己"：目标为 node:X 时，X 不能作为自己的执行节点。
	// 从执行节点中去掉 X；若去掉后无执行节点，则拒绝该任务。
	if strings.HasPrefix(t.Target, "node:") {
		self := strings.TrimPrefix(t.Target, "node:")
		kept := t.Sources[:0]
		for _, sid := range t.Sources {
			if sid != self {
				kept = append(kept, sid)
			}
		}
		t.Sources = kept
	}
	if len(t.Sources) == 0 {
		return fmt.Errorf("执行节点不能拨测自身，请改选其他执行节点或目标")
	}
	if t.IntervalSec < 5 {
		t.IntervalSec = 0 // 用全局默认间隔
	}
	if t.FailThreshold < 1 {
		t.FailThreshold = 0 // 用全局默认
	}
	if t.SuccessThreshold < 1 {
		t.SuccessThreshold = 0 // 用全局默认
	}
	if (t.Type == "tcp" || t.Type == "http") && t.Port == 0 {
		if t.Type == "http" {
			t.Port = 80
		} else {
			return fmt.Errorf("tcp 拨测必须填写端口")
		}
	}
	s.store.Lock()
	if t.IntervalSec == 0 {
		t.IntervalSec = clampInterval(s.store.Data.Settings.DefaultInterval)
	}
	if t.FailThreshold < 1 {
		t.FailThreshold = clampCount(s.store.Data.Settings.DefaultFail, 3)
	}
	if t.SuccessThreshold < 1 {
		t.SuccessThreshold = clampCount(s.store.Data.Settings.DefaultOK, 2)
	}
	if t.LatencyMs < 0 {
		t.LatencyMs = 0
	}
	if t.SSLWarnDays < 0 {
		t.SSLWarnDays = 0
	}
	if t.LossThreshold < 0 {
		t.LossThreshold = 0
	}
	if t.ID == "" {
		t.ID = genID("t")
		t.CreatedAt = time.Now()
	}
	t.Enabled = true
	s.store.Data.Tasks[t.ID] = t
	s.store.Unlock()
	return nil
}

type incidentView struct {
	common.Incident
	TaskName        string `json:"task_name"`
	AgentName       string `json:"agent_name"`
	AgentIP         string `json:"agent_ip"`    // 执行节点地址（用于 MTR 详情展示）
	AgentIP6        string `json:"agent_ip6"`   // 执行节点 IPv6（v6 任务详情展示用）
	IPVersion       string `json:"ip_version"`  // 任务地址族（前端据 IPVersion 选展示 v4/v6）
	TargetName      string `json:"target_name"` // 目标展示名（节点名或原始地址）
	TargetIP        string `json:"target_ip"`   // 目标解析后的 IP / 地址
	ForwardRaw      string `json:"forward_raw"`
	ReverseRaw      string `json:"reverse_raw"`
	ReverseExpected bool   `json:"reverse_expected"` // 目标为节点时应有回程 MTR
	MTRApplicable   bool   `json:"mtr_applicable"`   // 仅 Ping 任务采集 MTR
}

// handleApplyDefaults 将全局默认的拨测间隔与延迟阈值应用到所有任务（任务级仍可单独修改）。
func (s *Server) handleApplyDefaults(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fail(w, 405, "method not allowed")
		return
	}
	s.store.Lock()
	n := 0
	interval := clampInterval(s.store.Data.Settings.DefaultInterval)
	latency := clampLatency(s.store.Data.Settings.DefaultLatency)
	for _, t := range s.store.Data.Tasks {
		t.IntervalSec = interval
		t.LatencyMs = latency
		n++
	}
	s.store.Unlock()
	writeJSON(w, 200, map[string]any{"ok": "1", "count": n})
}

// meshTaskName 生成互拨任务名。IPv6 任务带 " v6" 后缀，与 IPv4/自动任务区分，
// 避免两者同名时 handleMesh 按名称去重而互相覆盖。
func meshTaskName(nameA, nameB, ipVersion string) string {
	name := "互拨 " + nameA + "→" + nameB
	if common.NormalizeIPVersion(ipVersion) == common.IPVersionIPv6 {
		name += " v6"
	}
	return name
}

// handleMesh 一键全网互拨：为所有节点的每个有序对 (A→B) 创建互拨任务。
// Ping 任务故障时自动触发双向 MTR（去程由源节点采集，回程由目标节点采集）。
func (s *Server) handleMesh(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fail(w, 405, "method not allowed")
		return
	}
	var req struct {
		Type             string   `json:"type"`
		IPVersion        string   `json:"ip_version"`
		Port             int      `json:"port"`
		Path             string   `json:"path"`
		IntervalSec      int      `json:"interval_sec"`
		FailThreshold    int      `json:"fail_threshold"`
		SuccessThreshold int      `json:"success_threshold"`
		AlertChannels    []string `json:"alert_channels"` // 告警推送渠道（空=这批互拨任务不推送告警）
		Sources          []string `json:"sources"`        // 参与互拨的节点（空=全部在线节点）
		Group            string   `json:"group"`          // 标签（空=无标签）
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, 400, "bad json: "+err.Error())
		return
	}
	req.IPVersion = common.NormalizeIPVersion(req.IPVersion)
	if req.Type != "ping" && req.Type != "tcp" && req.Type != "http" {
		req.Type = "ping"
	}
	if req.IntervalSec < 5 {
		req.IntervalSec = 0 // 用全局默认间隔
	}
	if req.FailThreshold < 1 {
		req.FailThreshold = 0 // 用全局默认
	}
	if req.SuccessThreshold < 1 {
		req.SuccessThreshold = 0 // 用全局默认
	}

	s.store.Lock()
	d := s.store.Data
	if req.IntervalSec < 5 {
		req.IntervalSec = clampInterval(d.Settings.DefaultInterval)
	}
	if req.FailThreshold < 1 {
		req.FailThreshold = clampCount(d.Settings.DefaultFail, 3)
	}
	if req.SuccessThreshold < 1 {
		req.SuccessThreshold = clampCount(d.Settings.DefaultOK, 2)
	}
	// 未选择参与节点 = 0 个节点，不创建任何互拨任务（不再默认取全部）
	ids := make([]string, 0, len(d.Agents))
	if len(req.Sources) > 0 {
		for id := range d.Agents {
			for _, want := range req.Sources {
				if want == id {
					ids = append(ids, id)
					break
				}
			}
		}
	}
	sort.Strings(ids)
	created, updated := 0, 0
	// 先更新已有互拨任务的配置（按名称匹配），避免重复
	existing := map[string]*common.Task{}
	for _, t := range d.Tasks {
		existing[t.Name] = t
	}
	for _, a := range ids {
		for _, b := range ids {
			if a == b {
				continue
			}
			nameA, nameB := d.AgentName(a), d.AgentName(b)
			name := meshTaskName(nameA, nameB, req.IPVersion)
			if t, ok := existing[name]; ok {
				t.Type = req.Type
				t.IPVersion = req.IPVersion
				t.Port = req.Port
				t.Path = req.Path
				t.IntervalSec = req.IntervalSec
				t.FailThreshold = req.FailThreshold
				t.SuccessThreshold = req.SuccessThreshold
				t.AlertChannels = common.NormalizeAlertChannels(req.AlertChannels)
				t.Enabled = true
				updated++
				continue
			}
			t := &common.Task{
				ID: genID("t"), Name: name, Type: req.Type, IPVersion: req.IPVersion,
				Group:   strings.TrimSpace(req.Group),
				Sources: []string{a},
				Target:  "node:" + b,
				Port:    req.Port, Path: req.Path,
				IntervalSec:      req.IntervalSec,
				FailThreshold:    req.FailThreshold,
				SuccessThreshold: req.SuccessThreshold,
				AlertChannels:    common.NormalizeAlertChannels(req.AlertChannels),
				Enabled:          true, CreatedAt: time.Now(),
			}
			d.Tasks[t.ID] = t
			created++
		}
	}
	s.store.Unlock()
	log.Printf("[mesh] 全网互拨设置完成: 新建 %d 个任务, 更新 %d 个 (节点数 %d)", created, updated, len(ids))
	writeJSON(w, 200, map[string]any{"created": created, "updated": updated, "nodes": len(ids)})
}

// handleAdminPassword 修改管理员密码（校验原密码，密文写入 x-watch.yaml，立即生效）。
func (s *Server) handleAdminPassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fail(w, 405, "method not allowed")
		return
	}
	if !s.authCheck(r) {
		fail(w, 401, "请先登录")
		return
	}
	if s.cfg == nil {
		fail(w, 500, "配置文件不可用，无法修改密码")
		return
	}
	var req struct {
		Old     string `json:"old"`
		New     string `json:"new"`
		Confirm string `json:"confirm"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, 400, "bad json: "+err.Error())
		return
	}
	req.Old = toUTF8(req.Old)
	req.New = toUTF8(req.New)
	// 原密码错误返回 400（登录态已确认，不需要 401 以免前端跳登录页）
	if !s.cfg.CheckCreds(s.cfg.User(), req.Old) {
		fail(w, 400, "原密码不正确")
		return
	}
	if len([]rune(req.New)) < 6 {
		fail(w, 400, "新密码至少 6 位")
		return
	}
	if len(req.New) > 128 {
		fail(w, 400, "新密码过长（最多 128 个字符）")
		return
	}
	if req.Confirm != "" && req.Confirm != req.New {
		fail(w, 400, "两次输入的新密码不一致")
		return
	}
	if req.New == req.Old {
		fail(w, 400, "新密码不能与原密码相同")
		return
	}
	if err := s.cfg.SetPassword(req.New); err != nil {
		fail(w, 500, "写入配置文件失败："+err.Error())
		return
	}
	log.Printf("[config] 管理员密码已更新（%s）", s.cfg.Path())
	writeJSON(w, 200, map[string]string{"ok": "1"})
}

// handleAgentRename 节点重命名（界面设置 CustomName，心跳不会覆盖）。
func (s *Server) handleAgentRename(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fail(w, 405, "method not allowed")
		return
	}
	var req struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, 400, "bad json: "+err.Error())
		return
	}
	name := strings.TrimSpace(req.Name)
	if name != "" {
		name = toUTF8(name)
	}
	s.store.Lock()
	a, ok := s.store.Data.Agents[req.ID]
	if !ok {
		s.store.Unlock()
		fail(w, 404, "节点不存在")
		return
	}
	oldName := s.store.Data.AgentName(req.ID) // 更名前的展示名（任务名里嵌的就是它）
	if name == "" {
		// 留空 = 恢复为 Agent 上报名称
		a.CustomName = ""
		a.Name = a.Hostname
		if a.Name == "" {
			a.Name = a.ID
		}
	} else {
		a.CustomName = name
		a.Name = name
	}
	newName := s.store.Data.AgentName(req.ID)
	// 只同步任务名称里的节点名：互拨任务名（"互拨 A→B"）与多目标任务名（"X → 节点互拨：A"）
	// 都把节点展示名嵌进了文本。故障事件、告警记录、系统日志按用户要求保留当时的名称，不动。
	if oldName != "" && newName != "" && oldName != newName {
		for _, t := range s.store.Data.Tasks {
			if strings.Contains(t.Name, oldName) {
				t.Name = strings.ReplaceAll(t.Name, oldName, newName)
			}
		}
	}
	s.store.Unlock()
	writeJSON(w, 200, map[string]string{"ok": "1"})
}

// handleAgentNote 设置 / 清除节点备注（界面添加的描述文字，心跳不会覆盖）。
func (s *Server) handleAgentNote(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fail(w, 405, "method not allowed")
		return
	}
	var req struct {
		ID   string `json:"id"`
		Note string `json:"note"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, 400, "bad json: "+err.Error())
		return
	}
	note := strings.TrimSpace(req.Note)
	if note != "" {
		note = toUTF8(note)
		// 上限 200 字符（按 rune 计），防止超长文本把列表行撑爆
		if runes := []rune(note); len(runes) > 200 {
			note = string(runes[:200])
		}
	}
	s.store.Lock()
	a, ok := s.store.Data.Agents[req.ID]
	if !ok {
		s.store.Unlock()
		fail(w, 404, "节点不存在")
		return
	}
	a.Note = note
	name := s.store.Data.AgentName(req.ID)
	s.store.Unlock()
	log.Printf("[agent] 节点备注已更新：%s (%s)", name, req.ID)
	writeJSON(w, 200, map[string]string{"ok": "1"})
}

// handleAgentGroup 设置 / 清除节点标签（界面添加，心跳不会覆盖）。
// 标签用于节点与拨测任务的筛选、排序；空字符串=无标签。
func (s *Server) handleAgentGroup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fail(w, 405, "method not allowed")
		return
	}
	var req struct {
		ID    string   `json:"id"`
		IDs   []string `json:"ids"` // 批量：一次给多个节点设置标签（与 id 二选一）
		Group string   `json:"group"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, 400, "bad json: "+err.Error())
		return
	}
	group := strings.TrimSpace(req.Group)
	if group != "" {
		group = toUTF8(group)
		// 上限 32 字符（按 rune 计）：标签名用于表头下拉与列宽，过长会撑破布局
		if runes := []rune(group); len(runes) > 32 {
			group = string(runes[:32])
		}
	}
	ids := req.IDs
	if len(ids) == 0 && req.ID != "" {
		ids = []string{req.ID}
	}
	s.store.Lock()
	changed := 0
	for _, id := range ids {
		a, ok := s.store.Data.Agents[id]
		if !ok {
			continue
		}
		a.Group = group
		changed++
	}
	s.store.Unlock()
	if changed == 0 {
		fail(w, 404, "节点不存在")
		return
	}
	log.Printf("[agent] 节点标签已更新：%d 个 → %q", changed, group)
	writeJSON(w, 200, map[string]any{"ok": "1", "affected": changed})
}

// handleAgentResetID 下发重置 ID 指令：节点下次心跳取到指令后生成新节点 ID 并重新注册，
// 主控在收到带旧 ID 的新心跳时自动迁移任务引用与历史数据（见 handlePoll）。
func (s *Server) handleAgentResetID(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fail(w, 405, "method not allowed")
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.ID) == "" {
		fail(w, 400, "未指定节点")
		return
	}
	s.store.Lock()
	d := s.store.Data
	ag, ok := d.Agents[req.ID]
	if !ok {
		s.store.Unlock()
		fail(w, 404, "节点不存在")
		return
	}
	// 防呆：reset_id 指令自 v1.0.0 起支持，旧版 Agent 不认识该指令会静默忽略，
	// 导致「点了重置没反应」。这里直接拦截并提示先远程升级节点 Agent。
	if compareVersions(ag.Version, "1.0.0") < 0 {
		s.store.Unlock()
		fail(w, 400, "该节点 Agent 版本为 v"+ag.Version+"，不支持重置节点 ID；请先在节点列表对该节点执行「远程升级」，升级成功后再重试")
		return
	}
	d.PushCommand(req.ID, common.Command{ID: genID("cmd"), Type: "reset_id"})
	s.pushCommandWS(req.ID, d.Commands[req.ID][len(d.Commands[req.ID])-1])
	name := d.AgentName(req.ID)
	s.store.Unlock()
	log.Printf("[agent] 重置 ID 指令已下发：%s (%s)，节点下次心跳时生成新 ID", name, req.ID)
	writeJSON(w, 200, map[string]any{"ok": "1"})
}

// handleAgentTimesync 手动下发校时指令：管理员在节点列表点「时间校准」时调用。
// 与自动仲裁不同，手动触发不受 AgentTimeSyncEnabled 开关与 10 分钟节流限制；
// 校时地址取当前 NTP 设置，离线节点指令入队，下次心跳/WS 连接即下发。
func (s *Server) handleAgentTimesync(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fail(w, 405, "method not allowed")
		return
	}
	var req struct {
		ID  string   `json:"id"`
		IDs []string `json:"ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, 400, "bad json: "+err.Error())
		return
	}
	ids := req.IDs
	if strings.TrimSpace(req.ID) != "" {
		ids = append(ids, req.ID)
	}
	s.store.Lock()
	d := s.store.Data
	addr, addrErr := ntpServerAddr(d.Settings.TimeSyncServer, d.Settings.TimeSyncCustom)
	queued, online := 0, 0
	if addrErr == nil {
		for _, id := range ids {
			ag, ok := d.Agents[id]
			if !ok {
				continue
			}
			d.PushCommand(id, common.Command{ID: genID("cmd"), Type: "time_sync", NTPAddr: addr})
			s.pushCommandWS(id, d.Commands[id][len(d.Commands[id])-1])
			ag.TimeSyncLastCmd = time.Now() // 抑制紧接着的自动下发，避免重复校时
			queued++
			if ag.Online {
				online++
			}
		}
	}
	name := ""
	if len(ids) > 0 {
		name = d.AgentName(ids[0])
	}
	s.store.Unlock()
	if addrErr != nil {
		fail(w, 400, "NTP 地址无效: "+addrErr.Error())
		return
	}
	log.Printf("[timesync] 手动校时指令已下发：%d 个节点（在线 %d），NTP %s，首个节点 %s", queued, online, addr, name)
	writeJSON(w, 200, map[string]any{"ok": "1", "queued": queued, "online": online, "ntp": addr})
}

// handleAgentUpgrade 下发升级指令：节点从主控下载当前平台的 Agent 二进制，替换自身并重启。
func (s *Server) handleAgentUpgrade(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fail(w, 405, "method not allowed")
		return
	}
	var req struct {
		ID  string   `json:"id"`
		IDs []string `json:"ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, 400, "bad json: "+err.Error())
		return
	}
	ids := req.IDs
	if strings.TrimSpace(req.ID) != "" {
		ids = append(ids, req.ID)
	}
	s.store.Lock()
	queued, online := 0, 0
	for _, id := range ids {
		a, ok := s.store.Data.Agents[id]
		if !ok {
			continue
		}
		s.store.Data.PushCommand(id, common.Command{ID: genID("cmd"), Type: "upgrade"})
		s.pushCommandWS(id, s.store.Data.Commands[id][len(s.store.Data.Commands[id])-1])
		queued++
		if a.Online {
			online++
		}
	}
	s.store.Unlock()
	log.Printf("[agent] 升级指令已下发：%d 个节点（在线 %d）", queued, online)
	writeJSON(w, 200, map[string]any{"ok": "1", "queued": queued, "online": online})
}

// handleAgentDelete 删除节点：清理节点及其任务引用、结果与状态数据。
func (s *Server) handleAgentDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		fail(w, 405, "method not allowed")
		return
	}
	ids := batchIDs(r)
	if len(ids) == 0 {
		fail(w, 400, "未指定节点")
		return
	}
	s.store.Lock()
	d := s.store.Data
	delSet := map[string]bool{}
	deletedNames := map[string]string{} // 节点 ID -> 删除前展示名快照
	for _, id := range ids {
		if _, ok := d.Agents[id]; ok {
			deletedNames[id] = d.AgentName(id)
			delete(d.Agents, id)
			delSet[id] = true
			// 留一条卸载指令：节点下次心跳时自清理（停服务、删二进制与数据目录）
			d.Commands[id] = []common.Command{{ID: genID("cmd"), Type: "uninstall"}}
			// 记一条卸载记录：此后该 ID 的心跳一律拒绝，避免节点被服务/计划任务拉起后又"自动上线"
			d.Removed[id] = time.Now().Unix()
		}
		delete(d.AgentAlerts, id)
	}
	// 清理该节点的结果与失败状态（key: taskID|agentID）
	for k := range d.Results {
		if i := strings.LastIndex(k, "|"); i >= 0 && delSet[k[i+1:]] {
			delete(d.Results, k)
		}
	}
	for k := range d.FailStates {
		if i := strings.LastIndex(k, "|"); i >= 0 && delSet[k[i+1:]] {
			delete(d.FailStates, k)
		}
	}
	// 任务：引用被删节点时保留任务并标记异常（前端在对应时延胶囊显示「节点已删除」），
	// 不剔除被删节点、也不停用任务——保留占位以便标记，其余节点继续正常上报数据。
	// 仅当互拨目标节点本身被删（目标已不存在）时才停用任务。
	// 名称快照用删除前的展示名，避免节点删除后再解析只剩 ID。
	for tid, t := range d.Tasks {
		var removedNames []string
		seen := map[string]bool{}
		mark := func(id string) {
			if !delSet[id] || seen[id] {
				return
			}
			seen[id] = true
			name := deletedNames[id]
			if name == "" {
				name = id
			}
			removedNames = append(removedNames, name)
		}
		for _, sid := range t.Sources {
			mark(sid)
		}
		const prefix = "node:"
		targetDeleted := false
		if len(t.Target) > len(prefix) && t.Target[:len(prefix)] == prefix {
			targetID := t.Target[len(prefix):]
			if delSet[targetID] {
				targetDeleted = true
			}
			mark(targetID)
		}
		if len(removedNames) > 0 {
			// 展示名快照（用于任务名旁「节点异常」提示），追加去重避免重复删除堆积。
			set := map[string]bool{}
			for _, n := range t.IssueNodeDeleted {
				set[n] = true
			}
			for _, n := range removedNames {
				set[n] = true
			}
			t.IssueNodeDeleted = t.IssueNodeDeleted[:0]
			for n := range set {
				t.IssueNodeDeleted = append(t.IssueNodeDeleted, n)
			}
			sort.Strings(t.IssueNodeDeleted)
			// 节点 ID 快照（用于 overview 胶囊标记）。独立于 d.Removed，重置 ID/Fresh 重接入也不清除。
			idSet := map[string]bool{}
			for _, id := range t.DeletedNodeIDs {
				idSet[id] = true
			}
			for id := range delSet {
				// 只记录本任务确实引用过的节点，避免无关节点被误标记。
				for _, sid := range t.Sources {
					if sid == id {
						idSet[id] = true
					}
				}
			}
			// 互拨目标节点也属于被删节点，一并记录。
			if targetDeleted {
				if len(t.Target) > len("node:") {
					idSet[t.Target[len("node:"):]] = true
				}
			}
			t.DeletedNodeIDs = t.DeletedNodeIDs[:0]
			for id := range idSet {
				t.DeletedNodeIDs = append(t.DeletedNodeIDs, id)
			}
			sort.Strings(t.DeletedNodeIDs)
			// 清理被删节点的结果/失败状态，避免残留告警；但保留它在 Sources 里占位，
			// 前端据此在对应时延胶囊上显示「节点已删除」，其余节点继续正常上报。
			for _, sid := range t.Sources {
				if delSet[sid] {
					key := tid + "|" + sid
					delete(d.FailStates, key)
					delete(d.Results, key)
				}
			}
			// 仅互拨目标节点被删（目标已不存在）才停用；删执行节点绝不停用整条任务。
			if targetDeleted {
				t.Enabled = false
			}
		}
	}
	s.store.Unlock()
	log.Printf("[agent] 删除监控节点 %d 个并下发卸载指令（来源 IP %s）", len(delSet), clientIP(r))
	writeJSON(w, 200, map[string]any{"ok": "1", "deleted": len(delSet)})
}

// handleAgentRemoved 已卸载删除节点的记录：GET 查看、DELETE 清除（清除后该 ID 可重新接入）。
// 清除时同时丢弃残留的卸载指令，避免节点一上线又被删一次。
func (s *Server) handleAgentRemoved(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.store.Lock()
		ids := make([]string, 0, len(s.store.Data.Removed))
		for id := range s.store.Data.Removed {
			ids = append(ids, id)
		}
		s.store.Unlock()
		sort.Strings(ids)
		writeJSON(w, 200, map[string]any{"ids": ids, "count": len(ids)})
	case http.MethodDelete:
		ids := batchIDs(r)
		s.store.Lock()
		n := 0
		if len(ids) == 0 {
			n = len(s.store.Data.Removed)
			for id := range s.store.Data.Removed {
				delete(s.store.Data.Commands, id)
			}
			s.store.Data.Removed = map[string]int64{}
		} else {
			for _, id := range ids {
				if _, ok := s.store.Data.Removed[id]; ok {
					delete(s.store.Data.Removed, id)
					delete(s.store.Data.Commands, id)
					n++
				}
			}
		}
		s.store.Unlock()
		if n > 0 {
			log.Printf("[agent] 已清除 %d 条卸载记录", n)
		}
		writeJSON(w, 200, map[string]any{"ok": "1", "cleared": n})
	default:
		fail(w, 405, "method not allowed")
	}
}

// handleAgentReverse 节点级"内网回程探测"设置。mode: auto=跟随全局 / on / off
func (s *Server) handleAgentReverse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fail(w, 405, "method not allowed")
		return
	}
	var req struct {
		ID   string `json:"id"`
		Mode string `json:"mode"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, 400, "bad json: "+err.Error())
		return
	}
	s.store.Lock()
	a, ok := s.store.Data.Agents[req.ID]
	if !ok {
		s.store.Unlock()
		fail(w, 404, "节点不存在")
		return
	}
	switch req.Mode {
	case "auto":
		a.ReversePublic = nil
	case "on":
		v := true
		a.ReversePublic = &v
	case "off":
		v := false
		a.ReversePublic = &v
	default:
		s.store.Unlock()
		fail(w, 400, "未知模式: "+req.Mode)
		return
	}
	s.store.Unlock()
	writeJSON(w, 200, map[string]string{"ok": "1"})
}

func (s *Server) handleIncidents(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.store.Lock()
		defer s.store.Unlock()
		d := s.store.Data
		out := make([]incidentView, 0, len(d.Incidents))
		for _, inc := range d.Incidents {
			iv := incidentView{Incident: *inc, MTRApplicable: true}
			// 名称/地址优先用故障发生当时的快照（更名、删节点后仍显示当时名称）；
			// 历史事件无快照时回退到实时解析。
			iv.AgentName = inc.AgentNameSnap
			if iv.AgentName == "" {
				iv.AgentName = d.AgentName(inc.AgentID)
			}
			iv.AgentIP = inc.AgentIPSnap
			if iv.AgentIP == "" {
				if a, ok := d.Agents[inc.AgentID]; ok {
					iv.AgentIP = a.IP
					if iv.AgentIP == "" {
						iv.AgentIP = a.PublicIP
					}
					if iv.AgentIP == "" {
						iv.AgentIP = a.Addr
					}
				}
			}
			iv.TargetName, iv.TargetIP = inc.TargetNameSnap, inc.TargetIPSnap
			if t, ok := d.Tasks[inc.TaskID]; ok {
				iv.TaskName = inc.TaskNameSnap
				if iv.TaskName == "" {
					iv.TaskName = t.Name
				}
				iv.IPVersion = t.IPVersion
				// v6 任务：节点地址展示 IPv6（历史快照为 v4 时也能正确显示）
				if common.NormalizeIPVersion(t.IPVersion) == common.IPVersionIPv6 {
					if a, ok := d.Agents[inc.AgentID]; ok {
						if a.IP6 != "" {
							iv.AgentIP6 = a.IP6
						} else if a.PublicIP6 != "" {
							iv.AgentIP6 = a.PublicIP6
						}
						iv.AgentIP = iv.AgentIP6 // v6 任务详情节点地址用 v6
					}
				}
				iv.MTRApplicable = t.Type == "ping"
				iv.ReverseExpected = iv.MTRApplicable && len(t.Target) > 5 && t.Target[:5] == "node:"
				// v6 互拨历史事件的回程目标快照可能是旧版误存的 v4 公网地址，
				// 展示时按当前节点 IPv6 重算，避免详情里 v6 任务却显示 v4 回程目标。
				if common.NormalizeIPVersion(t.IPVersion) == common.IPVersionIPv6 &&
					len(t.Target) > 5 && t.Target[:5] == "node:" {
					if a, ok := d.Agents[inc.AgentID]; ok {
						if rev, used := pickReverseAddr(d, a, common.IPVersionIPv6); rev != "" {
							iv.ReverseTarget = rev
							if used {
								iv.ReverseTarget += "（源节点为内网地址，已自动改用其公网出口）"
							}
						}
					}
				}
				// 无快照的历史事件才用任务实时解析目标
				if iv.TargetName == "" {
					iv.TargetName, iv.TargetIP = t.Target, t.Target
					if addr, name := d.ResolveTarget(t.Target); addr != "" {
						iv.TargetIP = addr
						if name != "" {
							iv.TargetName = name
						}
					}
				}
			} else if iv.TaskName == "" {
				iv.TaskName = "未知任务"
			}
			if inc.Forward != nil {
				iv.ForwardRaw = inc.Forward.Raw
			}
			if inc.Reverse != nil {
				iv.ReverseRaw = inc.Reverse.Raw
			}
			out = append(out, iv)
		}
		writeJSON(w, 200, out)
	case http.MethodDelete:
		ids := batchIDs(r)
		_, clearAll := r.URL.Query()["all"]
		s.store.Lock()
		n := 0
		if clearAll {
			n = len(s.store.Data.Incidents)
			s.store.Data.Incidents = nil
		} else {
			kept := s.store.Data.Incidents[:0]
			for _, inc := range s.store.Data.Incidents {
				del := false
				for _, id := range ids {
					if inc.ID == id {
						del = true
						break
					}
				}
				if del {
					n++
				} else {
					kept = append(kept, inc)
				}
			}
			s.store.Data.Incidents = kept
		}
		s.store.Unlock()
		log.Printf("[event] 清理故障事件 %d 条（来源 IP %s）", n, clientIP(r))
		writeJSON(w, 200, map[string]any{"ok": "1", "deleted": n})
	default:
		fail(w, 405, "method not allowed")
	}
}

func (s *Server) handleAlerts(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.store.Lock()
		alerts := append([]common.Alert{}, s.store.Data.Alerts...)
		// 按节点名建索引，便于把内网节点 IP 对应的公网出口补进报警消息
		byName := make(map[string]*common.Agent, len(s.store.Data.Agents))
		for _, ag := range s.store.Data.Agents {
			if ag.Name != "" {
				byName[ag.Name] = ag
			}
		}
		s.store.Unlock()
		// 报警列表展示时，内网节点 IP 附带公网出口（历史报警一并补齐）；
		// 已含「公网出口」的新报警跳过，避免重复。仅当消息本身含该内网 IP 才追加，任务类报警不含 IP 不受影响。
		for i := range alerts {
			if strings.Contains(alerts[i].Message, "公网出口") {
				continue
			}
			ag, ok := byName[alerts[i].AgentName]
			if !ok {
				continue
			}
			addr := ag.IP
			if addr == "" {
				addr = ag.IP6
			}
			if addr == "" || !isPrivateIP(addr) {
				continue
			}
			family := common.IPVersionIPv4
			if isIPv6Addr(addr) {
				family = common.IPVersionIPv6
			}
			pub := pickPublicIP(ag, family, addr)
			if pub == "" || isPrivateIP(pub) {
				continue
			}
			if strings.Contains(alerts[i].Message, addr) {
				alerts[i].Message += "（公网出口：" + pub + "）"
			}
		}
		writeJSON(w, 200, alerts)
	case http.MethodDelete:
		ids := batchIDs(r)
		_, clearAll := r.URL.Query()["all"]
		s.store.Lock()
		n := 0
		if clearAll {
			n = len(s.store.Data.Alerts)
			s.store.Data.Alerts = []common.Alert{}
		} else {
			kept := s.store.Data.Alerts[:0]
			for _, a := range s.store.Data.Alerts {
				del := false
				for _, id := range ids {
					if a.ID == id {
						del = true
						break
					}
				}
				if del {
					n++
				} else {
					kept = append(kept, a)
				}
			}
			s.store.Data.Alerts = kept
		}
		s.store.Unlock()
		log.Printf("[event] 清理告警记录 %d 条（来源 IP %s）", n, clientIP(r))
		writeJSON(w, 200, map[string]any{"ok": "1", "deleted": n})
	default:
		fail(w, 405, "method not allowed")
	}
}

// clampRetention 保留天数合法值：1-180，0/缺省视为默认 7 天。
func clampRetention(d int) int {
	if d < 1 {
		return 7
	}
	if d > 180 {
		return 180
	}
	return d
}

// clampLoss 丢包率阈值钳制：0-100（0=不判定）。
func clampLoss(d int) int {
	if d < 0 {
		return 0
	}
	if d > 100 {
		return 100
	}
	return d
}

// clampPingCount Ping 快连包数钳制：1-100，0/缺省视为默认 10。
func clampPingCount(d int) int {
	if d < 1 || d > 100 {
		return 10
	}
	return d
}

// clampInterval 默认拨测间隔钳制：5-3600 秒。
func clampInterval(d int) int {
	if d < 5 {
		return 60
	}
	if d > 3600 {
		return 3600
	}
	return d
}

// clampLatency 延迟阈值钳制：0-600000ms（0=不检测）。
func clampLatency(d int) int {
	if d < 0 {
		return 0
	}
	if d > 600000 {
		return 600000
	}
	return d
}

// clampSSLDays SSL 剩余告警天数钳制：0-3650（0=不检测）。
func clampSSLDays(d int) int {
	if d < 0 {
		return 0
	}
	if d > 3650 {
		return 3650
	}
	return d
}

// clampCount 连续失败/成功次数钳制：1-100。
func clampCount(d, def int) int {
	if d < 1 {
		return def
	}
	if d > 100 {
		return 100
	}
	return d
}

// clampTimeSyncInterval 同步间隔（分钟，1-1440，默认 720=12 小时）。
func clampTimeSyncInterval(d int) int {
	if d < 1 || d > 1440 {
		return 720
	}
	return d
}

// clampRemoteWriteInterval 导出间隔（秒）：0/超界回退默认 30，范围 5-86400。
func clampRemoteWriteInterval(d int) int {
	if d < 5 || d > 86400 {
		return rwDefaultInterval
	}
	return d
}

// normalizeTimeSyncServer 规范化 NTP 服务器 key，未知值回退默认。
func normalizeTimeSyncServer(s string) string {
	s = strings.TrimSpace(s)
	if s == "custom" {
		return "custom"
	}
	for _, def := range ntpServers {
		if def.Key == s {
			return s
		}
	}
	return "default"
}

// handleTimeSync 系统时间同步：GET 返回状态与内置服务器列表；POST 立即执行一次同步。
func (s *Server) handleTimeSync(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.store.Lock()
		ps := s.store.Data.Settings.TimeSyncStatus
		s.store.Unlock()
		lastAt, ok, msg, off := "", ps.LastOK, ps.LastMsg, ps.OffsetMs
		if ps.LastAtMS > 0 {
			lastAt = time.UnixMilli(ps.LastAtMS).Format("01-02 15:04:05")
		}
		tsState.mu.Lock()
		running := tsState.running
		if !tsState.lastAt.IsZero() {
			lastAt = tsState.lastAt.Format("01-02 15:04:05")
			ok, msg, off = tsState.lastOK, tsState.lastErr, tsState.offsetMs
		}
		tsState.mu.Unlock()
		servers := make([]map[string]string, 0, len(ntpServers))
		for _, def := range ntpServers {
			servers = append(servers, map[string]string{"key": def.Key, "name": def.Name})
		}
		writeJSON(w, 200, map[string]any{
			"last_at": lastAt, "last_ok": ok, "last_msg": msg, "offset_ms": off,
			"running": running, "servers": servers, "system_time": time.Now().Format("2006-01-02 15:04:05"),
		})
	case http.MethodPost:
		ok, msg, off := s.syncNow()
		sysLogf("INFO", "系统时间同步", "%s（偏移 %dms）", msg, off)
		writeJSON(w, 200, map[string]any{"ok": ok, "msg": msg, "offset_ms": off})
	default:
		fail(w, 405, "method not allowed")
	}
}

// handleRevealToken 仅在管理员确认后返回明文令牌；普通设置接口只给掩码。
func (s *Server) handleRevealToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fail(w, 405, "method not allowed")
		return
	}
	s.store.Lock()
	tok := s.store.Data.Settings.Token
	s.store.Unlock()
	sysLogf("INFO", "监控设置", "管理员查看 Agent 接入令牌（来源 IP %s）", clientIP(r))
	writeJSON(w, 200, map[string]string{"token": tok})
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.store.Lock()
		d := s.store.Data
		// 上次同步记录优先取内存状态，重启后回退到持久化记录。
		ps := d.Settings.TimeSyncStatus
		tsLastAt, tsOK, tsErr, tsOff := "", ps.LastOK, ps.LastMsg, ps.OffsetMs
		if ps.LastAtMS > 0 {
			tsLastAt = time.UnixMilli(ps.LastAtMS).Format("01-02 15:04:05")
		}
		tsState.mu.Lock()
		if !tsState.lastAt.IsZero() {
			tsLastAt = tsState.lastAt.Format("01-02 15:04:05")
			tsOK, tsErr, tsOff = tsState.lastOK, tsState.lastErr, tsState.offsetMs
		}
		tsState.mu.Unlock()
		st := common.SettingsMasked{
			TimeSyncLastAt:         tsLastAt,
			TimeSyncLastOK:         tsOK,
			TimeSyncLastErr:        tsErr,
			TimeSyncOffsetMs:       tsOff,
			Token:                  maskToken(d.Settings.Token), // 默认掩码，明文需单独确认后获取
			TokenEnc:               encryptSecret(d.Settings.Token),
			InstallTicket:          common.MakeTicket(d.Settings.Token, "agent", common.TicketTTL),
			WebhookURL:             d.Settings.WebhookURL,
			SystemName:             d.Settings.SystemName,
			SystemSubtitle:         d.Settings.SystemSubtitle,
			AdminUser:              s.cfg.User(),
			DefaultPass:            s.cfg.PasswordIsDefault(),
			ConfigPath:             UIPath(s.cfg.Path()),
			AdminInConfig:          true,
			MasterVersion:          common.Version,
			ReversePublic:          d.Settings.ReversePublic,
			RetentionDays:          clampRetention(d.Settings.RetentionDays),
			LossThreshold:          clampLoss(d.Settings.LossThreshold),
			PingCount:              clampPingCount(d.Settings.PingCount),
			DefaultInterval:        clampInterval(d.Settings.DefaultInterval),
			DefaultLatency:         clampLatency(d.Settings.DefaultLatency),
			DefaultSSLDays:         clampSSLDays(d.Settings.DefaultSSLDays),
			DefaultFail:            clampCount(d.Settings.DefaultFail, 3),
			DefaultOK:              clampCount(d.Settings.DefaultOK, 2),
			TimeSyncEnabled:        d.Settings.TimeSyncEnabled,
			TimeSyncServer:         d.Settings.TimeSyncServer,
			TimeSyncCustom:         d.Settings.TimeSyncCustom,
			TimeSyncInterval:       clampTimeSyncInterval(d.Settings.TimeSyncInterval),
			TimeSyncTZ:             d.Settings.TimeSyncTZ,
			AgentTimeSyncEnabled:   d.Settings.AgentTimeSyncEnabled,
			AlertWecom:             d.Settings.AlertWecom,
			AlertDingtalk:          d.Settings.AlertDingtalk,
			AlertFeishu:            d.Settings.AlertFeishu,
			AlertEmail:             d.Settings.AlertEmail,
			WecomSecret:            maskSecret(d.Settings.WecomSecret),
			DingTalkURL:            d.Settings.DingTalkURL,
			DingTalkSecret:         maskSecret(d.Settings.DingTalkSecret),
			FeishuURL:              d.Settings.FeishuURL,
			FeishuSecret:           maskSecret(d.Settings.FeishuSecret),
			AlertCustom:            d.Settings.AlertCustom,
			CustomURL:              d.Settings.CustomURL,
			SMTPHost:               d.Settings.SMTPHost,
			SMTPPort:               d.Settings.SMTPPort,
			SMTPUser:               d.Settings.SMTPUser,
			SMTPPass:               maskSecret(d.Settings.SMTPPass),
			EmailFrom:              d.Settings.EmailFrom,
			EmailTo:                d.Settings.EmailTo,
			EmailTLS:               d.Settings.EmailTLS,
			EmailSkipVerify:        d.Settings.EmailSkipVerify,
			AlertTplIssue:          d.Settings.AlertTplIssue,
			AlertTplRecover:        d.Settings.AlertTplRecover,
			AlertSubjectTpl:        d.Settings.AlertSubjectTpl,
			AlertRecoverSubjectTpl: d.Settings.AlertRecoverSubjectTpl,
			OfflineAlertChannels:   d.Settings.OfflineAlertChannels,
			RemoteWriteEnabled:     d.Settings.RemoteWriteEnabled,
			RemoteWriteURL:         d.Settings.RemoteWriteURL,
			RemoteWriteToken:       maskSecret(d.Settings.RemoteWriteToken),
			RemoteWriteInterval:    clampRemoteWriteInterval(d.Settings.RemoteWriteInterval),
		}
		// remote write 运行状态（内存态）
		rw := d.exportState
		st.RemoteWriteState.LastAtMS, st.RemoteWriteState.LastOK = rw.LastAtMS, rw.LastOK
		st.RemoteWriteState.LastErr, st.RemoteWriteState.Sent = rw.LastErr, rw.Sent
		st.RemoteWriteState.Queue, st.RemoteWriteState.Dropped = rw.Queue, rw.Dropped
		s.store.Unlock()
		writeJSON(w, 200, st)
	case http.MethodPut:
		body, err := io.ReadAll(r.Body)
		if err != nil {
			fail(w, 400, "bad body: "+err.Error())
			return
		}
		var req struct {
			common.SettingsMasked
			AdminPass string `json:"admin_pass"` // 已废弃：账号密码改在 x-watch.yaml 中维护
		}
		if err := json.Unmarshal(body, &req); err != nil {
			fail(w, 400, "bad json: "+err.Error())
			return
		}
		// 设置接口支持局部更新：只修改请求里显式出现的字段。
		// 时间同步卡片单独保存时只带 time_sync_* 键，不能把其它设置清零
		// （尤其 reverse_public，否则互拨目标会从公网出口退回内网 IP 导致全红）。
		var raw map[string]json.RawMessage
		_ = json.Unmarshal(body, &raw)
		has := func(key string) bool { _, ok := raw[key]; return ok }
		s.store.Lock()
		st := &s.store.Data.Settings
		if has("token") && !strings.Contains(req.Token, "*") && strings.TrimSpace(req.Token) != "" {
			st.Token = strings.TrimSpace(req.Token)
		}
		if has("webhook_url") {
			st.WebhookURL = strings.TrimSpace(req.WebhookURL)
		}
		if has("wecom_secret") {
			if s := strings.TrimSpace(req.WecomSecret); s != "" && !strings.Contains(s, "*") {
				st.WecomSecret = s
			}
		}
		if has("system_name") && strings.TrimSpace(req.SystemName) != "" {
			st.SystemName = strings.TrimSpace(req.SystemName)
		}
		// 全站副标题允许清空：留空时自动跟随 SystemName。
		if has("system_subtitle") {
			st.SystemSubtitle = strings.TrimSpace(req.SystemSubtitle)
		}
		if has("reverse_public") {
			st.ReversePublic = req.ReversePublic
		}
		if has("retention_days") {
			st.RetentionDays = clampRetention(req.RetentionDays)
		}
		if has("loss_threshold") {
			st.LossThreshold = clampLoss(req.LossThreshold)
		}
		if has("ping_count") {
			st.PingCount = clampPingCount(req.PingCount)
		}
		if has("default_interval") {
			st.DefaultInterval = clampInterval(req.DefaultInterval)
		}
		if has("default_latency") {
			st.DefaultLatency = clampLatency(req.DefaultLatency)
		}
		if has("default_ssl_days") {
			st.DefaultSSLDays = clampSSLDays(req.DefaultSSLDays)
		}
		if has("default_fail") {
			st.DefaultFail = clampCount(req.DefaultFail, 3)
		}
		if has("default_ok") {
			st.DefaultOK = clampCount(req.DefaultOK, 2)
		}
		// 系统时间同步（NTP）：每个字段独立判断，局部保存时互不覆盖。
		if has("time_sync_enabled") {
			st.TimeSyncEnabled = req.TimeSyncEnabled
		}
		if has("time_sync_server") {
			st.TimeSyncServer = normalizeTimeSyncServer(req.TimeSyncServer)
		}
		if has("time_sync_custom") {
			st.TimeSyncCustom = strings.TrimSpace(req.TimeSyncCustom)
		}
		if has("time_sync_interval") {
			st.TimeSyncInterval = clampTimeSyncInterval(req.TimeSyncInterval)
		}
		if has("time_sync_tz") {
			st.TimeSyncTZ = strings.TrimSpace(req.TimeSyncTZ)
		}
		if has("agent_time_sync_enabled") {
			st.AgentTimeSyncEnabled = req.AgentTimeSyncEnabled
		}
		// 告警渠道
		if has("alert_wecom") {
			st.AlertWecom = req.AlertWecom
		}
		if has("alert_dingtalk") {
			st.AlertDingtalk = req.AlertDingtalk
		}
		if has("alert_feishu") {
			st.AlertFeishu = req.AlertFeishu
		}
		if has("alert_email") {
			st.AlertEmail = req.AlertEmail
		}
		if has("alert_custom") {
			st.AlertCustom = req.AlertCustom
		}
		if has("dingtalk_url") {
			st.DingTalkURL = strings.TrimSpace(req.DingTalkURL)
		}
		if has("dingtalk_secret") {
			if s := strings.TrimSpace(req.DingTalkSecret); s != "" && !strings.Contains(s, "*") {
				st.DingTalkSecret = s
			}
		}
		if has("feishu_url") {
			st.FeishuURL = strings.TrimSpace(req.FeishuURL)
		}
		if has("feishu_secret") {
			if s := strings.TrimSpace(req.FeishuSecret); s != "" && !strings.Contains(s, "*") {
				st.FeishuSecret = s
			}
		}
		if has("custom_url") {
			st.CustomURL = strings.TrimSpace(req.CustomURL)
		}
		if has("smtp_host") {
			st.SMTPHost = strings.TrimSpace(req.SMTPHost)
		}
		if has("smtp_port") {
			st.SMTPPort = req.SMTPPort
		}
		if has("smtp_user") {
			st.SMTPUser = strings.TrimSpace(req.SMTPUser)
		}
		if has("smtp_pass") {
			if s := strings.TrimSpace(req.SMTPPass); s != "" && !strings.Contains(s, "*") {
				st.SMTPPass = s
			}
		}
		if has("email_from") {
			st.EmailFrom = strings.TrimSpace(req.EmailFrom)
		}
		if has("email_to") {
			st.EmailTo = strings.TrimSpace(req.EmailTo)
		}
		// 邮件传输安全：implicit / starttls / 空=按端口自动
		if has("email_tls") {
			if m := strings.TrimSpace(req.EmailTLS); m == "implicit" || m == "starttls" {
				st.EmailTLS = m
			} else {
				st.EmailTLS = ""
			}
		}
		if has("email_skip_verify") {
			st.EmailSkipVerify = req.EmailSkipVerify
		}
		// 告警通知模板：留空则回落内置默认格式（见 alert.go）
		if has("alert_tpl_issue") {
			st.AlertTplIssue = strings.TrimSpace(req.AlertTplIssue)
		}
		if has("alert_tpl_recover") {
			st.AlertTplRecover = strings.TrimSpace(req.AlertTplRecover)
		}
		if has("alert_subject_tpl") {
			st.AlertSubjectTpl = strings.TrimSpace(req.AlertSubjectTpl)
		}
		if has("alert_recover_subject_tpl") {
			st.AlertRecoverSubjectTpl = strings.TrimSpace(req.AlertRecoverSubjectTpl)
		}
		// Prometheus / VictoriaMetrics remote write 导出（各字段独立判断，局部保存不互相覆盖）
		if has("remote_write_enabled") {
			st.RemoteWriteEnabled = req.RemoteWriteEnabled
		}
		if has("remote_write_url") {
			st.RemoteWriteURL = strings.TrimSpace(req.RemoteWriteURL)
		}
		if has("remote_write_token") {
			if tok := strings.TrimSpace(req.RemoteWriteToken); tok != "" && !strings.Contains(tok, "*") {
				st.RemoteWriteToken = tok
			}
		}
		if has("remote_write_interval") {
			st.RemoteWriteInterval = clampRemoteWriteInterval(req.RemoteWriteInterval)
		}
		// 节点离线告警渠道已迁移到「节点状态」页工具栏独立配置，此处不再改动该字段，
		// 避免设置页保存时用空值覆盖已配置的离线渠道。
		s.store.Unlock()
		log.Printf("[config] 监控设置已保存（来源 IP %s）", clientIP(r))
		writeJSON(w, 200, map[string]string{"ok": "1"})
	default:
		fail(w, 405, "method not allowed")
	}
}

// handleOfflineChannels 节点离线告警渠道的独立配置端点（节点状态页工具栏调用）。
// 只更新 OfflineAlertChannels，不影响其它监控设置，避免设置页保存时互相覆盖。
func (s *Server) handleOfflineChannels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fail(w, 405, "method not allowed")
		return
	}
	var req struct {
		Channels []string `json:"channels"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, 400, "bad json: "+err.Error())
		return
	}
	s.store.Lock()
	s.store.Data.Settings.OfflineAlertChannels = common.NormalizeAlertChannels(req.Channels)
	s.store.Unlock()
	log.Printf("[config] 节点离线告警渠道已保存（来源 IP %s）", clientIP(r))
	writeJSON(w, 200, map[string]string{"ok": "1"})
}

func (s *Server) handleTestAlert(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fail(w, 405, "method not allowed")
		return
	}
	s.store.Lock()
	st := s.store.Data.Settings
	s.store.Unlock()

	stamp := time.Now().Format(alertTimeLayout)
	testMsg := "**X-Watch智能探测** 测试消息" +
		"\n如果你在渠道里看到这条消息，说明告警通道配置成功。" +
		"\n时间：" + stamp
	plain := strings.ReplaceAll(testMsg, "**", "")
	var results []string
	if st.AlertWecom && strings.TrimSpace(st.WebhookURL) != "" {
		if postWebhook(st.WebhookURL, st.WecomSecret)(plain) {
			results = append(results, "企业微信:✅")
		} else {
			results = append(results, "企业微信:❌")
		}
	}
	if st.AlertDingtalk && strings.TrimSpace(st.DingTalkURL) != "" {
		if postDingtalk(st.DingTalkURL, st.DingTalkSecret)(plain) {
			results = append(results, "钉钉:✅")
		} else {
			results = append(results, "钉钉:❌")
		}
	}
	if st.AlertFeishu && strings.TrimSpace(st.FeishuURL) != "" {
		if postFeishuTo(st.FeishuURL, st.FeishuSecret)(plain) {
			results = append(results, "飞书:✅")
		} else {
			results = append(results, "飞书:❌")
		}
	}
	if st.AlertCustom && strings.TrimSpace(st.CustomURL) != "" {
		if postCustomWebhook(st.CustomURL)(plain) {
			results = append(results, "自定义:✅")
		} else {
			results = append(results, "自定义:❌")
		}
	}
	if st.AlertEmail && strings.TrimSpace(st.SMTPHost) != "" && strings.TrimSpace(st.EmailTo) != "" {
		if sendEmail(st, strings.Split(st.EmailTo, ","), st.SystemName+" 测试告警 ["+stamp+"]", plain) {
			results = append(results, "邮件:✅")
		} else {
			results = append(results, "邮件:❌")
		}
	}
	if len(results) == 0 {
		fail(w, 400, "未启用任何告警渠道或未填写对应配置")
		return
	}
	writeJSON(w, 200, map[string]any{"ok": "1", "results": results})
}

// maskSecret 敏感字段掩码（保留前后各 2 字符）。
func maskSecret(s string) string {
	if s == "" {
		return ""
	}
	if len(s) <= 4 {
		return "****"
	}
	return s[:2] + "****" + s[len(s)-2:]
}

// uiFiles 允许访问的独立页面与共享静态资源白名单（均需登录）。
// 每个导航入口是独立 HTML 文档：某一页 JS 卡死不会影响其它页打开。
var uiFiles = map[string]string{
	"/overview.html":         "overview.html",
	"/agents.html":           "agents.html",
	"/tasks.html":            "tasks.html",
	"/incidents.html":        "incidents.html",
	"/alerts.html":           "alerts.html",
	"/settings.html":         "settings.html",
	"/about.html":            "about.html",
	"/logs.html":             "logs.html",
	"/screen.html":           "screen.html", // 网络态势大屏
	"/screen.css":            "screen.css",
	"/screen.js":             "screen.js",
	"/screen-cities.js":      "screen-cities.js",
	"/vendor/echarts.min.js": "vendor/echarts.min.js",
	"/vendor/china.json":     "vendor/china.json",
	"/vendor/world.json":     "vendor/world.json", // 全球地图 GeoJSON（离线内置，运行时不联网）
	"/vendor/country-name-zh.json": "vendor/country-name-zh.json", // 全球地图国家名中文映射（离线内置）
	"/common.css":            "common.css",
	"/app.js":                "app.js",
}

// handleUI 提供入口跳转页、八个独立页面及共享 CSS/JS。
func (s *Server) handleUI(w http.ResponseWriter, r *http.Request) {
	name := ""
	if r.URL.Path == "/" {
		name = "index.html"
	} else {
		name = uiFiles[r.URL.Path]
	}
	if name == "" {
		http.NotFound(w, r)
		return
	}
	b, err := fs.ReadFile(s.ui, name)
	if err != nil {
		http.Error(w, "UI resource not found", 500)
		return
	}
	ct := "text/html; charset=utf-8"
	switch {
	case strings.HasSuffix(name, ".css"):
		ct = "text/css; charset=utf-8"
	case strings.HasSuffix(name, ".js"):
		ct = "application/javascript; charset=utf-8"
	case strings.HasSuffix(name, ".json"):
		ct = "application/json; charset=utf-8"
	}
	// 版本号由当前二进制注入，避免前端硬编码后升级仍显示旧值。
	b = bytes.ReplaceAll(b, []byte("{{VERSION}}"), []byte(common.Version))
	w.Header().Set("Content-Type", ct)
	// 所有静态资源禁用强缓存：每次打开都按 ETag 校验，避免升级后浏览器 5 分钟内仍用旧 CSS/JS
	// （曾导致大屏改了别名显示却仍显示旧版时延数字）。ETag 含内容 hash，未变更时返回 304 不浪费流量。
	sum := sha256.Sum256(b)
	etag := `"` + hex.EncodeToString(sum[:8]) + `-` + common.Version + `"`
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write(b)
}
