package master

// 系统日志：结构化记录主控运行日志与关键操作事件，落盘到 SQLite，
// 由「系统日志」页面按级别 / 模块 / 关键字 / 时间范围查询、导出与清理。
//
// 设计要点：
//   - 日志独立于 Store 的内存工作集，直接写 syslogs 表，避免污染监控数据；
//   - 通过 InstallLogCapture 接管标准库 log 输出，原有 log.Printf 无需改动即可入库，
//     同时保留原有 stdout/stderr 输出（服务脚本重定向的 master.log 不受影响）；
//   - 高频的 HTTP 访问日志与日志接口自身被过滤，防止日志查询反过来制造日志；
//   - 入库失败只写 stderr，绝不调用 log.Printf，避免递归。

import (
	"database/sql"
	"encoding/csv"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxSysLogs     = 10000               // 最多保留条数（超出后删除最旧记录）
	sysLogKeep     = 30 * 24 * time.Hour // 最多保留时长
	maxLogPageSize = 200
	maxLogExport   = 10000
	maxLogMessage  = 1200 // 单条日志正文上限，防止异常长文本撑大数据库
)

// SysLog 一条系统日志。Time 直接序列化为 RFC3339，前端 new Date() 可解析。
type SysLog struct {
	ID      int64     `json:"id"`
	Time    time.Time `json:"time"`
	Level   string    `json:"level"`
	Module  string    `json:"module"`
	Message string    `json:"message"`
	IP      string    `json:"ip"`
}

// sysLogSink 全局日志落盘器。db 为空时（单测未打开数据库）静默丢弃。
type sysLogSink struct {
	mu      sync.Mutex
	db      *sql.DB
	inserts int
}

var sysLogs = &sysLogSink{}
var pruneOnce sync.Once
var captureOnce sync.Once

// installSysLogDB 绑定数据库连接；由 Store.Open 调用。
func installSysLogDB(db *sql.DB) {
	sysLogs.mu.Lock()
	sysLogs.db = db
	sysLogs.mu.Unlock()
	pruneOnce.Do(func() {
		go func() {
			purgeLegacyUpdateNoise(db)
			sysLogs.prune()
			t := time.NewTicker(time.Hour)
			defer t.Stop()
			for range t.C {
				sysLogs.prune()
			}
		}()
	})
}

// purgeLegacyUpdateNoise 一次性清理历史遗留的「更新清单不可用」报错行。
// 早期版本把带清单地址与 HTTP 状态码的检查失败直接写进了系统日志（ERROR 级），
// 这些行既刺眼又暴露内部地址；现已改为只写进程日志，故启动时按特征清除，
// 只匹配「版本更新 + ERROR + 含 update.xml/全部地址不可用」，不影响其它日志。
func purgeLegacyUpdateNoise(db *sql.DB) {
	if db == nil {
		return
	}
	res, err := db.Exec(`DELETE FROM syslogs WHERE level='ERROR' AND module='版本更新'
		AND (message LIKE '%update.xml%' OR message LIKE '%全部地址不可用%')`)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[syslog] 清理历史更新报错失败: %v\n", err)
		return
	}
	if n, _ := res.RowsAffected(); n > 0 {
		fmt.Fprintf(os.Stderr, "[syslog] 已清理 %d 条历史更新检查报错\n", n)
	}
}

// 进程日志原始输出（InstallLogCapture 之前的 stdout / 服务日志文件）。
// logfQuiet 通过它落盘：留档便于排查，但不进入「系统日志」页面。
var (
	quietMu     sync.RWMutex
	quietLogger *log.Logger
)

// InstallLogCapture 把标准库 log 输出同时写入系统日志（保留原有输出目标）。
// 只应在主控进程启动时调用一次；单测不调用，避免污染 log.Writer()。
func InstallLogCapture() {
	captureOnce.Do(func() {
		base := log.Writer()
		quietMu.Lock()
		quietLogger = log.New(base, "", log.LstdFlags)
		quietMu.Unlock()
		log.SetOutput(io.MultiWriter(base, sysLogWriter{}))
	})
}

