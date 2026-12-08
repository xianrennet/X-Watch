package master

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func testLoginServer(t *testing.T) (*Server, *loginGuard, string) {
	t.Helper()
	dir := t.TempDir()
	g := newLoginGuard(dir)
	s := &Server{
		sess:  newSessions(),
		cfg:   &Config{AdminUser: "admin", passPlain: "secret"},
		guard: g,
		store: &Store{Data: &Data{}},
		ui:    fstest.MapFS{"login.html": &fstest.MapFile{Data: []byte("login page v{{VERSION}}")}},
	}
	return s, g, dir
}

func postLogin(t *testing.T, s *Server, ip, user, pass, cid, code string) (int, map[string]any) {
	t.Helper()
	b, _ := json.Marshal(map[string]string{
		"username": user, "password": pass, "captcha_id": cid, "captcha_code": code,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/login", bytes.NewReader(b))
	req.RemoteAddr = ip
	rec := httptest.NewRecorder()
	s.handleLogin(rec, req)
	var out map[string]any
	_ = json.NewDecoder(rec.Body).Decode(&out)
	return rec.Code, out
}

// answerOf 取出测试用验证码答案（同包可直接读内存表）。
func answerOf(g *loginGuard, id string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.captchas[id].Answer
}

func TestLoginGuardThresholds(t *testing.T) {
	s, g, dir := testLoginServer(t)
	const ip = "198.51.100.7:12345"
	const host = "198.51.100.7"

	// 1~3 次：普通密码错误，第 3 次后要求验证码
	for i := 1; i <= 3; i++ {
		status, out := postLogin(t, s, ip, "admin", "bad", "", "")
		if status != http.StatusUnauthorized {
			t.Fatalf("第 %d 次失败应返回 401，实际 %d %v", i, status, out)
		}
	}
	st := g.state(host)
	if st.FailCount != 3 || !st.CaptchaRequired || st.Banned || st.Locked {
		t.Fatalf("3 次失败后状态异常: %+v", st)
	}

	// 第 4 次：不携带验证码，服务端拒绝且计入失败
	status, out := postLogin(t, s, ip, "admin", "bad", "", "")
	if status != http.StatusUnauthorized || out["code"] != "captcha_required" {
		t.Fatalf("缺验证码应被拒绝: %d %v", status, out)
	}
	if g.state(host).FailCount != 4 {
		t.Fatalf("缺验证码也应计入失败次数")
	}

	// 第 5 次：验证码正确但密码错误 → 触发 30 分钟封禁
	id, img := g.newCaptcha()
	if !strings.HasPrefix(img, "data:image/png;base64,") || len(img) < 200 {
		t.Fatalf("验证码图片 data URL 异常: %q", img[:min(40, len(img))])
	}
	status, out = postLogin(t, s, ip, "admin", "bad", id, answerOf(g, id))
	if status != http.StatusForbidden || out["code"] != "banned" {
		t.Fatalf("第 5 次失败应触发封禁: %d %v", status, out)
	}
	st = g.state(host)
	if !st.Banned || st.BanSeconds <= 0 || st.FailCount != 5 {
		t.Fatalf("封禁状态异常: %+v", st)
	}

	// 封禁期内即使带正确凭据也禁止登录
	status, _ = postLogin(t, s, ip, "admin", "secret", "", "")
	if status != http.StatusForbidden {
		t.Fatalf("封禁期应禁止登录，实际 %d", status)
	}

	// 时间推进 31 分钟：自动解封，失败次数保留、仍要求验证码
	base := g.now()
	g.now = func() time.Time { return base.Add(31 * time.Minute) }
	st = g.state(host)
	if st.Banned || !st.CaptchaRequired || st.FailCount != 5 {
		t.Fatalf("到期应自动解封且保留计数: %+v", st)
	}

	// 6~10 次：每次带新验证码但密码错误
	for i := 6; i <= 10; i++ {
		cid, _ := g.newCaptcha()
		ans := answerOf(g, cid)
		status, out = postLogin(t, s, ip, "admin", "bad", cid, ans)
		if status == http.StatusOK {
			t.Fatalf("第 %d 次不应登录成功", i)
		}
		if i == 10 && out["code"] != "locked" {
			t.Fatalf("第 10 次应返回 locked: %d %v", status, out)
		}
	}
	if g.state(host).FailCount != 10 {
		t.Fatalf("应累计 10 次失败，实际 %d", g.state(host).FailCount)
	}
	lock := filepath.Join(dir, loginLockFileName)
	if _, err := os.Stat(lock); err != nil {
		t.Fatalf("第 10 次应在程序目录生成 lock 文件: %v", err)
	}
	if !g.siteLocked() {
		t.Fatal("siteLocked 应为 true")
	}
	// 全站锁定后登录接口直接拒绝
	status, out = postLogin(t, s, "203.0.113.99:1234", "admin", "secret", "", "")
	if status != http.StatusForbidden || out["code"] != "locked" {
		t.Fatalf("全站锁定后应拒绝任何 IP: %d %v", status, out)
	}
	// 手动删除 lock 文件即解锁
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if g.siteLocked() {
		t.Fatal("删除 lock 文件后应解除全站锁定")
	}
}

func TestLoginSuccessResetsFailures(t *testing.T) {
	s, g, _ := testLoginServer(t)
	const ip = "198.51.100.8:1234"
	const host = "198.51.100.8"
	for i := 0; i < 2; i++ {
		postLogin(t, s, ip, "admin", "bad", "", "")
	}
	if g.state(host).FailCount != 2 {
		t.Fatal("应先累计 2 次失败")
	}
	status, out := postLogin(t, s, ip, "admin", "secret", "", "")
	if status != http.StatusOK || out["ok"] != "1" {
		t.Fatalf("正确凭据应登录成功: %d %v", status, out)
	}
	st := g.state(host)
	if st.FailCount != 0 || st.CaptchaRequired || st.Banned {
		t.Fatalf("登录成功应清空失败计数: %+v", st)
	}
}

func TestCaptchaIsOneTime(t *testing.T) {
	_, g, _ := testLoginServer(t)
	id, _ := g.newCaptcha()
	ans := answerOf(g, id)
	if !g.verifyCaptcha(id, ans) {
		t.Fatal("正确验证码应通过")
	}
	if g.verifyCaptcha(id, ans) {
		t.Fatal("验证码不得重复使用")
	}
	id2, _ := g.newCaptcha()
	ans2 := answerOf(g, id2)
	if g.verifyCaptcha(id2, "abcd") {
		t.Fatal("错误验证码不应通过")
	}
	if g.verifyCaptcha(id2, ans2) {
		t.Fatal("错误尝试后验证码应已被消费")
	}
}

func TestClientIPForLoginGuard(t *testing.T) {
	cases := []struct {
		remote, xff, xreal, want string
	}{
		{"203.0.113.9:5555", "", "", "203.0.113.9"},
		{"203.0.113.9:5555", "1.2.3.4", "", "203.0.113.9"}, // 外部直连不信任伪造头
		{"127.0.0.1:8080", "203.0.113.5, 10.0.0.1", "", "203.0.113.5"},
		{"[::1]:8080", "", "2001:db8::1", "2001:db8::1"},
		{"127.0.0.1:8080", "not-an-ip", "", "127.0.0.1"},
	}
	for _, c := range cases {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/login-state", nil)
		req.RemoteAddr = c.remote
		if c.xff != "" {
			req.Header.Set("X-Forwarded-For", c.xff)
		}
		if c.xreal != "" {
			req.Header.Set("X-Real-IP", c.xreal)
		}
		if got := clientIP(req); got != c.want {
			t.Errorf("clientIP(%s, XFF=%q, XRI=%q)=%s want %s", c.remote, c.xff, c.xreal, got, c.want)
		}
	}
}

func TestSiteLockBlocksProtectedRoutes(t *testing.T) {
	s, g, dir := testLoginServer(t)
	lock := filepath.Join(dir, loginLockFileName)
	if err := os.WriteFile(lock, []byte("locked"), 0600); err != nil {
		t.Fatal(err)
	}
	if !g.siteLocked() {
		t.Fatal("siteLocked 应为 true")
	}
	h := s.Handler()
	// 受保护 API 一律 403
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/overview", nil))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "全站已锁定") {
		t.Fatalf("锁定期间受保护 API 应 403: %d %s", rec.Code, rec.Body.String())
	}
	// 登录页仍可访问（用于展示锁定提示）
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/login", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("锁定期间登录页应可访问: %d", rec.Code)
	}
	// Agent 心跳等令牌接口不受影响（返回非 403 即可）
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/login-state", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("登录状态接口应可用: %d", rec.Code)
	}
	// 删除 lock 后恢复正常认证流程（未登录 → 401 而非 403 锁定）
	_ = os.Remove(lock)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/overview", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("解锁后应回到未登录 401: %d %s", rec.Code, rec.Body.String())
	}
}

