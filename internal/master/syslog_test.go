package master

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseLogLine(t *testing.T) {
	cases := []struct {
		name                   string
		raw                    string
		ok                     bool
		level, module, message string
		ip                     string
	}{
		{"登录成功", "2026/11/11 11:34:53 [auth] 登录成功: admin (来自 192.168.1.7)", true,
			"INFO", "登录认证", "登录成功: admin (来自 192.168.1.7)", "192.168.1.7"},
		{"发送失败判 ERROR", "2026/11/11 11:34:53 [alert] 邮件连接失败: timeout", true,
			"ERROR", "告警通知", "邮件连接失败: timeout", ""},
		{"封禁判 WARN", "2026/11/11 11:34:53 [auth] IP 10.0.0.5 已临时封禁 30 分钟", true,
			"WARN", "登录认证", "IP 10.0.0.5 已临时封禁 30 分钟", "10.0.0.5"},
		{"无 tag 归系统运行", "2026/11/11 11:34:53 X-Watch 主控 v2.0.1", true,
			"INFO", "系统运行", "X-Watch 主控 v2.0.1", ""},
		{"日志接口自身不入库", "2026/11/11 11:34:53 GET /api/v1/logs?page=1 (2ms)", false, "", "", "", ""},
		{"HTTP 访问日志不入库", "2026/11/11 11:34:53 POST /api/v1/tasks (3ms)", false, "", "", "", ""},
		{"空行不入库", "2026/11/11 11:34:53 ", false, "", "", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			level, module, message, ip, ok := parseLogLine(c.raw)
			if ok != c.ok {
				t.Fatalf("ok = %v, want %v", ok, c.ok)
			}
			if !c.ok {
				return
			}
			if level != c.level || module != c.module || message != c.message || ip != c.ip {
				t.Fatalf("got (%q,%q,%q,%q), want (%q,%q,%q,%q)",
					level, module, message, ip, c.level, c.module, c.message, c.ip)
			}
		})
	}
}

func newTestLogSink(t *testing.T) *sysLogSink {
	t.Helper()
	db, err := openDatabase(filepath.Join(t.TempDir(), "syslog.db"))
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return &sysLogSink{db: db}
}

// TestInstallLogCapture 验证主控启动时的日志接管：原有 log.Printf 自动入库，
// 高频 HTTP 访问日志与日志接口自身不入库，stdout 输出目标不受影响。
func TestInstallLogCapture(t *testing.T) {
	s := newTestLogSink(t)
	old := sysLogs
	sysLogs = s
	prev := log.Writer()
	defer func() {
		log.SetOutput(prev)
		sysLogs = old
	}()

	InstallLogCapture()
	log.Printf("[config] 监控设置已保存（来源 IP 192.168.1.7）")
	log.Printf("[auth] 登录失败: admin (来自 10.0.0.5)")
	log.Printf("GET /api/v1/agent/poll (3ms)")
	log.Printf("GET /api/v1/logs?page=1 (1ms)")
	_ = log.Writer() // 触发一次读，确认输出目标仍可用

	items, total, err := s.query(logFilter{Page: 1, Size: 20})
	if err != nil || total != 2 || len(items) != 2 {
		t.Fatalf("接管后应入库 2 条，实际 %d 条 / err %v", total, err)
	}
	byMsg := map[string]SysLog{}
	for _, e := range items {
		byMsg[e.Module] = e
	}
	if e, ok := byMsg["系统配置"]; !ok || e.Level != "INFO" || e.IP != "192.168.1.7" {
		t.Fatalf("配置日志解析异常: %+v", byMsg)
	}
	if e, ok := byMsg["登录认证"]; !ok || e.Level != "ERROR" || e.IP != "10.0.0.5" {
		t.Fatalf("登录失败日志解析异常: %+v", byMsg)
	}
}