// logfQuiet 只写进程日志（master.log / 控制台），不写入「系统日志」页面。
// 用于周期性、对用户无意义的失败（如更新清单暂时不可用）：细节留档，界面保持友好。
func logfQuiet(format string, args ...any) {
	quietMu.RLock()
	lg := quietLogger
	quietMu.RUnlock()
	if lg != nil {
		lg.Printf(format, args...)
		return
	}
	fmt.Fprintf(os.Stderr, format+"\n", args...)
}

// sysLogf 显式写一条系统日志，用于不经过标准库 log 的场景。
func sysLogf(level, module, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	sysLogs.add(level, module, msg, "")
}

func (s *sysLogSink) add(level, module, message, ip string) {
	if level == "" {
		level = "INFO"
	}
	if module == "" {
		module = "系统运行"
	}
	// 入库前脱敏：令牌 / 密码 / 密钥等敏感信息不得以明文落盘
	message = RedactSecrets(message)
	if len(message) > maxLogMessage {
		message = message[:maxLogMessage] + "…"
	}
	s.mu.Lock()
	db := s.db
	s.inserts++
	needPrune := s.inserts%500 == 0
	s.mu.Unlock()
	if db == nil {
		return
	}
	if _, err := db.Exec(`INSERT INTO syslogs(ts, level, module, message, ip) VALUES(?,?,?,?,?)`,
		time.Now().UnixMilli(), level, module, message, ip); err != nil {
		// 不能调用 log.Printf：会再次进入 sysLogWriter 造成递归。
		_, _ = fmt.Fprintln(os.Stderr, "[syslog] 写入失败:", err)
		return
	}
	if needPrune {
		go s.prune()
	}
}

// prune 按保留时长与条数上限清理旧日志。
func (s *sysLogSink) prune() {
	s.mu.Lock()
	db := s.db
	s.mu.Unlock()
	if db == nil {
		return
	}
	_, _ = db.Exec(`DELETE FROM syslogs WHERE ts < ?`, time.Now().Add(-sysLogKeep).UnixMilli())
	_, _ = db.Exec(`DELETE FROM syslogs WHERE id NOT IN (SELECT id FROM syslogs ORDER BY id DESC LIMIT ?)`, maxSysLogs)
}

// ---------- 标准库 log 接管 ----------

var (
	// log.LstdFlags 的日期时间前缀
	logTimePrefix = regexp.MustCompile(`^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}\s+`)
	// 纯 HTTP 访问日志（由 logMiddleware 产生）：心跳频繁，不入库
	httpAccessLine = regexp.MustCompile(`^(GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS) /api/`)
	ipFromText     = regexp.MustCompile(`(?:来自|IP)\s+([0-9a-fA-F:.]+)`)
	tagPrefix      = regexp.MustCompile(`^\[([^\]]{1,24})\]\s*`)
)

// moduleNames 把现有 log.Printf 的 [tag] 映射为页面上的中文模块名。
var moduleNames = map[string]string{
	"auth":      "登录认证",
	"config":    "系统配置",
	"setting":   "系统配置",
	"agent":     "监控节点",
	"node":      "监控节点",
	"task":      "拨测任务",
	"mesh":      "拨测任务",
	"alert":     "告警通知",
	"email":     "告警通知",
	"webhook":   "告警通知",
	"geo":       "归属地库",
	"update":    "版本更新",
	"store":     "数据存储",
	"db":        "数据存储",
	"host":      "本机资源",
	"retention": "数据清理",
	"event":     "记录管理",
	"audit":     "操作审计",
	"syslog":    "系统日志",
}

func normalizeModule(tag string) string {
	if n, ok := moduleNames[strings.ToLower(tag)]; ok {
		return n
	}
	return "系统运行"
}

