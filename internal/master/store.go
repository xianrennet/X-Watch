package master

import (
	"crypto/rand"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"x-watch/internal/common"
)

// migrateLegacyDB 旧版库文件（dialtest.db）自动改名为 x-watch.db，升级后历史数据不丢。
func migrateLegacyDB(dbPath string) {
	if dbPath == "" {
		return
	}
	if _, err := os.Stat(dbPath); err == nil {
		return // 新库已存在，无需处理
	}
	dir := filepath.Dir(dbPath)
	old := filepath.Join(dir, "dialtest.db")
	if _, err := os.Stat(old); err != nil {
		return
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if _, err := os.Stat(old + suffix); err != nil {
			continue
		}
		if err := os.Rename(old+suffix, dbPath+suffix); err != nil {
			log.Printf("[db] 旧库文件迁移失败 %s: %v", old+suffix, err)
			return
		}
	}
	log.Printf("[db] 已将旧库 %s 迁移为 %s", old, dbPath)
}

// FailState 主控侧维护的告警状态。
type FailState struct {
	Alerted        bool   `json:"alerted"`
	IncidentID     string `json:"incident_id"`
	LatAlerted     bool   `json:"lat_alerted"`  // 延迟阈值告警中
	SSLAlerted     bool   `json:"ssl_alerted"`  // SSL 证书剩余天数告警中
	LossStreak     int    `json:"loss_streak"`  // 连续丢包超阈值次数
	LossAlerted    bool   `json:"loss_alerted"` // 丢包阈值告警中
	LossIncidentID string `json:"loss_incident_id"`
}

// AgentAlertState 节点级告警状态（心跳离线等，key: agentID）。
type AgentAlertState struct {
	OfflineAlerted bool `json:"offline_alerted"` // 节点离线告警中
}

// manualMTRResultView 手动 MTR 结果展示视图：在原始上报字段上补充来源/目标节点的名称与公网出口地址，
// 便于内网节点从公网定位（与故障事件 nodeIPDesc 同一口径）。仅用于 GET 响应，不影响采集链路。
type manualMTRResultView struct {
	common.MTRResult
	FromName   string `json:"from_name"`   // 执行采集节点展示名
	FromPublic string `json:"from_public"` // 执行采集节点公网出口（内网时附带）
	ToName     string `json:"to_name"`     // 目标节点展示名（仅 node: 目标 / 反向源节点）
	ToPublic   string `json:"to_public"`   // 目标节点公网出口
}

// manualMTRJobView 会话视图（逐字段列出，避免嵌入结构与 Results 同名字段冲突）。
type manualMTRJobView struct {
	ID        string                `json:"id"`
	TaskID    string                `json:"task_id"`
	TaskName  string                `json:"task_name"`
	Direction string                `json:"direction"`
	Target    string                `json:"target"`
	Sources   []string              `json:"sources"`
	CreatedAt time.Time             `json:"created_at"`
	Expected  int                   `json:"expected"`
	Note      string                `json:"note"`
	Results   []manualMTRResultView `json:"results"`
}

// ManualMTRJob 手动 MTR 采集会话：由任务列表的「正向/反向/双向 MTR」按钮触发。
// 不持久化（重启后清空），IncidentID 使用 "mjob:" 前缀以便上报时分流到会话而非故障事件。
type ManualMTRJob struct {
	ID        string             `json:"id"`
	TaskID    string             `json:"task_id"`
	TaskName  string             `json:"task_name"`
	Direction string             `json:"direction"`            // forward | reverse | both
	Target    string             `json:"target"`               // 任务原始目标（用于展示）
	IPVersion string             `json:"ip_version,omitempty"` // 任务地址族（回程反查/下发按族选地址）
	Sources   []string           `json:"sources"`              // 执行节点 ID（用于展示）
	CreatedAt time.Time          `json:"created_at"`
	Expected  int                `json:"expected"` // 期望采集结果数
	Note      string             `json:"note"`     // 说明（如外部目标无回程）
	Results   []common.MTRResult `json:"results"`
}