// 全站锁定期间，已登录会话访问 /login 必须渲染锁定提示，
// 不能 302 到概览页（否则与网关的「受保护页 → /login」形成重定向死循环）。
func TestLoginPageNoRedirectLoopWhenLocked(t *testing.T) {
	s, _, dir := testLoginServer(t)
	lock := filepath.Join(dir, loginLockFileName)
	if err := os.WriteFile(lock, []byte("locked"), 0600); err != nil {
		t.Fatal(err)
	}
	tok := s.sess.new()
	newReq := func() *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/login", nil)
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
		return req
	}
	rec := httptest.NewRecorder()
	s.handleLoginPage(rec, newReq())
	if rec.Code != http.StatusOK {
		t.Fatalf("锁定期间 /login 应返回 200 展示提示，实际 %d", rec.Code)
	}
	// 删除 lock 后恢复原有「已登录 → 概览页」行为
	_ = os.Remove(lock)
	rec = httptest.NewRecorder()
	s.handleLoginPage(rec, newReq())
	if rec.Code != http.StatusFound {
		t.Fatalf("解锁后已登录访问 /login 应 302，实际 %d", rec.Code)
	}
}

func TestBasicAuthFailureIsCounted(t *testing.T) {
	s, g, _ := testLoginServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/overview", nil)
	req.RemoteAddr = "198.51.100.9:1234"
	req.SetBasicAuth("admin", "wrong")
	if s.authCheck(req) {
		t.Fatal("错误 Basic Auth 不应通过")
	}
	if g.state("198.51.100.9").FailCount != 1 {
		t.Fatalf("Basic Auth 失败应计入按 IP 的失败次数: %+v", g.state("198.51.100.9"))
	}
}