// ---------- 敏感信息脱敏 ----------
// 日志中不得出现明文令牌 / 密码 / 密钥 / Webhook key 等敏感信息。
// 脱敏保留前 4 后 4 位便于核对，中间以星号替代；短值整段打码。
var secretKVRe = regexp.MustCompile(`(?i)((?:agent\s+)?接入令牌|令牌|token|密码|password|passwd|密钥|secret|api[_-]?key|access[_-]?key|authorization)([\s]*[:：=][\s]*["']?)([A-Za-z0-9._~+/\-]{5,})`)

// bearerRe 单独处理 "Bearer <token>"（分隔符是空格而非冒号）。
var bearerRe = regexp.MustCompile(`(?i)(Bearer\s+)([A-Za-z0-9._~+/\-]{5,})`)

// urlKeyRe 脱敏 URL query 里的密钥参数（如企业微信/钉钉/飞书 webhook 的 ?key=xxx、
// access_token=xxx）。出站 HTTP 错误常把完整 URL 拼进正文，这里兜底遮盖，避免密钥明文入库。
// 值部分允许含 *：RedactToken 对已打码串（前4后4+中间星号）重复处理保持不变，保证幂等。
var urlKeyRe = regexp.MustCompile(`(?i)([?&](?:key|token|secret|access[_-]?token|api[_-]?key)=)([^&\s"']+)`)

// RedactToken 脱敏单个敏感值（供源头打印令牌等场景直接调用）。
func RedactToken(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	r := []rune(v)
	if len(r) <= 8 {
		return strings.Repeat("*", len(r))
	}
	return string(r[:4]) + strings.Repeat("*", len(r)-8) + string(r[len(r)-4:])
}

// RedactSecrets 对一整行日志正文脱敏：把 "xxx令牌: 明文" / "token=明文" 等
// 键值对里的敏感值打码。幂等：已打码的值含 * 不再匹配。查询与导出也调用它，
// 保证历史日志（升级前已入库的明文）同样被遮盖。
func RedactSecrets(s string) string {
	s = secretKVRe.ReplaceAllStringFunc(s, func(m string) string {
		parts := secretKVRe.FindStringSubmatch(m)
		if len(parts) < 4 {
			return m
		}
		return parts[1] + parts[2] + RedactToken(parts[3])
	})
	s = bearerRe.ReplaceAllStringFunc(s, func(m string) string {
		parts := bearerRe.FindStringSubmatch(m)
		if len(parts) < 3 {
			return m
		}
		return parts[1] + RedactToken(parts[2])
	})
	return urlKeyRe.ReplaceAllStringFunc(s, func(m string) string {
		parts := urlKeyRe.FindStringSubmatch(m)
		if len(parts) < 3 {
			return m
		}
		return parts[1] + RedactToken(parts[2])
	})
}

// sysLogLevel 依据正文关键词推断级别，保持原有日志代码零改动。
func sysLogLevel(msg string) string {
	lower := strings.ToLower(msg)
	for _, k := range []string{"失败", "错误", "拒绝", "无法", "异常", "panic", "fatal", "error", "校验不通过"} {
		if strings.Contains(lower, k) {
			return "ERROR"
		}
	}
	for _, k := range []string{"警告", "封禁", "锁定", "停用", "禁用", "过期", "回退", "超时", "降级", "已移除", "已卸载", "已清空", "删除", "清理"} {
		if strings.Contains(msg, k) {
			return "WARN"
		}
	}
	return "INFO"
}

type sysLogWriter struct{}

func (sysLogWriter) Write(p []byte) (int, error) {
	n := len(p)
	for _, raw := range strings.Split(strings.TrimRight(string(p), "\r\n"), "\n") {
		if level, module, message, ip, ok := parseLogLine(raw); ok {
			sysLogs.add(level, module, message, ip)
		}
	}
	return n, nil
}