// Data 主控全部状态（内存工作集，变更后由 Store 异步落盘到 SQLite）。
type Data struct {
	Settings    common.Settings                 `json:"settings"`
	Agents      map[string]*common.Agent        `json:"agents"`
	Tasks       map[string]*common.Task         `json:"tasks"`
	Incidents   []*common.Incident              `json:"incidents"`
	Alerts      []common.Alert                  `json:"alerts"`
	Commands    map[string][]common.Command     `json:"commands"`     // agentID -> 待下发指令队列
	Results     map[string][]common.ProbeResult `json:"results"`      // key: taskID|agentID, 环形缓存
	FailStates  map[string]*FailState           `json:"fail_states"`  // key: taskID|agentID
	AgentAlerts map[string]*AgentAlertState     `json:"agent_alerts"` // key: agentID，节点级告警状态
	Removed     map[string]int64                `json:"removed"`      // 已卸载删除的 agentID -> 时间戳，拒绝其重新注册
	ManualMTRs  map[string]*ManualMTRJob        `json:"-"`            // 手动 MTR 采集会话（内存态，不持久化）

	pending            []common.ProbeResult // 待追加到 results 表的新结果
	pendingAgentSample []common.AgentSample // 待追加到 agent_samples 表的节点资源采样
	agentSampleAt      map[string]int64     // agentID -> 上次写入的整分钟时间戳（同一分钟只留一条）
	pruneBefore        time.Time            // 待清理的结果时间点

	exportQueue []rwMetric       // 待导出到 remote write 的时序样本（内存态，不持久化）
	exportState RemoteWriteState // 导出状态（内存态）
}

// tableState 上次落盘的表指纹，内容未变则跳过写库。
type tableState struct {
	hash  uint64
	count int
}

// Store 线程安全存储（内存 + SQLite 持久化）。
type Store struct {
	mu   sync.Mutex
	db   *sqlDB
	path string
	Data *Data

	dirty chan struct{}

	lastSettings string
	stAgents     tableState
	stTasks      tableState
	stIncidents  tableState
	stAlerts     tableState
	stFails      tableState
}

// Open 打开（或初始化）数据库并加载全部状态。
func Open(dbPath string) (*Store, error) {
	migrateLegacyDB(dbPath)
	db, err := openDatabase(dbPath)
	if err != nil {
		return nil, err
	}
	d, err := loadState(db)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	s := &Store{
		db:    db,
		path:  dbPath,
		Data:  d,
		dirty: make(chan struct{}, 1),
	}
	// 系统日志使用同一个 SQLite 文件的独立表，启动即绑定并开始按策略清理旧日志。
	installSysLogDB(db)
	// 旧版 master.json 自动迁移
	legacy := filepath.Join(filepath.Dir(dbPath), "master.json")
	s.tryImportLegacyJSON(legacy)

	go s.persistLoop()
	return s, nil
}

func defaultData() *Data {
	return &Data{
		Settings: common.Settings{
			SystemName:      "X-Watch智能探测",
			Token:           genToken(),
			RetentionDays:   7,
			LossThreshold:   100,  // 默认 100% 丢包才判定故障
			PingCount:       10,   // 默认 Ping 快连 10 包
			DefaultInterval: 60,   // 默认拨测间隔 1 分钟
			DefaultLatency:  3000, // 默认延迟告警阈值 3000ms
			DefaultSSLDays:  30,   // 默认 SSL 证书剩余告警 30 天
			DefaultFail:     3,    // 默认连续失败 3 次触发告警
			DefaultOK:       2,    // 默认连续成功 2 次判定恢复
			// 三个开关默认开启：内网节点公网回程探测、主控自动校时、节点时间同步仲裁。
			// 对分布式/ARM 节点尤为关键——时钟偏差会直接导致 HMAC 心跳被拒、节点不上线。
			ReversePublic:        true,
			TimeSyncEnabled:      true,
			AgentTimeSyncEnabled: true,
			TimeSyncServer:       "default",
			TimeSyncInterval:     720, // 默认每 12 小时校准一次主控时钟
		},
		Agents:        map[string]*common.Agent{},
		Tasks:         map[string]*common.Task{},
		Commands:      map[string][]common.Command{},
		Results:       map[string][]common.ProbeResult{},
		FailStates:    map[string]*FailState{},
		AgentAlerts:   map[string]*AgentAlertState{},
		Removed:       map[string]int64{},
		ManualMTRs:    map[string]*ManualMTRJob{},
		agentSampleAt: map[string]int64{},
		Alerts:        []common.Alert{},
	}
}

