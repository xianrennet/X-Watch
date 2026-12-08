// 主控本机系统信息与最近 12 小时资源监控（含网络带宽）。
//
// 平台差异收敛在 host_linux.go / host_windows.go / host_other.go，
// 本文件只负责采样调度、历史裁剪、持久化与 HTTP 输出。
package master

import (
	"encoding/json"
	"log"
	"math"
	"net/http"
	"os"
	"runtime"
	"sort"
	"sync"
	"time"
)

const (
	hostSampleInterval = time.Minute
	hostSampleWindow   = 12 * time.Hour
	hostMaxSamples     = int(hostSampleWindow/hostSampleInterval) + 4
	hostMetaKey        = "host_samples"
	hostTimeLayout     = "2006-01-02 15:04:05"
)

// HostInfo 主控本机当前资源快照。
type HostInfo struct {
	Hostname        string  `json:"hostname"`
	OS              string  `json:"os"`
	Kernel          string  `json:"kernel"`
	Arch            string  `json:"arch"`
	CPUModel        string  `json:"cpu_model"`
	CPUCores        int     `json:"cpu_cores"`
	CPUPercent      float64 `json:"cpu_percent"`
	MemTotal        uint64  `json:"mem_total"`
	MemUsed         uint64  `json:"mem_used"`
	MemPercent      float64 `json:"mem_percent"`
	DiskTotal       uint64  `json:"disk_total"`
	DiskUsed        uint64  `json:"disk_used"`
	DiskPercent     float64 `json:"disk_percent"`
	Load            string  `json:"load"`
	UptimeSec       uint64  `json:"uptime_sec"`        // 操作系统开机时长
	MasterUptimeSec uint64  `json:"master_uptime_sec"` // 主控进程运行时长
	GoVersion       string  `json:"go_version"`
	NetRxBytes      uint64  `json:"net_rx_bytes"`   // 全部非回环网卡累计接收字节
	NetTxBytes      uint64  `json:"net_tx_bytes"`   // 全部非回环网卡累计发送字节
	NetRxRate       float64 `json:"net_rx_rate"`    // 本采样周期平均接收速率（字节/秒）
	NetTxRate       float64 `json:"net_tx_rate"`    // 本采样周期平均发送速率（字节/秒）
	NetPercent      float64 `json:"net_percent"`    // 相对 12 小时峰值的「入+出」合计占用（0-100）
	NetRxPercent    float64 `json:"net_rx_percent"` // 入站速率按同一峰值归一化（0-100）
	NetTxPercent    float64 `json:"net_tx_percent"` // 出站速率按同一峰值归一化（0-100）
	NetLinkBps      uint64  `json:"net_link_bps"`   // 网卡标称速率合计（bit/s，0 表示未知）
	UpdatedAt       string  `json:"updated_at"`
}

// HostSample 单个时序采样点（TS 为 unix 毫秒）。
// 带宽以字节/秒原始值落盘；net_rx_p / net_tx_p / net 为相对同一个 12 小时峰值
// 归一化的 0-100 百分比，由 normalizeNet 统一计算，便于与 CPU/内存/硬盘共用一张图。
type HostSample struct {
	TS     int64   `json:"ts"`
	CPU    float64 `json:"cpu"`
	Mem    float64 `json:"mem"`
	Disk   float64 `json:"disk"`
	NetRx  float64 `json:"net_rx"`
	NetTx  float64 `json:"net_tx"`
	NetRxP float64 `json:"net_rx_p"` // 入站曲线
	NetTxP float64 `json:"net_tx_p"` // 出站曲线
	Net    float64 `json:"net"`      // 「入+出」合计（保留兼容）
}

type hostMonitor struct {
	mu      sync.RWMutex
	cur     HostInfo
	hist    []HostSample
	started time.Time
	store   *Store
}

var hostMon = &hostMonitor{started: time.Now()}

func hostPct(used, total uint64) float64 {
	if total == 0 {
		return 0
	}
	v := float64(used) / float64(total) * 100
	if v < 0 {
		v = 0
	}
	if v > 100 {
		v = 100
	}
	return math.Round(v*10) / 10
}

func round1(v float64) float64 {
	if v < 0 {
		v = 0
	}
	if v > 100 {
		v = 100
	}
	return math.Round(v*10) / 10
}

// normalizeNet 把带宽字节/秒按窗口内峰值归一化成 0-100 百分比，
// 这样网卡速率未知的机器（虚拟网卡 / 容器）也能与 CPU/内存/硬盘共用一张百分比图。
// 返回值是本次使用的峰值速率（字节/秒），供前端换算绝对速率。
func normalizeNet(pts []HostSample) float64 {
	peak := 0.0
	for _, p := range pts {
		if v := p.NetRx + p.NetTx; v > peak {
			peak = v
		}
	}
	if peak < 1024 { // 至少按 1 KB/s 缩放，避免完全空闲时除零
		peak = 1024
	}
	for i := range pts {
		pts[i].NetRxP = round1(pts[i].NetRx / peak * 100)
		pts[i].NetTxP = round1(pts[i].NetTx / peak * 100)
		pts[i].Net = round1((pts[i].NetRx + pts[i].NetTx) / peak * 100)
	}
	return peak
}

