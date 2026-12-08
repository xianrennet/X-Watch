package master

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"x-watch/internal/common"

	_ "modernc.org/sqlite" // 纯 Go SQLite 驱动，无需 CGO，便于交叉编译单文件
)

// sqlDB 便于在 store.go 中引用而不必再导入 database/sql。
type sqlDB = sql.DB

// 容量上限
const (
	// maxResultsPerKey 每个 任务+节点 保留的最近采样条数。
	// 2880 条：300s 间隔约 10 天、60s 间隔约 2 天，与数据保留时长设置联动展示。
	maxResultsPerKey = 2880
	maxAlerts        = 500
	maxIncidents     = 300
)

// schemaStmts 建表语句（settings 等结构化配置全部落地 SQLite）。
var schemaStmts = []string{
	`CREATE TABLE IF NOT EXISTS kv (k TEXT PRIMARY KEY, v TEXT NOT NULL)`,
	`CREATE TABLE IF NOT EXISTS agents (id TEXT PRIMARY KEY, data TEXT NOT NULL, ts INTEGER NOT NULL DEFAULT 0)`,
	`CREATE TABLE IF NOT EXISTS tasks (id TEXT PRIMARY KEY, data TEXT NOT NULL)`,
	`CREATE TABLE IF NOT EXISTS incidents (id TEXT PRIMARY KEY, data TEXT NOT NULL, ts INTEGER NOT NULL DEFAULT 0)`,
	`CREATE TABLE IF NOT EXISTS alerts (id TEXT PRIMARY KEY, data TEXT NOT NULL, ts INTEGER NOT NULL DEFAULT 0)`,
	`CREATE TABLE IF NOT EXISTS fail_states (k TEXT PRIMARY KEY, data TEXT NOT NULL)`,
	`CREATE TABLE IF NOT EXISTS commands (agent_id TEXT NOT NULL, ord INTEGER NOT NULL, data TEXT NOT NULL, PRIMARY KEY(agent_id, ord))`,
	`CREATE TABLE IF NOT EXISTS results (task_id TEXT NOT NULL, agent_id TEXT NOT NULL, ts INTEGER NOT NULL, data TEXT NOT NULL, PRIMARY KEY(task_id, agent_id, ts))`,
	`CREATE INDEX IF NOT EXISTS idx_results_ts ON results(ts)`,
	// 节点资源历史：每分钟一条，与拨测数据共用监控保留时长设置。
	`CREATE TABLE IF NOT EXISTS agent_samples (agent_id TEXT NOT NULL, ts INTEGER NOT NULL, data TEXT NOT NULL, PRIMARY KEY(agent_id, ts))`,
	`CREATE INDEX IF NOT EXISTS idx_agent_samples_ts ON agent_samples(ts)`,
	`CREATE TABLE IF NOT EXISTS meta (k TEXT PRIMARY KEY, v TEXT NOT NULL)`,
	// 系统日志：独立于监控数据，按时间倒序分页查询；日志写入不经过 Store 的内存快照。
	`CREATE TABLE IF NOT EXISTS syslogs (id INTEGER PRIMARY KEY AUTOINCREMENT, ts INTEGER NOT NULL, level TEXT NOT NULL, module TEXT NOT NULL, message TEXT NOT NULL, ip TEXT NOT NULL DEFAULT '')`,
	`CREATE INDEX IF NOT EXISTS idx_syslogs_ts ON syslogs(ts DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_syslogs_level ON syslogs(level)`,
}

// openDatabase 打开（并按需初始化）SQLite 数据库。
func openDatabase(path string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	dsn := filepath.ToSlash(path)
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	dsn += sep + "_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(2)
	db.SetConnMaxIdleTime(5 * time.Minute)
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, err
	}
	for _, stmt := range schemaStmts {
		if _, err := db.Exec(stmt); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("初始化数据表失败: %v (%s)", err, stmt)
		}
	}
	return db, nil
}

// ---------- 加载 ----------