func genToken() string {
	const chars = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	out := make([]byte, 24)
	for i := range out {
		out[i] = chars[int(b[i])%len(chars)]
	}
	return string(out)
}

// Lock 加锁（配合 Data 直接访问）。
func (s *Store) Lock() { s.mu.Lock() }

// Unlock 解锁并触发异步落盘（合并短时间内的多次写入）。
func (s *Store) Unlock() {
	s.mu.Unlock()
	s.wake()
}

func (s *Store) wake() {
	select {
	case s.dirty <- struct{}{}:
	default: // 已有待处理信号，无需重复
	}
}

// persistLoop 后台落盘协程：收到信号后合并 300ms 内的多次变更再写库。
func (s *Store) persistLoop() {
	for range s.dirty {
		time.Sleep(300 * time.Millisecond)
		select {
		case <-s.dirty: // 合并期间的信号
		default:
		}
		if err := s.flush(); err != nil {
			log.Printf("[store] 写入数据库失败: %v", err)
		}
	}
}

// Close 落盘后关闭数据库。
func (s *Store) Close() error {
	s.mu.Lock()
	s.mu.Unlock()
	if err := s.flush(); err != nil {
		return err
	}
	return s.db.Close()
}

// Path 数据库文件路径。
func (s *Store) Path() string { return s.path }

// SetToken 覆盖 Agent 接入令牌（-token 启动参数用）。
func (s *Store) SetToken(tok string) {
	s.Lock()
	s.Data.Settings.Token = tok
	s.Unlock()
}

// AppendResult 追加拨测结果（环形缓存）。需持有锁。
func (d *Data) AppendResult(r common.ProbeResult) {
	// 丢包率夹取到 0~100：个别旧版 Agent / 本地化 ping 输出解析可能上报越界值，
	// 不修正会让图表轴标注出现「丢包110%」这类不合理文字
	if r.LossPct < 0 {
		r.LossPct = 0
	} else if r.LossPct > 100 {
		r.LossPct = 100
	}
	key := r.TaskID + "|" + r.AgentID
	d.Results[key] = append(d.Results[key], r)
	if len(d.Results[key]) > maxResultsPerKey {
		d.Results[key] = d.Results[key][len(d.Results[key])-maxResultsPerKey:]
	}
	d.pending = append(d.pending, r)
	// remote write：纳入时序导出队列（开关在导出器侧判断，未启用时仅短暂驻留内存）
	d.queueProbeMetrics(r)
}

// AppendAgentSample 记录节点资源采样：心跳每 5 秒一次，按整分钟归并，每分钟每节点只留一条。
// 需持有锁。
func (d *Data) AppendAgentSample(agentID string, si *common.SysInfo, now time.Time) {
	if si == nil || agentID == "" {
		return
	}
	if d.agentSampleAt == nil {
		d.agentSampleAt = map[string]int64{}
	}
	ts := now.Truncate(time.Minute).UnixMilli()
	if d.agentSampleAt[agentID] == ts {
		return
	}
	d.agentSampleAt[agentID] = ts
	var mem float64
	if si.MemTotal > 0 {
		mem = float64(si.MemUsed) / float64(si.MemTotal) * 100
		if mem < 0 {
			mem = 0
		}
	}
	clip := func(v float64) float64 {
		if v < 0 || v != v { // NaN 直接归零
			return 0
		}
		return v
	}
	clipDevs := func(in []common.DevRate) []common.DevRate {
		if len(in) == 0 {
			return nil
		}
		out := make([]common.DevRate, 0, len(in))
		for _, v := range in {
			if v.Name == "" {
				continue
			}
			out = append(out, common.DevRate{Name: v.Name, A: clip(v.A), B: clip(v.B)})
			if len(out) >= 16 { // 防止设备过多导致历史数据膨胀
				break
			}
		}
		return out
	}
	// 按分区使用率：与磁盘 IO 同样限制 16 个分区，防止历史数据膨胀。
	clipVols := func(in []common.DiskVol) []common.DiskVol {
		if len(in) == 0 {
			return nil
		}
		out := make([]common.DiskVol, 0, len(in))
		for _, v := range in {
			if v.Name == "" || v.Total == 0 {
				continue
			}
			p := v.Percent
			if p < 0 || p != p {
				p = 0
			} else if p > 100 {
				p = 100
			}
			out = append(out, common.DiskVol{Name: v.Name, Used: v.Used, Total: v.Total, Percent: p})
			if len(out) >= 16 {
				break
			}
		}
		return out
	}
	sample := common.AgentSample{
		AgentID:   agentID,
		TS:        ts,
		CPU:       clip(si.CPUPercent),
		Mem:       clip(mem),
		NetRx:     clip(si.NetRxRate),
		NetTx:     clip(si.NetTxRate),
		DiskRead:  clip(si.DiskReadRate),
		DiskWrite: clip(si.DiskWriteRate),
		CPUTemp:   clip(si.CPUTemp),
		GPUTemp:   clip(si.GPUTemp),
		BoardTemp: clip(si.BoardTemp),
		DiskTemp:  clip(si.DiskTemp),
		NetIfs:    clipDevs(si.NetIfRate),
		Disks:     clipDevs(si.DiskIORate),
		DiskUsage: clipVols(si.DiskVols),
	}
	d.pendingAgentSample = append(d.pendingAgentSample, sample)
	// remote write：节点资源采样纳入时序导出队列
	d.queueAgentSampleMetrics(agentID, sample)
}

