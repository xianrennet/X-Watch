package master

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"x-watch/internal/common"
)

func TestConfigTokenEncryptedAtRest(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ConfigFileName)
	const plainToken = "plaintext-agent-token-123456"
	body := "listen: \":18080\"\n" +
		"data_dir: \"data\"\n" +
		"admin_user: \"admin\"\n" +
		"admin_password: \"" + encryptSecret(DefaultAdminPass) + "\"\n" +
		"token: \"" + plainToken + "\"\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}
	if c.Token != plainToken {
		t.Fatalf("内存中令牌应还原为明文: %q", c.Token)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), plainToken) {
		t.Fatal("配置文件中仍残留明文令牌")
	}
	if !strings.Contains(string(raw), `token: "`+encPrefix) {
		t.Fatal("配置文件中的令牌不是密文格式")
	}

	// 再次加载密文配置，内存里仍应拿到明文。
	c2, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("重新加载密文配置失败: %v", err)
	}
	if c2.Token != plainToken {
		t.Fatalf("密文令牌解密失败: %q", c2.Token)
	}
}

func TestSettingsTokenMaskedAndReveal(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "x-watch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	const token = "settings-masked-token-123456"
	s.Lock()
	s.Data.Settings.Token = token
	s.Unlock()
	srv := &Server{store: s, cfg: &Config{}}

	rr := httptest.NewRecorder()
	srv.handleSettings(rr, httptest.NewRequest("GET", "/api/v1/settings", nil))
	var st common.SettingsMasked
	if err := json.Unmarshal(rr.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.Token == token || !strings.Contains(st.Token, "****") {
		t.Fatalf("设置接口应返回掩码令牌: %q", st.Token)
	}
	if st.TokenEnc == "" || st.InstallTicket == "" {
		t.Fatal("安装命令所需的密文与短期凭证不能缺失")
	}

	rr2 := httptest.NewRecorder()
	srv.handleRevealToken(rr2, httptest.NewRequest("POST", "/api/v1/settings/token", nil))
	var body map[string]string
	if err := json.Unmarshal(rr2.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["token"] != token {
		t.Fatalf("确认接口应返回明文令牌: %q", body["token"])
	}
}

func TestPollProofAuth(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "x-watch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	const token = "poll-auth-secret-token-123"
	s.Lock()
	s.Data.Settings.Token = token
	s.Unlock()
	srv := &Server{store: s, proofNonce: make(map[string]time.Time)}

	post := func(req common.PollReq) int {
		body, _ := json.Marshal(req)
		rr := httptest.NewRecorder()
		srv.handlePoll(rr, httptest.NewRequest("POST", "/api/v1/agent/poll", bytes.NewReader(body)))
		return rr.Code
	}

	newReq := common.PollReq{AgentID: "ag_new", Name: "new-node"}
	if err := common.SignPoll(&newReq, token); err != nil {
		t.Fatal(err)
	}
	if code := post(newReq); code != 200 {
		t.Fatalf("新凭证心跳应通过，得到 %d", code)
	}
	if code := post(newReq); code != 401 {
		t.Fatalf("重放的心跳应被拒绝，得到 %d", code)
	}

	legacy := common.PollReq{AgentID: "ag_legacy", Token: token, Name: "legacy-node"}
	if code := post(legacy); code != 200 {
		t.Fatalf("旧版明文令牌心跳应兼容，得到 %d", code)
	}
	noAuth := common.PollReq{AgentID: "ag_none", Name: "no-auth"}
	if code := post(noAuth); code != 401 {
		t.Fatalf("无凭证心跳应被拒绝，得到 %d", code)
	}
}

func TestDBTokenEncryptedAtRest(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "x-watch.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("打开数据库失败: %v", err)
	}
	defer func() { _ = s.Close() }()

	const plainToken = "db-plaintext-agent-token-654321"
	s.Lock()
	s.Data.Settings.Token = plainToken
	s.Unlock()
	if err := s.flush(); err != nil {
		t.Fatalf("落盘失败: %v", err)
	}

	var settings string
	if err := s.db.QueryRow(`SELECT v FROM kv WHERE k='settings'`).Scan(&settings); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(settings, plainToken) {
		t.Fatal("数据库中仍残留明文令牌")
	}
	if !strings.Contains(settings, encPrefix) {
		t.Fatal("数据库中的令牌不是密文格式")
	}

	// 重新打开后应解密为明文供鉴权使用。
	s2, err := Open(path)
	if err != nil {
		t.Fatalf("重新打开数据库失败: %v", err)
	}
	defer func() { _ = s2.Close() }()
	if s2.Data.Settings.Token != plainToken {
		t.Fatalf("数据库令牌解密失败: %q", s2.Data.Settings.Token)
	}
}

// 节点离线告警渠道独立端点：只更新渠道字段，不影响其它设置（如系统名称/其它告警开关）。
func TestOfflineChannelsEndpoint(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "x-watch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	s.Lock()
	s.Data.Settings.SystemName = "保留的系统名"
	s.Data.Settings.AlertFeishu = true
	s.Unlock()
	srv := &Server{store: s, cfg: &Config{}}

	body := bytes.NewBufferString(`{"channels":["wecom","bogus","wecom","email"]}`)
	rr := httptest.NewRecorder()
	srv.handleOfflineChannels(rr, httptest.NewRequest("POST", "/api/v1/settings/offline-channels", body))
	if rr.Code != 200 {
		t.Fatalf("端点应返回 200，实际=%d body=%s", rr.Code, rr.Body.String())
	}
	s.Lock()
	got := append([]string(nil), s.Data.Settings.OfflineAlertChannels...)
	name := s.Data.Settings.SystemName
	feishu := s.Data.Settings.AlertFeishu
	s.Unlock()
	if len(got) != 2 || got[0] != "wecom" || got[1] != "email" {
		t.Errorf("离线渠道应过滤非法值并去重: got=%v", got)
	}
	if name != "保留的系统名" || !feishu {
		t.Errorf("独立端点不应改动其它设置: name=%q feishu=%v", name, feishu)
	}

	// GET 设置接口仍应回显离线渠道
	rr2 := httptest.NewRecorder()
	srv.handleSettings(rr2, httptest.NewRequest("GET", "/api/v1/settings", nil))
	var st common.SettingsMasked
	if err := json.Unmarshal(rr2.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if len(st.OfflineAlertChannels) != 2 || st.OfflineAlertChannels[0] != "wecom" {
		t.Errorf("设置接口应回显离线渠道: got=%v", st.OfflineAlertChannels)
	}
}

// TestPollResultTSNormalizedToServerClock 回归：Agent 时钟慢几分钟时，
// 心跳（主控收包时间）正常但探测结果的 TS 会滞后。主控应凭 ProofTS 推算
// 偏差并把结果时间校正到主控时间轴，图表才不会比心跳晚几分钟。
func TestPollResultTSNormalizedToServerClock(t *testing.T) {
	const token = "poll-ts-token-123456"
	srv, s := newBatchPatchServer(t)
	s.Lock()
	s.Data.Settings.Token = token
	s.Unlock()

	slowBy := 180 * time.Second
	agentTS := time.Now().Add(-slowBy)
	req := common.PollReq{
		AgentID: "a",
		Name:    "慢时钟节点",
		Results: []common.ProbeResult{{TaskID: "t1", OK: true, TS: agentTS}},
	}
	if err := common.SignPoll(&req, token); err != nil {
		t.Fatal(err)
	}
	// SignPoll 用的是测试机时钟；这里把凭证时间改成「Agent 慢 3 分钟」并重签，
	// 使 VerifyPoll 能通过（偏差 < ProofMaxSkew 5 分钟）。
	req.ProofTS = time.Now().Add(-slowBy).Unix()
	cp := req
	cp.Token, cp.Proof, cp.ProofTS, cp.ProofNonce = "", "", 0, ""
	body, _ := json.Marshal(&cp)
	sum := sha256.Sum256(body)
	mac := hmac.New(sha256.New, []byte(token))
	_, _ = mac.Write([]byte(fmt.Sprintf("poll|%s|%d|%s|%x", req.AgentID, req.ProofTS, req.ProofNonce, sum)))
	req.Proof = hex.EncodeToString(mac.Sum(nil))

	body, _ = json.Marshal(&req)
	rr := httptest.NewRecorder()
	srv.handlePoll(rr, httptest.NewRequest("POST", "/api/v1/agent/poll", bytes.NewReader(body)))
	if rr.Code != 200 {
		t.Fatalf("慢时钟节点心跳应通过鉴权，实际 %d: %s", rr.Code, rr.Body.String())
	}
	s.Lock()
	rs := s.Data.Results["t1|a"]
	s.Unlock()
	if len(rs) != 1 {
		t.Fatalf("应写入 1 条探测结果，实际 %d", len(rs))
	}
	delta := time.Since(rs[0].TS)
	if delta < -10*time.Second || delta > 10*time.Second {
		t.Fatalf("结果时间未校正到主控时间轴: got=%s 期望≈now, 偏差=%v", rs[0].TS.Format(time.RFC3339), delta)
	}
}

// TestPollClientTSArbitration 回归：新版报文带 ClientTS，主控据此仲裁节点时钟、
// 校正探测结果时间、在超阈值时下发校时指令，并记录节点校时回执。
func TestPollClientTSArbitration(t *testing.T) {
	const token = "poll-arbitration-token"
	srv, s := newBatchPatchServer(t)
	s.Lock()
	s.Data.Settings.Token = token
	s.Data.Settings.AgentTimeSyncEnabled = true
	s.Data.Settings.TimeSyncServer = "aliyun"
	s.Unlock()

	slowBy := 90 * time.Second // 超过 30 秒阈值
	agentNow := time.Now().Add(-slowBy)
	poll := func(reports []common.TimeSyncReport) common.PollResp {
		t.Helper()
		req := common.PollReq{
			AgentID:         "a",
			Name:            "慢时钟节点",
			ClientTS:        agentNow.UnixMilli(),
			Results:         []common.ProbeResult{{TaskID: "t1", OK: true, TS: agentNow}},
			TimeSyncReports: reports,
		}
		if err := common.SignPoll(&req, token); err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(&req)
		rr := httptest.NewRecorder()
		srv.handlePoll(rr, httptest.NewRequest("POST", "/api/v1/agent/poll", bytes.NewReader(body)))
		if rr.Code != 200 {
			t.Fatalf("心跳应返回 200，实际 %d: %s", rr.Code, rr.Body.String())
		}
		var pr common.PollResp
		if err := json.Unmarshal(rr.Body.Bytes(), &pr); err != nil {
			t.Fatal(err)
		}
		return pr
	}

	// 第一次心跳：偏差超阈值，应下发校时指令；响应需带服务端时间戳。
	pr := poll(nil)
	if d := time.Since(time.UnixMilli(pr.ServerTS)); d < -10*time.Second || d > 10*time.Second {
		t.Fatalf("响应 ServerTS 应为主控当前时间，偏差 %v", d)
	}
	found := false
	for _, c := range pr.Commands {
		if c.Type == "time_sync" && c.NTPAddr != "" {
			found = true
		}
	}
	if !found {
		t.Fatalf("偏差 %v 应下发 time_sync 指令，实际 %+v", slowBy, pr.Commands)
	}
	s.Lock()
	ag := s.Data.Agents["a"]
	rs := s.Data.Results["t1|a"]
	s.Unlock()
	if ag == nil || ag.ClockOffsetMs < 80000 || ag.ClockOffsetMs > 100000 {
		t.Fatalf("节点时钟偏差应记录约 90s，实际 %+v", ag)
	}
	if len(rs) != 1 {
		t.Fatalf("应写入 1 条探测结果，实际 %d", len(rs))
	}
	if d := time.Since(rs[0].TS); d < -10*time.Second || d > 10*time.Second {
		t.Fatalf("结果时间未校正到主控时间轴，偏差 %v", d)
	}

	// 第二次心跳：带校时成功回执，应更新节点上次同步时间记录并清零偏差。
	_ = poll([]common.TimeSyncReport{{At: time.Now().UnixMilli(), OK: true, Msg: "校时成功", OffsetMs: 90000}})
	s.Lock()
	ag2 := s.Data.Agents["a"]
	s.Unlock()
	if !ag2.TimeSyncLastOK || ag2.TimeSyncLastAt == "" || ag2.TimeSyncLastMsg != "校时成功" {
		t.Fatalf("校时回执未记录: %+v", ag2)
	}
	if ag2.ClockOffsetMs != 0 {
		t.Fatalf("校时成功后偏差应清零，实际 %d", ag2.ClockOffsetMs)
	}
}