// loadState 从数据库加载全部状态到内存。
func loadState(db *sql.DB) (*Data, error) {
	d := defaultData()

	// 全局设置（缺失字段沿用默认值，便于版本升级）
	var sjson string
	if err := db.QueryRow(`SELECT v FROM kv WHERE k='settings'`).Scan(&sjson); err == nil && sjson != "" {
		if err := json.Unmarshal([]byte(sjson), &d.Settings); err != nil {
			log.Printf("[store] 设置解析失败，使用默认值: %v", err)
		} else if d.Settings.Token != "" {
			// 新版落盘为 ENC[...] 密文；内存中还原为明文供鉴权使用。
			// 旧库仍是明文令牌：保持可用，下次落盘时自动加密。
			if plain, ok := decryptSecret(d.Settings.Token); ok {
				d.Settings.Token = plain
			} else if isCipher(d.Settings.Token) {
				log.Printf("[store] 数据库中的 Agent 令牌无法解密，已保留原值；请在设置页重置令牌")
			}
		}
		// 旧版默认同步间隔为 60 分钟；按最新要求统一迁移到 12 小时。
		if d.Settings.TimeSyncInterval == 0 || d.Settings.TimeSyncInterval == 60 {
			d.Settings.TimeSyncInterval = 720
		}
	}

	// 一次性迁移：把「内网节点公网回程探测 / 主控自动校时 / 节点时间同步仲裁」
	// 三个开关升级为默认开启。bool 字段无法区分「从未设置」与「用户主动关闭」，
	// 因此借助 kv 标记只在升级到本版本时应用一次；之后用户如何切换都完全保留。
	// 新安装的库本身没有 settings 记录，上面的 defaultData 已默认开启，无需迁移。
	var migrated string
	if err := db.QueryRow(`SELECT v FROM kv WHERE k='defaults_v2_migrated'`).Scan(&migrated); err != nil || migrated != "1" {
		d.Settings.ReversePublic = true
		d.Settings.TimeSyncEnabled = true
		d.Settings.AgentTimeSyncEnabled = true
		if d.Settings.TimeSyncServer == "" {
			d.Settings.TimeSyncServer = "default"
		}
		if _, err := db.Exec(`INSERT OR REPLACE INTO kv(k,v) VALUES('defaults_v2_migrated','1')`); err != nil {
			log.Printf("[store] 记录默认设置迁移标记失败: %v", err)
		}
	}

	// 节点
	if rows, err := db.Query(`SELECT id, data FROM agents`); err == nil {
		for rows.Next() {
			var id, data string
			if rows.Scan(&id, &data) == nil {
				var a common.Agent
				if json.Unmarshal([]byte(data), &a) == nil {
					a.Online = false // 启动后等待心跳恢复
					d.Agents[id] = &a
				}
			}
		}
		_ = rows.Close()
	}

	// 任务
	if rows, err := db.Query(`SELECT id, data FROM tasks`); err == nil {
		for rows.Next() {
			var id, data string
			if rows.Scan(&id, &data) == nil {
				var t common.Task
				if json.Unmarshal([]byte(data), &t) == nil {
					d.Tasks[id] = &t
				}
			}
		}
		_ = rows.Close()
	}

	// 故障事件
	if rows, err := db.Query(`SELECT id, data FROM incidents ORDER BY ts DESC`); err == nil {
		for rows.Next() {
			var id, data string
			if rows.Scan(&id, &data) == nil {
				var inc common.Incident
				if json.Unmarshal([]byte(data), &inc) == nil {
					d.Incidents = append(d.Incidents, &inc)
				}
			}
		}
		_ = rows.Close()
	}

	// 告警记录
	if rows, err := db.Query(`SELECT id, data FROM alerts ORDER BY ts DESC`); err == nil {
		for rows.Next() {
			var id, data string
			if rows.Scan(&id, &data) == nil {
				var a common.Alert
				if json.Unmarshal([]byte(data), &a) == nil {
					d.Alerts = append(d.Alerts, a)
				}
			}
		}
		_ = rows.Close()
	}

	// 告警状态机（"agent|" 前缀为节点级告警状态）
	if rows, err := db.Query(`SELECT k, data FROM fail_states`); err == nil {
		for rows.Next() {
			var k, data string
			if rows.Scan(&k, &data) == nil {
				// 已卸载删除的节点记录（拒绝其重新注册）
				if strings.HasPrefix(k, "removed|") {
					var ts int64
					_ = json.Unmarshal([]byte(data), &ts)
					d.Removed[strings.TrimPrefix(k, "removed|")] = ts
					continue
				}
				if strings.HasPrefix(k, "agent|") {
					var as AgentAlertState
					if json.Unmarshal([]byte(data), &as) == nil {
						d.AgentAlerts[strings.TrimPrefix(k, "agent|")] = &as
					}
					continue
				}
				var fs FailState
				if json.Unmarshal([]byte(data), &fs) == nil {
					d.FailStates[k] = &fs
				}
			}
		}
		_ = rows.Close()
	}

	// 待下发指令
	if rows, err := db.Query(`SELECT agent_id, data FROM commands ORDER BY agent_id, ord`); err == nil {
		for rows.Next() {
			var aid, data string
			if rows.Scan(&aid, &data) == nil {
				var c common.Command
				if json.Unmarshal([]byte(data), &c) == nil {
					d.Commands[aid] = append(d.Commands[aid], c)
				}
			}
		}
		_ = rows.Close()
	}

	// 拨测结果：每个 任务+节点 只取最近 maxResultsPerKey 条
	q := `SELECT task_id, agent_id, data FROM (
	        SELECT task_id, agent_id, ts, data, ROW_NUMBER() OVER (
	          PARTITION BY task_id, agent_id ORDER BY ts DESC) rn
	        FROM results
	      ) WHERE rn <= ? ORDER BY ts ASC`
	rows, err := db.Query(q, maxResultsPerKey)
	if err != nil {
		log.Printf("[store] 读取历史拨测数据失败: %v", err)
		return d, nil
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var tid, aid, data string
		if rows.Scan(&tid, &aid, &data) == nil {
			var r common.ProbeResult
			if json.Unmarshal([]byte(data), &r) == nil {
				key := tid + "|" + aid
				d.Results[key] = append(d.Results[key], r)
			}
		}
	}
	// 迁移：老版本任务只存了 IssueNodeDeleted（展示名），没有 DeletedNodeIDs（ID 快照）。
	// 用 d.Removed ∩ Sources 补全，使升级后胶囊标记也能稳定显示。
	for _, t := range d.Tasks {
		if len(t.IssueNodeDeleted) == 0 || len(t.DeletedNodeIDs) > 0 {
			continue
		}
		for _, src := range t.Sources {
			if _, removed := d.Removed[src]; removed {
				t.DeletedNodeIDs = append(t.DeletedNodeIDs, src)
			}
		}
		sort.Strings(t.DeletedNodeIDs)
	}
	return d, nil
}