func TestSysLogQueryFilterStatsAndClear(t *testing.T) {
	s := newTestLogSink(t)
	seed := []struct{ level, module, message, ip string }{
		{"INFO", "登录认证", "登录成功 admin", "192.168.1.7"},
		{"ERROR", "告警通知", "邮件发送失败", ""},
		{"WARN", "登录认证", "IP 10.0.0.5 已封禁", "10.0.0.5"},
		{"INFO", "监控节点", "新节点注册", ""},
		{"ERROR", "数据存储", "写入数据库失败", ""},
		{"INFO", "系统配置", "监控设置已保存", "127.0.0.1"},
	}
	for _, e := range seed {
		s.add(e.level, e.module, e.message, e.ip)
	}

	items, total, err := s.query(logFilter{Page: 1, Size: 20})
	if err != nil || total != len(seed) || len(items) != len(seed) {
		t.Fatalf("全量查询 = %d 条 / total %d / err %v", len(items), total, err)
	}
	if items[0].Message != "监控设置已保存" || items[0].Time.IsZero() {
		t.Fatalf("应按时间倒序返回最新记录，实际第一条 = %+v", items[0])
	}

	if _, n, _ := s.query(logFilter{Level: "ERROR", Page: 1, Size: 20}); n != 2 {
		t.Fatalf("ERROR 筛选 = %d 条，期望 2", n)
	}
	if _, n, _ := s.query(logFilter{Module: "登录认证", Query: "封禁", Page: 1, Size: 20}); n != 1 {
		t.Fatalf("模块+关键字联合筛选 = %d 条，期望 1", n)
	}
	page, n, _ := s.query(logFilter{Page: 2, Size: 2})
	if n != len(seed) || len(page) != 2 || page[0].Message != "新节点注册" {
		t.Fatalf("分页异常: total=%d, page=%+v", n, page)
	}

	st, mods := s.stats()
	if st["total"] != len(seed) || st["today"] != len(seed) || st["error"] != 2 || st["warn"] != 1 || st["info"] != 3 {
		t.Fatalf("统计异常: %+v", st)
	}
	if len(mods) != 5 {
		t.Fatalf("模块列表 = %v，期望 5 个", mods)
	}

	// 按时间清理：删除一天前的记录（本测试全部为当天，应保留）
	if n, err := s.clear(time.Now().Add(-24 * time.Hour)); err != nil || n != 0 {
		t.Fatalf("按时间清理不应删当天日志: n=%d err=%v", n, err)
	}
	if n, err := s.clear(time.Time{}); err != nil || n != int64(len(seed)) {
		t.Fatalf("清空 = %d 条 / err %v，期望 %d", n, err, len(seed))
	}
	if _, total, _ := s.query(logFilter{Page: 1, Size: 20}); total != 0 {
		t.Fatalf("清空后仍有 %d 条", total)
	}
}

func TestSysLogLevelAndRange(t *testing.T) {
	if sysLogLevel("写入失败") != "ERROR" || sysLogLevel("已封禁") != "WARN" || sysLogLevel("主控已启动") != "INFO" {
		t.Fatal("级别推断异常")
	}
	if rangeDuration("1h") != time.Hour || rangeDuration("7d") != 7*24*time.Hour || rangeDuration("all") != 0 {
		t.Fatal("时间范围解析异常")
	}
	f := parseLogFilter(httptest.NewRequest(http.MethodGet, "/api/v1/logs?page=0&size=9999&range=24h", nil))
	if f.Page != 1 || f.Size != maxLogPageSize || f.Range != "24h" {
		t.Fatalf("分页参数钳制异常: %+v", f)
	}
}

func TestHandleLogsAPIAndExport(t *testing.T) {
	s := newTestLogSink(t)
	old := sysLogs
	sysLogs = s
	defer func() { sysLogs = old }()

	s.add("INFO", "登录认证", "登录成功 admin", "192.168.1.7")
	s.add("ERROR", "告警通知", "邮件发送失败", "")

	srv := &Server{}
	rec := httptest.NewRecorder()
	srv.handleLogs(rec, httptest.NewRequest(http.MethodGet, "/api/v1/logs?level=ERROR", nil))
	if rec.Code != 200 {
		t.Fatalf("GET /api/v1/logs 返回 %d", rec.Code)
	}
	var body struct {
		Items   []SysLog       `json:"items"`
		Total   int            `json:"total"`
		Stats   map[string]int `json:"stats"`
		Modules []string       `json:"modules"`
		Max     int            `json:"max"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应解析失败: %v", err)
	}
	if body.Total != 1 || len(body.Items) != 1 || body.Items[0].Level != "ERROR" {
		t.Fatalf("筛选结果异常: %+v", body)
	}
	if body.Stats["total"] != 2 || body.Max != maxSysLogs {
		t.Fatalf("统计 / 容量字段异常: %+v / %d", body.Stats, body.Max)
	}

	// CSV 导出：UTF-8 BOM + 表头 + 当前筛选结果
	rec = httptest.NewRecorder()
	srv.handleLogsExport(rec, httptest.NewRequest(http.MethodGet, "/api/v1/logs/export", nil))
	if rec.Code != 200 || !strings.Contains(rec.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("导出响应异常: %d / %s", rec.Code, rec.Header().Get("Content-Disposition"))
	}
	csvText := rec.Body.String()
	if !strings.HasPrefix(csvText, "\ufeff时间,级别,模块,内容,来源 IP") || !strings.Contains(csvText, "邮件发送失败") {
		t.Fatalf("CSV 内容异常: %q", csvText)
	}

	// 清空：必须显式带 all=1 或 range，避免误删
	rec = httptest.NewRecorder()
	srv.handleLogs(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/logs", nil))
	if rec.Code != 400 {
		t.Fatalf("无参数清空应返回 400，实际 %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	srv.handleLogs(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/logs?all=1", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"deleted":2`) {
		t.Fatalf("清空失败: %d / %s", rec.Code, rec.Body.String())
	}
}

