package master

// 系统时间同步（NTP）：主控定期用 NTP 校准本机系统时钟；开启「节点时间同步」时
// 同时向所有节点下发同一 NTP 地址的校时指令，节点时钟偏差超阈值时也会自动补发。
// 底层 SNTP 与系统时间设置由 internal/timesync 提供。

import (
	"log"
	"sync"
	"time"

	"x-watch/internal/common"
	"x-watch/internal/timesync"
)

type ntpServerDef = timesync.ServerDef

var ntpServers = timesync.Servers

func ntpServerAddr(server, custom string) (string, error) { return timesync.Addr(server, custom) }
func queryNTP(addr string, timeout time.Duration) (time.Time, time.Duration, time.Duration, error) {
	return timesync.Query(addr, timeout)
}
func ntpTime(t time.Time) (uint32, uint32)  { return timesync.Time(t) }
func ntpToTime(secs, frac uint32) time.Time { return timesync.ToTime(secs, frac) }
func setSystemTime(t time.Time) error       { return timesync.SetSystemTime(t) }
func setSystemTZ(tz string) error           { return timesync.SetSystemTZ(tz) }

// agentSyncThreshold 节点时钟偏差超过该值才下发校时指令，避免频繁微调。
const agentSyncThreshold = 30 * time.Second

// timeSyncState 最近一次同步状态（内存镜像，持久化副本在 Settings.TimeSyncStatus）。
type timeSyncState struct {
	mu       sync.Mutex
	lastAt   time.Time
	lastOK   bool
	lastErr  string
	offsetMs int64
	running  bool
}

var tsState timeSyncState

// performTimeSync 执行一次同步：查询 NTP → 设置系统时间/时区 → 更新状态。
func (s *Server) performTimeSync() (ok bool, msg string, offsetMs int64) {
	s.store.Lock()
	cfg := s.store.Data.Settings
	s.store.Unlock()

	addr, err := ntpServerAddr(cfg.TimeSyncServer, cfg.TimeSyncCustom)
	if err != nil {
		return false, err.Error(), 0
	}
	if cfg.TimeSyncTZ != "" {
		if err := setSystemTZ(cfg.TimeSyncTZ); err != nil {
			log.Printf("[timesync] 时区设置失败: %v", err)
		}
	}
	// 主控与节点统一策略：首次失败后再重试 2 次（总计 3 次），仍失败提示手动检查。
	return timesync.SyncWithRetry(addr, 5*time.Second)
}

// syncNow 供 API 与定时器调用，串行执行并更新状态（同时持久化上次同步记录）。
func (s *Server) syncNow() (bool, string, int64) {
	tsState.mu.Lock()
	if tsState.running {
		tsState.mu.Unlock()
		return false, "上一次同步仍在进行中", 0
	}
	tsState.running = true
	tsState.mu.Unlock()

	ok, msg, off := s.performTimeSync()
	now := time.Now()

	tsState.mu.Lock()
	tsState.running = false
	tsState.lastAt = now
	tsState.lastOK = ok
	tsState.lastErr = msg
	tsState.offsetMs = off
	tsState.mu.Unlock()

	s.store.Lock()
	s.store.Data.Settings.TimeSyncStatus = common.TimeSyncStatus{
		LastAtMS: now.UnixMilli(), LastOK: ok, LastMsg: msg, OffsetMs: off,
	}
	s.store.Unlock()

	// 主控每次同步（点「立即同步」或定时同步）都带节点一起同步：
	// 只要开启「节点时间同步」，就向所有节点下发同一 NTP 地址的校时指令。
	// 离线节点指令入队，上线后自动执行；不受按偏差下发的 10 分钟节流限制。
	if _, _, err := s.syncAllAgentsTime(); err != nil {
		log.Printf("[timesync] 下发节点校时指令失败: %v", err)
	}
	return ok, msg, off
}

// syncAllAgentsTime 在开启「节点时间同步」时向所有节点下发校时指令。
// 校时地址与主控一致；离线节点入队，上线后由心跳/WS 取走执行。
// 更新 TimeSyncLastCmd 抑制紧接着按偏差自动下发，避免重复校时。
func (s *Server) syncAllAgentsTime() (queued, online int, err error) {
	s.store.Lock()
	d := s.store.Data
	if !d.Settings.AgentTimeSyncEnabled {
		s.store.Unlock()
		return 0, 0, nil
	}
	addr, err := ntpServerAddr(d.Settings.TimeSyncServer, d.Settings.TimeSyncCustom)
	if err != nil {
		s.store.Unlock()
		return 0, 0, err
	}
	now := time.Now()
	for id, ag := range d.Agents {
		d.PushCommand(id, common.Command{ID: genID("cmd"), Type: "time_sync", NTPAddr: addr})
		s.pushCommandWS(id, d.Commands[id][len(d.Commands[id])-1])
		ag.TimeSyncLastCmd = now
		queued++
		if ag.Online {
			online++
		}
	}
	s.store.Unlock()
	if queued > 0 {
		log.Printf("[timesync] 已向 %d 个节点下发校时指令（在线 %d，NTP %s）", queued, online, addr)
	}
	return queued, online, nil
}

// timeSyncWatcher 按配置的间隔自动同步。间隔变更在下一轮生效。
func (s *Server) timeSyncWatcher() {
	check := func() time.Duration {
		s.store.Lock()
		en := s.store.Data.Settings.TimeSyncEnabled
		min := s.store.Data.Settings.TimeSyncInterval
		s.store.Unlock()
		if !en {
			return 30 * time.Second
		}
		if min < 1 || min > 1440 {
			min = 720
		}
		return time.Duration(min) * time.Minute
	}
	next := check()
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	lastRun := time.Now()
	for range t.C {
		if time.Since(lastRun) < next {
			continue
		}
		s.store.Lock()
		en := s.store.Data.Settings.TimeSyncEnabled
		s.store.Unlock()
		if en {
			log.Printf("[timesync] 执行定时同步…")
			s.syncNow()
		}
		lastRun = time.Now()
		next = check()
	}
}