// PushCommand 入队指令。需持有锁。
func (d *Data) PushCommand(agentID string, c common.Command) {
	d.Commands[agentID] = append(d.Commands[agentID], c)
}

// PopCommands 取走节点全部待下发指令。需持有锁。
func (d *Data) PopCommands(agentID string) []common.Command {
	cs := d.Commands[agentID]
	d.Commands[agentID] = nil
	return cs
}

// AddAlert 记录告警。需持有锁。
func (d *Data) AddAlert(a common.Alert) {
	d.Alerts = append([]common.Alert{a}, d.Alerts...)
	if len(d.Alerts) > maxAlerts {
		d.Alerts = d.Alerts[:maxAlerts]
	}
}

// AddIncident 记录故障事件。需持有锁。
func (d *Data) AddIncident(inc *common.Incident) {
	d.Incidents = append([]*common.Incident{inc}, d.Incidents...)
	if len(d.Incidents) > maxIncidents {
		d.Incidents = d.Incidents[:maxIncidents]
	}
}

// RetentionCutoff 按保留天数（1-180，默认 7）计算过期时间点。需持有锁。
func (d *Data) RetentionCutoff() time.Time {
	days := d.Settings.RetentionDays
	if days < 1 {
		days = 7
	}
	if days > 180 {
		days = 180
	}
	return time.Now().AddDate(0, 0, -days)
}

// ApplyRetention 按保留时长清理过期监测数据。需持有锁。
func (d *Data) ApplyRetention() int {
	cutoff := d.RetentionCutoff()
	d.pruneBefore = cutoff
	n := 0
	for key, rs := range d.Results {
		kept := rs[:0]
		for _, r := range rs {
			if r.TS.After(cutoff) {
				kept = append(kept, r)
			} else {
				n++
			}
		}
		if len(kept) == 0 {
			delete(d.Results, key)
		} else {
			d.Results[key] = kept
		}
	}
	if len(d.pendingAgentSample) > 0 {
		keptSamples := d.pendingAgentSample[:0]
		for _, s := range d.pendingAgentSample {
			if time.UnixMilli(s.TS).After(cutoff) {
				keptSamples = append(keptSamples, s)
			} else {
				n++
			}
		}
		d.pendingAgentSample = keptSamples
	}
	keptAlerts := d.Alerts[:0]
	for _, a := range d.Alerts {
		if a.Time.After(cutoff) {
			keptAlerts = append(keptAlerts, a)
		} else {
			n++
		}
	}
	d.Alerts = keptAlerts
	keptIncs := d.Incidents[:0]
	for _, inc := range d.Incidents {
		if inc.StartedAt.After(cutoff) {
			keptIncs = append(keptIncs, inc)
		} else {
			n++
		}
	}
	d.Incidents = keptIncs
	return n
}