// tryImportLegacyJSON 迁移旧版 master.json 数据（仅当数据库为空时）。
func (s *Store) tryImportLegacyJSON(legacyPath string) bool {
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM kv`).Scan(&n); err != nil || n > 0 {
		return false
	}
	raw, err := os.ReadFile(legacyPath)
	if err != nil {
		return false
	}
	legacy := defaultData()
	if err := json.Unmarshal(raw, legacy); err != nil {
		log.Printf("[store] 旧数据文件解析失败，跳过迁移: %v", err)
		return false
	}
	s.Data = legacy
	if err := s.flush(); err != nil {
		log.Printf("[store] 旧数据迁移失败: %v", err)
		return false
	}
	_ = os.Rename(legacyPath, legacyPath+".bak")
	log.Printf("[store] 已将旧版 master.json 迁移到 SQLite（原文件备份为 master.json.bak）")
	return true
}

// ---------- 落盘 ----------

// tableSnap 单表快照（已序列化，避免持锁写盘）。
type tableSnap struct {
	rows  []kvRow
	hash  uint64
	count int
}

type kvRow struct {
	Key  string
	Data string
	TS   int64
}

type cmdRow struct {
	AgentID string
	Ord     int
	Data    string
}

func hashRows(rows []kvRow) uint64 {
	h := fnv.New64a()
	sort.Slice(rows, func(i, j int) bool { return rows[i].Key < rows[j].Key })
	for _, r := range rows {
		_, _ = h.Write([]byte(r.Key))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(r.Data))
		_, _ = h.Write([]byte{0})
	}
	return h.Sum64()
}

// dbSnapshot 一次落盘的全部数据（序列化后、不持锁写库）。
type dbSnapshot struct {
	settings     string
	agents       tableSnap
	tasks        tableSnap
	incidents    tableSnap
	alerts       tableSnap
	fails        tableSnap
	commands     []cmdRow
	results      []common.ProbeResult
	agentSamples []common.AgentSample
	pruneBefore  time.Time
}

// flush 将内存状态写入 SQLite（持锁序列化、释放锁后写库）。
func (s *Store) flush() error {
	s.mu.Lock()
	d := s.Data

	// 令牌只以密文落盘；内存中始终是明文，供心跳鉴权与安装命令使用。
	settingsOnDisk := d.Settings
	settingsOnDisk.Token = encryptSecret(settingsOnDisk.Token)
	settingsJSON, _ := json.Marshal(settingsOnDisk)
	snapSettings := string(settingsJSON)

	agents := make([]kvRow, 0, len(d.Agents))
	for id, a := range d.Agents {
		b, _ := json.Marshal(a)
		agents = append(agents, kvRow{Key: id, Data: string(b), TS: a.LastSeen.UnixMilli()})
	}
	tasks := make([]kvRow, 0, len(d.Tasks))
	for id, t := range d.Tasks {
		b, _ := json.Marshal(t)
		tasks = append(tasks, kvRow{Key: id, Data: string(b)})
	}
	incidents := make([]kvRow, 0, len(d.Incidents))
	for _, inc := range d.Incidents {
		b, _ := json.Marshal(inc)
		incidents = append(incidents, kvRow{Key: inc.ID, Data: string(b), TS: inc.StartedAt.UnixMilli()})
	}
	alerts := make([]kvRow, 0, len(d.Alerts))
	for _, a := range d.Alerts {
		b, _ := json.Marshal(a)
		alerts = append(alerts, kvRow{Key: a.ID, Data: string(b), TS: a.Time.UnixMilli()})
	}
	fails := make([]kvRow, 0, len(d.FailStates)+len(d.AgentAlerts)+len(d.Removed))
	for k, f := range d.FailStates {
		b, _ := json.Marshal(f)
		fails = append(fails, kvRow{Key: k, Data: string(b)})
	}
	for id, a := range d.AgentAlerts {
		b, _ := json.Marshal(a)
		fails = append(fails, kvRow{Key: "agent|" + id, Data: string(b)})
	}
	for id, ts := range d.Removed {
		b, _ := json.Marshal(ts)
		fails = append(fails, kvRow{Key: "removed|" + id, Data: string(b)})
	}
	var cmds []cmdRow
	for aid, cs := range d.Commands {
		for i, c := range cs {
			b, _ := json.Marshal(c)
			cmds = append(cmds, cmdRow{AgentID: aid, Ord: i, Data: string(b)})
		}
	}
	pending := d.pending
	d.pending = nil
	samples := d.pendingAgentSample
	d.pendingAgentSample = nil
	pruneBefore := d.pruneBefore
	d.pruneBefore = time.Time{}
	s.mu.Unlock()

	snap := &dbSnapshot{
		settings:     snapSettings,
		agents:       tableSnap{rows: agents, hash: hashRows(agents), count: len(agents)},
		tasks:        tableSnap{rows: tasks, hash: hashRows(tasks), count: len(tasks)},
		incidents:    tableSnap{rows: incidents, hash: hashRows(incidents), count: len(incidents)},
		alerts:       tableSnap{rows: alerts, hash: hashRows(alerts), count: len(alerts)},
		fails:        tableSnap{rows: fails, hash: hashRows(fails), count: len(fails)},
		commands:     cmds,
		results:      pending,
		agentSamples: samples,
		pruneBefore:  pruneBefore,
	}

	err := s.writeSnapshot(snap)
	if err != nil {
		// 写失败：把结果回填，等下次重试，避免丢数据
		s.mu.Lock()
		s.Data.pending = append(snap.results, s.Data.pending...)
		s.Data.pendingAgentSample = append(snap.agentSamples, s.Data.pendingAgentSample...)
		s.mu.Unlock()
	}
	return err
}

func (s *Store) writeSnapshot(snap *dbSnapshot) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	// 全局设置
	if s.lastSettings != snap.settings {
		if _, err := tx.Exec(`INSERT INTO kv(k,v) VALUES('settings',?)
			ON CONFLICT(k) DO UPDATE SET v=excluded.v`, snap.settings); err != nil {
			return err
		}
		s.lastSettings = snap.settings
	}

	tables := []struct {
		name  string
		col   string
		hasTS bool
		snap  tableSnap
		prev  *tableState
	}{
		{"agents", "id", true, snap.agents, &s.stAgents},
		{"tasks", "id", false, snap.tasks, &s.stTasks},
		{"incidents", "id", true, snap.incidents, &s.stIncidents},
		{"alerts", "id", true, snap.alerts, &s.stAlerts},
		{"fail_states", "k", false, snap.fails, &s.stFails},
	}
	for _, t := range tables {
		if t.prev.hash == t.snap.hash && t.prev.count == t.snap.count {
			continue // 无变化，跳过
		}
		if err := syncTable(tx, t.name, t.col, t.hasTS, t.snap.rows); err != nil {
			return fmt.Errorf("写入 %s 失败: %v", t.name, err)
		}
		t.prev.hash, t.prev.count = t.snap.hash, t.snap.count
	}

	// 指令队列（量小，整体重写）
	if _, err := tx.Exec(`DELETE FROM commands`); err != nil {
		return err
	}
	if len(snap.commands) > 0 {
		st, err := tx.Prepare(`INSERT OR REPLACE INTO commands(agent_id, ord, data) VALUES(?,?,?)`)
		if err != nil {
			return err
		}
		defer func() { _ = st.Close() }()
		for _, c := range snap.commands {
			if _, err := st.Exec(c.AgentID, c.Ord, c.Data); err != nil {
				return err
			}
		}
	}

	// 拨测结果：增量追加
	if len(snap.results) > 0 {
		st, err := tx.Prepare(`INSERT OR REPLACE INTO results(task_id, agent_id, ts, data) VALUES(?,?,?,?)`)
		if err != nil {
			return err
		}
		for _, r := range snap.results {
			b, _ := json.Marshal(r)
			if _, err := st.Exec(r.TaskID, r.AgentID, r.TS.UnixMilli(), string(b)); err != nil {
				_ = st.Close()
				return err
			}
		}
		_ = st.Close()
	}

	// 节点资源历史：增量写入（整分钟主键，重复心跳覆盖同一分钟）
	if len(snap.agentSamples) > 0 {
		st, err := tx.Prepare(`INSERT OR REPLACE INTO agent_samples(agent_id, ts, data) VALUES(?,?,?)`)
		if err != nil {
			return err
		}
		for _, sm := range snap.agentSamples {
			b, _ := json.Marshal(sm)
			if _, err := st.Exec(sm.AgentID, sm.TS, string(b)); err != nil {
				_ = st.Close()
				return err
			}
		}
		_ = st.Close()
	}

	// 按保留时长清理过期数据（拨测结果与节点资源历史同口径）
	if !snap.pruneBefore.IsZero() {
		cutoff := snap.pruneBefore.UnixMilli()
		if _, err := tx.Exec(`DELETE FROM results WHERE ts < ?`, cutoff); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM agent_samples WHERE ts < ?`, cutoff); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// syncTable 全量对齐一张表：逐条 upsert + 删除内存中已不存在的行。