func TestCaptchaImageDecodable(t *testing.T) {
	_, g, _ := testLoginServer(t)
	_, img := g.newCaptcha()
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(img, "data:image/png;base64,"))
	if err != nil {
		t.Fatalf("验证码图片 base64 解码失败: %v", err)
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("验证码应为有效 PNG: %v", err)
	}
	if cfg.Width < 100 || cfg.Height < 30 {
		t.Fatalf("验证码图片尺寸异常: %+v", cfg)
	}
}

// 通过真实 HTTP 网关验证新增接口、登录页分级拦截与成功清空计数。
func TestLoginHTTPEndpoints(t *testing.T) {
	s, g, _ := testLoginServer(t)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	client := &http.Client{Timeout: 5 * time.Second}

	resp, err := client.Get(srv.URL + "/api/v1/login-state")
	if err != nil {
		t.Fatal(err)
	}
	var st loginState
	_ = json.NewDecoder(resp.Body).Decode(&st)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || st.CaptchaRequired || st.Locked {
		t.Fatalf("初始登录状态异常: %d %+v", resp.StatusCode, st)
	}

	resp, err = client.Get(srv.URL + "/api/v1/captcha")
	if err != nil {
		t.Fatal(err)
	}
	var capResp struct {
		ID    string `json:"id"`
		Image string `json:"image"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&capResp)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || capResp.ID == "" || !strings.HasPrefix(capResp.Image, "data:image/png;base64,") {
		t.Fatalf("验证码接口异常: %d id=%q image=%q", resp.StatusCode, capResp.ID, capResp.Image[:min(32, len(capResp.Image))])
	}

	post := func(pass, cid, code string) (int, struct {
		Code  string     `json:"code"`
		State loginState `json:"state"`
		OK    string     `json:"ok"`
	}) {
		t.Helper()
		b, _ := json.Marshal(map[string]string{"username": "admin", "password": pass,
			"captcha_id": cid, "captcha_code": code})
		r, err := client.Post(srv.URL+"/api/v1/login", "application/json", bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Code  string     `json:"code"`
			State loginState `json:"state"`
			OK    string     `json:"ok"`
		}
		_ = json.NewDecoder(r.Body).Decode(&out)
		r.Body.Close()
		return r.StatusCode, out
	}
	var last struct {
		Code  string     `json:"code"`
		State loginState `json:"state"`
		OK    string     `json:"ok"`
	}
	for i := 0; i < 3; i++ {
		_, last = post("bad", "", "")
	}
	if !last.State.CaptchaRequired || last.State.FailCount != 3 {
		t.Fatalf("3 次失败后应要求验证码: %+v", last.State)
	}
	status, out := post("bad", "", "")
	if status != http.StatusUnauthorized || out.Code != "captcha_required" {
		t.Fatalf("缺验证码应被拒绝: %d %+v", status, out)
	}

	// 正确验证码 + 正确密码 → 登录成功，计数清零
	cid, _ := g.newCaptcha()
	ans := answerOf(g, cid)
	status, out = post("secret", cid, ans)
	if status != http.StatusOK || out.OK != "1" {
		t.Fatalf("验证码通过后应登录成功: %d %+v", status, out)
	}
	resp, _ = client.Get(srv.URL + "/api/v1/login-state")
	var after loginState
	_ = json.NewDecoder(resp.Body).Decode(&after)
	resp.Body.Close()
	if after.FailCount != 0 || after.CaptchaRequired {
		t.Fatalf("登录成功应清空计数: %+v", after)
	}
}

// Agent 重启后需要先校准逻辑时钟才能生成有效 HMAC 凭证；时间端点必须公开。
func TestServerTimeEndpointPublic(t *testing.T) {
	s, _, _ := testLoginServer(t)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/time", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("公开时间端点应返回 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		ServerTS int64 `json:"server_ts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if d := time.Now().UnixMilli() - out.ServerTS; d > 5000 || d < -5000 {
		t.Fatalf("server_ts 偏差过大: %dms", d)
	}
}