// TestPurgeLegacyUpdateNoise 历史版本把「更新清单不可用 + 地址 + HTTP 状态码」写进了系统日志，
// 启动时按特征清理；「发现新版本」等正常记录与其它模块的 ERROR 必须保留。
func TestPurgeLegacyUpdateNoise(t *testing.T) {
	s := newTestLogSink(t)
	s.add("ERROR", "版本更新", "检查更新失败：全部地址不可用（http://www.pbnas.com/developer/x-watch/update.xml: 清单不可用（HTTP 404））", "")
	s.add("ERROR", "版本更新", "检查更新失败：全部地址不可用（http://www.xianren.net/developer/x-watch/update.xml: 清单不可用（HTTP 404））", "")
	s.add("INFO", "版本更新", "发现新版本: 2.0.1 → 2.1.0", "")
	s.add("ERROR", "告警通知", "邮件发送失败: timeout", "")

	purgeLegacyUpdateNoise(s.db)

	items, total, err := s.query(logFilter{Page: 1, Size: 20})
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if total != 2 {
		t.Fatalf("清理后应剩 2 条，实际 %d：%+v", total, items)
	}
	for _, it := range items {
		if strings.Contains(it.Message, "全部地址不可用") || strings.Contains(it.Message, "update.xml") {
			t.Fatalf("历史更新报错未清理: %+v", it)
		}
	}
	if items[0].Module != "告警通知" || items[1].Message != "发现新版本: 2.0.1 → 2.1.0" {
		t.Fatalf("正常日志被误删: %+v", items)
	}
}

// TestLogfQuietWritesProcessLogOnly 更新检查失败只写进程日志（master.log），不进入系统日志。
func TestLogfQuietWritesProcessLogOnly(t *testing.T) {
	var buf bytes.Buffer
	quietMu.Lock()
	prev := quietLogger
	quietLogger = log.New(&buf, "", 0)
	quietMu.Unlock()
	t.Cleanup(func() {
		quietMu.Lock()
		quietLogger = prev
		quietMu.Unlock()
	})

	logfQuiet("[update] 检查更新失败: %v", "全部地址不可用（HTTP 404）")
	if !strings.Contains(buf.String(), "全部地址不可用") {
		t.Fatalf("进程日志未写入: %q", buf.String())
	}
}

// TestRedactURLKeys 验证 webhook URL 里的 key/token 等密钥参数被脱敏，
// 且已打码内容再次脱敏保持幂等（历史日志明文 key 也会被遮盖）。
func TestRedactURLKeys(t *testing.T) {
	cases := []struct {
		in       string
		mustHide string
		wantHas  string
	}{
		{
			`发送失败: Post "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=ddb095-2acb-4867-9aa4-ba72f8341" deadline exceeded`,
			"ddb095-2acb-4867-9aa4-ba72f8341",
			"key=ddb0***********************8341",
		},
		{
			`钉钉 https://oapi.dingtalk.com/robot/send?access_token=abcdef1234567890xyz timeout`,
			"abcdef1234567890xyz",
			"access_token=abcd***********0xyz",
		},
	}
	for _, c := range cases {
		got := RedactSecrets(c.in)
		if strings.Contains(got, c.mustHide) {
			t.Errorf("密钥未脱敏: %s", got)
		}
		if !strings.Contains(got, c.wantHas) {
			t.Errorf("期望包含脱敏串 %q, got %s", c.wantHas, got)
		}
		if again := RedactSecrets(got); again != got {
			t.Errorf("脱敏不幂等: %q -> %q", got, again)
		}
	}
}

// TestWebhookFailureNotInSystemLog 验证出站 webhook 的发送失败只写进程日志，
// 不进入「系统日志」页面（含密钥与刷屏问题）。源码级断言源码改用 logfQuiet。
func TestWebhookFailureNotInSystemLog(t *testing.T) {
	b, err := os.ReadFile("alert.go")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if !strings.Contains(s, `logfQuiet("[webhook] 发送失败: %v", err)`) {
		t.Error("alert.go 的 webhook 发送失败应改用 logfQuiet，不进入系统日志页")
	}
	if strings.Contains(s, `log.Printf("[webhook] 发送失败`) {
		t.Error("alert.go 仍有 log.Printf 打印 webhook 发送失败（会进入系统日志页并泄露 key）")
	}
}