func syncTable(tx *sql.Tx, table, col string, hasTS bool, rows []kvRow) error {
	if len(rows) == 0 {
		_, err := tx.Exec(`DELETE FROM ` + table)
		return err
	}
	var upsert string
	if hasTS {
		upsert = fmt.Sprintf(`INSERT INTO %s(%s, data, ts) VALUES(?,?,?)
			ON CONFLICT(%s) DO UPDATE SET data=excluded.data, ts=excluded.ts`, table, col, col)
	} else {
		upsert = fmt.Sprintf(`INSERT INTO %s(%s, data) VALUES(?,?)
			ON CONFLICT(%s) DO UPDATE SET data=excluded.data`, table, col, col)
	}
	st, err := tx.Prepare(upsert)
	if err != nil {
		return err
	}
	for _, r := range rows {
		var e error
		if hasTS {
			_, e = st.Exec(r.Key, r.Data, r.TS)
		} else {
			_, e = st.Exec(r.Key, r.Data)
		}
		if e != nil {
			_ = st.Close()
			return e
		}
	}
	_ = st.Close()

	// 删除数据库中多余的行
	existing, err := tx.Query(`SELECT ` + col + ` FROM ` + table)
	if err != nil {
		return err
	}
	keep := make(map[string]struct{}, len(rows))
	for _, r := range rows {
		keep[r.Key] = struct{}{}
	}
	var stale []string
	for existing.Next() {
		var k string
		if existing.Scan(&k) == nil {
			if _, ok := keep[k]; !ok {
				stale = append(stale, k)
			}
		}
	}
	_ = existing.Close()
	if len(stale) == 0 {
		return nil
	}
	del, err := tx.Prepare(`DELETE FROM ` + table + ` WHERE ` + col + ` = ?`)
	if err != nil {
		return err
	}
	defer func() { _ = del.Close() }()
	for _, k := range stale {
		if _, err := del.Exec(k); err != nil {
			return err
		}
	}
	return nil
}