// parseLogLine 解析一行标准库 log 输出：剥时间戳 / 取 [tag] 模块 / 判级别 / 抽 IP。
// 返回 ok=false 表示该行不应入库（空行、日志接口自身、HTTP 访问日志）。
func parseLogLine(raw string) (level, module, message, ip string, ok bool) {
	line := strings.TrimSpace(logTimePrefix.ReplaceAllString(raw, ""))
	if line == "" || strings.Contains(line, "/api/v1/logs") || httpAccessLine.MatchString(line) {
		return "", "", "", "", false
	}
	module = "系统运行"
	if m := tagPrefix.FindStringSubmatch(line); len(m) == 2 {
		module = normalizeModule(m[1])
		line = strings.TrimSpace(strings.TrimPrefix(line, m[0]))
	}
	if line == "" {
		return "", "", "", "", false
	}
	if m := ipFromText.FindStringSubmatch(line); len(m) == 2 {
		ip = m[1]
	}
	return sysLogLevel(line), module, line, ip, true
}

// ---------- 查询 / 统计 / 导出 ----------

type logFilter struct {
	Level  string
	Module string
	Query  string
	Range  string // 1h / 24h / 7d / all
	Page   int
	Size   int
}

func parseLogFilter(r *http.Request) logFilter {
	q := r.URL.Query()
	f := logFilter{
		Level:  q.Get("level"),
		Module: q.Get("module"),
		Query:  strings.TrimSpace(q.Get("q")),
		Range:  q.Get("range"),
		Page:   1,
		Size:   20,
	}
	if v, err := strconv.Atoi(q.Get("page")); err == nil && v > 0 {
		f.Page = v
	}
	if v, err := strconv.Atoi(q.Get("size")); err == nil && v > 0 {
		f.Size = v
	}
	if f.Size > maxLogPageSize {
		f.Size = maxLogPageSize
	}
	if f.Range == "" {
		f.Range = "all"
	}
	return f
}

func (f logFilter) where() (string, []any) {
	var conds []string
	var args []any
	if f.Level != "" && f.Level != "all" {
		conds = append(conds, "level = ?")
		args = append(args, f.Level)
	}
	if f.Module != "" && f.Module != "all" {
		conds = append(conds, "module = ?")
		args = append(args, f.Module)
	}
	if f.Query != "" {
		conds = append(conds, "(message LIKE ? OR module LIKE ? OR ip LIKE ?)")
		like := "%" + f.Query + "%"
		args = append(args, like, like, like)
	}
	if d := rangeDuration(f.Range); d > 0 {
		conds = append(conds, "ts >= ?")
		args = append(args, time.Now().Add(-d).UnixMilli())
	}
	if len(conds) == 0 {
		return "", args
	}
	return "WHERE " + strings.Join(conds, " AND "), args
}

func rangeDuration(r string) time.Duration {
	switch r {
	case "1h":
		return time.Hour
	case "24h":
		return 24 * time.Hour
	case "7d":
		return 7 * 24 * time.Hour
	default:
		return 0
	}
}