// collectHostInfo 采集一次快照；CPU 使用率在平台实现里做短间隔双采样。
func collectHostInfo() HostInfo {
	h := HostInfo{Arch: runtime.GOARCH, GoVersion: runtime.Version(), CPUCores: runtime.NumCPU()}
	h.Hostname, _ = os.Hostname()
	h.OS, h.Kernel = hostOS()
	h.CPUModel = hostCPUModel()
	h.Load = hostLoad()
	h.UptimeSec = hostUptimeSec()
	memTotal, memUsed := hostMemory()
	diskTotal, diskUsed := hostDisk()
	h.CPUPercent = round1(hostCPUPercent(300 * time.Millisecond))
	h.MemTotal, h.MemUsed, h.MemPercent = memTotal, memUsed, hostPct(memUsed, memTotal)
	h.DiskTotal, h.DiskUsed, h.DiskPercent = diskTotal, diskUsed, hostPct(diskUsed, diskTotal)
	h.NetRxBytes, h.NetTxBytes, h.NetLinkBps = hostNetBytes()
	h.MasterUptimeSec = uint64(time.Since(hostMon.started).Seconds())
	h.UpdatedAt = time.Now().Format(hostTimeLayout)
	return h
}

// load 绑定存储并从 SQLite meta 表恢复最近 12 小时历史（重启不丢数据）。
func (m *hostMonitor) load(s *Store) {
	m.mu.Lock()
	m.started, m.store = time.Now(), s
	m.mu.Unlock()
	if s == nil || s.db == nil {
		return
	}
	var v string
	if err := s.db.QueryRow(`SELECT v FROM meta WHERE k=?`, hostMetaKey).Scan(&v); err != nil || v == "" {
		return
	}
	var pts []HostSample
	if err := json.Unmarshal([]byte(v), &pts); err != nil {
		log.Printf("[host] 历史采样解析失败: %v", err)
		return
	}
	cut := time.Now().Add(-hostSampleWindow).UnixMilli()
	keep := pts[:0]
	for _, p := range pts {
		if p.TS >= cut {
			keep = append(keep, p)
		}
	}
	normalizeNet(keep)
	m.mu.Lock()
	m.hist = keep
	m.mu.Unlock()
	log.Printf("[host] 已恢复本机资源历史 %d 条（12 小时窗口）", len(keep))
}

// save 把历史写入 meta 表；与业务数据落盘共用同一个 SQLite 连接（WAL）。
func (m *hostMonitor) save() {
	m.mu.RLock()
	st := m.store
	b, err := json.Marshal(m.hist)
	m.mu.RUnlock()
	if err != nil || st == nil || st.db == nil {
		return
	}
	if _, err := st.db.Exec(`INSERT INTO meta(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`,
		hostMetaKey, string(b)); err != nil {
		log.Printf("[host] 保存资源历史失败: %v", err)
	}
}

// hostWatcher 启动即采样一次，之后每 1 分钟采样、每 5 分钟落盘一次，只保留最近 12 小时。
func (s *Server) hostWatcher() {
	var prevRx, prevTx uint64
	var prevAt time.Time
	sample := func() {
		h := collectHostInfo()
		now := time.Now()
		// 相邻两次采样的累计字节差 / 实际间隔，即过去 1 分钟的平均带宽速率。
		// 首次采样尚无基准，速率为 0，一分钟后开始有值。
		if !prevAt.IsZero() {
			dt := now.Sub(prevAt).Seconds()
			if dt > 0 {
				if h.NetRxBytes >= prevRx {
					h.NetRxRate = float64(h.NetRxBytes-prevRx) / dt
				}
				if h.NetTxBytes >= prevTx {
					h.NetTxRate = float64(h.NetTxBytes-prevTx) / dt
				}
			}
		}
		prevRx, prevTx, prevAt = h.NetRxBytes, h.NetTxBytes, now
		p := HostSample{
			TS: now.UnixMilli(), CPU: h.CPUPercent, Mem: h.MemPercent, Disk: h.DiskPercent,
			NetRx: h.NetRxRate, NetTx: h.NetTxRate,
		}
		hostMon.mu.Lock()
		hostMon.hist = append(hostMon.hist, p)
		cut := now.Add(-hostSampleWindow).UnixMilli()
		i := sort.Search(len(hostMon.hist), func(i int) bool { return hostMon.hist[i].TS >= cut })
		if i > 0 {
			hostMon.hist = append([]HostSample(nil), hostMon.hist[i:]...)
		}
		if len(hostMon.hist) > hostMaxSamples {
			hostMon.hist = hostMon.hist[len(hostMon.hist)-hostMaxSamples:]
		}
		normalizeNet(hostMon.hist)
		if n := len(hostMon.hist); n > 0 {
			h.NetPercent = hostMon.hist[n-1].Net
		}
		hostMon.cur = h
		hostMon.mu.Unlock()
	}
	sample()
	tick := time.NewTicker(hostSampleInterval)
	defer tick.Stop()
	saveTick := time.NewTicker(5 * time.Minute)
	defer saveTick.Stop()
	for {
		select {
		case <-tick.C:
			sample()
		case <-saveTick.C:
			hostMon.save()
		}
	}
}

// handleHostInfo GET /api/v1/host：当前快照 + 最近 12 小时时序（含带宽）。
func (s *Server) handleHostInfo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		fail(w, 405, "method not allowed")
		return
	}
	hostMon.mu.RLock()
	cur := hostMon.cur
	hist := append([]HostSample(nil), hostMon.hist...)
	started := hostMon.started.Format(hostTimeLayout)
	hostMon.mu.RUnlock()
	peak := normalizeNet(hist)
	cur.NetRxPercent = round1(cur.NetRxRate / peak * 100)
	cur.NetTxPercent = round1(cur.NetTxRate / peak * 100)
	writeJSON(w, 200, map[string]any{
		"current":        cur,
		"history":        hist,
		"interval_sec":   int(hostSampleInterval.Seconds()),
		"window_hours":   int(hostSampleWindow / time.Hour),
		"net_peak_bps":   peak, // 字节/秒，带宽曲线归一化基准
		"master_started": started,
	})
}