// AgentName 取节点展示名。需持有锁。
func (d *Data) AgentName(id string) string {
	if a, ok := d.Agents[id]; ok {
		if a.Name != "" {
			return a.Name
		}
		return a.Hostname
	}
	return id
}

// ResolveTarget 解析任务目标：node:<agentID> 解析为该节点 IP，否则原样返回。需持有锁。
func (d *Data) ResolveTarget(target string) (string, string) {
	addr, name, _ := d.ResolveTargetFor(target, "")
	return addr, name
}

// ResolveTargetFor 解析任务目标（自动地址族）。需持有锁。
func (d *Data) ResolveTargetFor(target, srcID string) (string, string, bool) {
	return d.ResolveTargetForFamily(target, srcID, common.IPVersionAuto)
}

// ResolveTargetForFamily 按地址族解析任务目标（考虑「回程探测-用公网」开关）。
// family=ipv4/ipv6 时只选对应族地址，双栈节点也能被指定为 IPv6 目标；
// 自动模式保持原行为：IPv4 优先，仅 IPv6 节点回退到 IP6。
// 目标为私网地址且开启回程公网探测时，改用同族公网出口（源节点自身除外）。
// 返回 (地址, 节点名, 是否改用了公网出口)。需持有锁。
func (d *Data) ResolveTargetForFamily(target, srcID, family string) (string, string, bool) {
	const prefix = "node:"
	if len(target) <= len(prefix) || target[:len(prefix)] != prefix {
		return target, target, false
	}
	id := target[len(prefix):]
	a, ok := d.Agents[id]
	if !ok {
		return "", d.AgentName(id), false
	}
	family = common.NormalizeIPVersion(family)
	ip := pickAgentIP(a, family)
	if ip == "" {
		return "", d.AgentName(id), false
	}
	if srcID != id && isPrivateIP(ip) {
		enabled := d.Settings.ReversePublic
		if a.ReversePublic != nil {
			enabled = *a.ReversePublic
		}
		if enabled {
			if pub := pickPublicIP(a, family, ip); pub != "" && !isPrivateIP(pub) {
				return pub, d.AgentName(id), true
			}
		}
	}
	return ip, d.AgentName(id), false
}

// pickAgentIP 按地址族从节点上报地址中选一个可用目标。
func pickAgentIP(a *common.Agent, family string) string {
	switch family {
	case common.IPVersionIPv6:
		if isIPv6Addr(a.IP6) {
			return a.IP6
		}
		if isIPv6Addr(a.IP) {
			return a.IP
		}
		if isIPv6Addr(a.PublicIP6) {
			return a.PublicIP6
		}
		return ""
	case common.IPVersionIPv4:
		if a.IP != "" && !isIPv6Addr(a.IP) {
			return a.IP
		}
		if a.PublicIP != "" && !isIPv6Addr(a.PublicIP) {
			return a.PublicIP
		}
		return ""
	default:
		if a.IP != "" {
			return a.IP
		}
		if a.IP6 != "" {
			return a.IP6
		}
		return a.PublicIP
	}
}

// pickPublicIP 按地址族选公网出口：显式族只取同族；自动模式先 IPv4 后 IPv6。
func pickPublicIP(a *common.Agent, family, current string) string {
	switch family {
	case common.IPVersionIPv6:
		if a.PublicIP6 != "" && a.PublicIP6 != current {
			return a.PublicIP6
		}
		return ""
	case common.IPVersionIPv4:
		if a.PublicIP != "" && a.PublicIP != current {
			return a.PublicIP
		}
		return ""
	default:
		if isIPv6Addr(current) {
			if a.PublicIP6 != "" && a.PublicIP6 != current {
				return a.PublicIP6
			}
			return ""
		}
		if a.PublicIP != "" && a.PublicIP != current {
			return a.PublicIP
		}
		if a.PublicIP6 != "" && a.PublicIP6 != current {
			return a.PublicIP6
		}
		return ""
	}
}

func isIPv6Addr(s string) bool {
	ip := net.ParseIP(strings.TrimSpace(s))
	return ip != nil && ip.To4() == nil
}