func (s *sysLogSink) query(f logFilter) ([]SysLog, int, error) {
	s.mu.Lock()
	db := s.db
	s.mu.Unlock()
	if db == nil {
		return []SysLog{}, 0, nil
	}
	where, args := f.where()
	var total int
	if err := db.QueryRow(`SELECT COUNT(*) FROM syslogs `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	qargs := append(append([]any{}, args...), f.Size, (f.Page-1)*f.Size)
	rows, err := db.Query(`SELECT id, ts, level, module, message, ip FROM syslogs `+where+
		` ORDER BY id DESC LIMIT ? OFFSET ?`, qargs...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	out := []SysLog{}
	for rows.Next() {
		var e SysLog
		var ts int64
		if err := rows.Scan(&e.ID, &ts, &e.Level, &e.Module, &e.Message, &e.IP); err != nil {
			return nil, 0, err
		}
		e.Time = time.UnixMilli(ts).Local()
		// 读取时再脱敏一次：覆盖升级前已入库的明文历史日志，展示与导出都安全
		e.Message = RedactSecrets(e.Message)
		out = append(out, e)
	}
	return out, total, rows.Err()
}

// stats 返回总数 / 今日 / 警告 / 错误 / 模块列表，供页面统计卡与下拉使用。
func (s *sysLogSink) stats() (map[string]int, []string) {
	st := map[string]int{"total": 0, "today": 0, "warn": 0, "error": 0, "info": 0}
	s.mu.Lock()
	db := s.db
	s.mu.Unlock()
	if db == nil {
		return st, []string{}
	}
	today := time.Now()
	start := time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, today.Location()).UnixMilli()
	var total, todayCnt, warn, errCnt, info int
	_ = db.QueryRow(`SELECT COUNT(*),
		COALESCE(SUM(CASE WHEN ts >= ? THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN level='WARN' THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN level='ERROR' THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN level='INFO' THEN 1 ELSE 0 END),0)
		FROM syslogs`, start).Scan(&total, &todayCnt, &warn, &errCnt, &info)
	st["total"], st["today"], st["warn"], st["error"], st["info"] = total, todayCnt, warn, errCnt, info
	mods := []string{}
	if rows, err := db.Query(`SELECT DISTINCT module FROM syslogs ORDER BY module`); err == nil {
		for rows.Next() {
			var m string
			if rows.Scan(&m) == nil && m != "" {
				mods = append(mods, m)
			}
		}
		_ = rows.Close()
	}
	return st, mods
}

func (s *sysLogSink) clear(before time.Time) (int64, error) {
	s.mu.Lock()
	db := s.db
	s.mu.Unlock()
	if db == nil {
		return 0, nil
	}
	var res sql.Result
	var err error
	if before.IsZero() {
		res, err = db.Exec(`DELETE FROM syslogs`)
	} else {
		res, err = db.Exec(`DELETE FROM syslogs WHERE ts < ?`, before.UnixMilli())
	}
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ---------- HTTP 接口 ----------

// handleLogs GET 查询 / DELETE 清空（或按时间清理）。
func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		f := parseLogFilter(r)
		items, total, err := sysLogs.query(f)
		if err != nil {
			fail(w, 500, "读取系统日志失败: "+err.Error())
			return
		}
		stats, modules := sysLogs.stats()
		writeJSON(w, 200, map[string]any{
			"items": items, "total": total, "page": f.Page, "size": f.Size,
			"stats": stats, "modules": modules,
			"levels":    []string{"INFO", "WARN", "ERROR"},
			"keep_days": int(sysLogKeep.Hours() / 24), "max": maxSysLogs,
		})
	case http.MethodDelete:
		q := r.URL.Query()
		_, all := q["all"]
		before := time.Time{}
		if !all {
			switch q.Get("range") {
			case "1h":
				before = time.Now().Add(-time.Hour)
			case "24h":
				before = time.Now().Add(-24 * time.Hour)
			case "7d":
				before = time.Now().Add(-7 * 24 * time.Hour)
			default:
				fail(w, 400, "请指定 all=1 或 range=1h|24h|7d")
				return
			}
		}
		n, err := sysLogs.clear(before)
		if err != nil {
			fail(w, 500, "清空系统日志失败: "+err.Error())
			return
		}
		label := "全部"
		if !before.IsZero() {
			label = q.Get("range") + " 之前"
		}
		sysLogf("WARN", "系统日志", "已清空 %s系统日志（删除 %d 条，来源 IP %s）", label, n, clientIP(r))
		writeJSON(w, 200, map[string]any{"ok": "1", "deleted": n})
	default:
		fail(w, 405, "method not allowed")
	}
}

// handleLogsExport 按当前筛选条件导出 CSV（UTF-8 BOM，Excel 直接打开不乱码）。
func (s *Server) handleLogsExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		fail(w, 405, "method not allowed")
		return
	}
	f := parseLogFilter(r)
	f.Page, f.Size = 1, maxLogExport
	items, _, err := sysLogs.query(f)
	if err != nil {
		fail(w, 500, "导出系统日志失败: "+err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="x-watch-syslog-`+time.Now().Format("20060102-150405")+`.csv"`)
	_, _ = w.Write([]byte{0xEF, 0xBB, 0xBF})
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"时间", "级别", "模块", "内容", "来源 IP"})
	for _, e := range items {
		_ = cw.Write([]string{e.Time.Format("2006-01-02 15:04:05"), e.Level, e.Module, e.Message, e.IP})
	}
	cw.Flush()
}
