package master

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"x-watch/internal/common"
)

const (
	sessionCookie = "dt_session"
	sessionTTL    = 24 * time.Hour
)

// sessions 内存会话表（重启后需重新登录）。
type sessions struct {
	mu sync.Mutex
	m  map[string]time.Time
}

func newSessions() *sessions {
	return &sessions{m: map[string]time.Time{}}
}

func (ss *sessions) new() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	tok := hex.EncodeToString(b)
	ss.mu.Lock()
	ss.m[tok] = time.Now().Add(sessionTTL)
	ss.mu.Unlock()
	return tok
}

func (ss *sessions) valid(tok string) bool {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	exp, ok := ss.m[tok]
	if !ok {
		return false
	}
	if time.Now().After(exp) {
		delete(ss.m, tok)
		return false
	}
	ss.m[tok] = time.Now().Add(sessionTTL) // 滑动续期
	return true
}

func (ss *sessions) drop(tok string) {
	ss.mu.Lock()
	delete(ss.m, tok)
	ss.mu.Unlock()
}

// checkCreds 校验管理员账号（来自 x-watch.yaml，密码密文存储）。
func (s *Server) checkCreds(user, pass string) bool {
	return s.cfg != nil && s.cfg.CheckCreds(user, pass)
}

// authCheck 会话 Cookie 或 Basic Auth 任一通过即可。
// Basic Auth 是登录页之外的另一条认证入口，同样纳入按 IP 的失败计数与封禁判定，
// 避免绕过登录页的防爆破策略；已登录的有效会话不受临时封禁影响。
func (s *Server) authCheck(r *http.Request) bool {
	if c, err := r.Cookie(sessionCookie); err == nil && s.sess.valid(c.Value) {
		return true
	}
	user, pass, ok := r.BasicAuth()
	if !ok {
		return false
	}
	g := s.guardRef()
	ip := clientIP(r)
	if g.banned(ip) {
		return false
	}
	if !s.checkCreds(user, pass) {
		log.Printf("[auth] Basic Auth 校验失败 (来自 %s)", ip)
		g.failure(ip)
		return false
	}
	g.reset(ip)
	return true
}

// handleLoginPage 登录页。
func (s *Server) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	// 全站锁定期间即使持有有效会话也停留在登录页展示锁定提示，
	// 否则会与网关「受保护页面 → /login」形成互相重定向的死循环。
	if !s.guardRef().siteLocked() && s.authCheck(r) {
		http.Redirect(w, r, "/overview.html", http.StatusFound)
		return
	}
	b, err := fs.ReadFile(s.ui, "login.html")
	if err != nil {
		http.Error(w, "login page not found", 500)
		return
	}
	// 登录页版本号由当前二进制注入，避免前端硬编码后升级时仍旧显示旧版本。
	b = bytes.Replace(b, []byte("{{VERSION}}"), []byte(common.Version), 1)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	_, _ = w.Write(b)
}

// handleLogin POST 登录：按 IP 分级防护（验证码 → 30 分钟封禁 → 全站锁定）。
func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fail(w, 405, "method not allowed")
		return
	}
	g := s.guardRef()
	ip := clientIP(r)
	st := g.state(ip)
	if st.Locked {
		loginFail(w, 403, "locked", "全站已锁定：请管理员手动删除程序目录下的 "+loginLockFileName+" 文件后重试", st)
		return
	}
	if st.Banned {
		loginFail(w, 403, "banned", banMessage(st.BanSeconds), st)
		return
	}
	var req struct {
		Username    string `json:"username"`
		Password    string `json:"password"`
		CaptchaID   string `json:"captcha_id"`
		CaptchaCode string `json:"captcha_code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, 400, "bad json")
		return
	}
	// 连续失败达到阈值后，验证码由服务端强制校验：不通过就不做密码校验，
	// 请求不会被当作有效登录尝试，但仍计入失败次数。
	if st.CaptchaRequired && !g.verifyCaptcha(req.CaptchaID, req.CaptchaCode) {
		msg, code := "验证码错误或已过期，请重新输入", "bad_captcha"
		if strings.TrimSpace(req.CaptchaID) == "" || strings.TrimSpace(req.CaptchaCode) == "" {
			msg, code = "连续登录失败，请先输入验证码", "captcha_required"
		}
		s.loginFailure(w, g, ip, 401, code, msg)
		return
	}
	// 防爆破：简单 sleep
	time.Sleep(200 * time.Millisecond)
	if !s.checkCreds(req.Username, req.Password) {
		log.Printf("[auth] 登录失败: %s (来自 %s)", req.Username, ip)
		s.loginFailure(w, g, ip, 401, "bad_creds", "用户名或密码错误")
		return
	}
	g.reset(ip) // 登录成功清空该 IP 的连续失败计数
	tok := s.sess.new()
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    tok,
		Path:     "/",
		HttpOnly: true,
		MaxAge:   int(sessionTTL.Seconds()),
	})
	log.Printf("[auth] 登录成功: %s (来自 %s)", req.Username, ip)
	writeJSON(w, 200, map[string]string{"ok": "1"})
}

func banMessage(banSeconds int) string {
	mins := (banSeconds + 59) / 60
	return fmt.Sprintf("登录失败次数过多，该 IP 已被临时封禁，请约 %d 分钟后重试", mins)
}

// loginFailure 统一记录失败并按最新状态升级响应（可能刚好触发封禁或全站锁定）。
func (s *Server) loginFailure(w http.ResponseWriter, g *loginGuard, ip string, status int, code, msg string) {
	st := g.failure(ip)
	switch {
	case st.Locked:
		loginFail(w, 403, "locked", "连续登录失败次数过多，全站已锁定：请管理员手动删除程序目录下的 "+loginLockFileName+" 文件", st)
	case st.Banned:
		loginFail(w, 403, "banned", banMessage(st.BanSeconds), st)
	default:
		loginFail(w, status, code, msg, st)
	}
}

// loginFail 登录失败响应：保留原有 error 字段，另带 code 与 state 供前端渲染。
func loginFail(w http.ResponseWriter, status int, code, msg string, st loginState) {
	writeJSON(w, status, map[string]any{"error": msg, "code": code, "state": st})
}

// handleCaptcha GET：生成一次性图片验证码（免登录，供登录页展示）。
func (s *Server) handleCaptcha(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		fail(w, 405, "method not allowed")
		return
	}
	id, img := s.guardRef().newCaptcha()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, map[string]string{"id": id, "image": img})
}

// handleLoginState GET：返回当前 IP 的登录防护状态（免登录）。
func (s *Server) handleLoginState(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		fail(w, 405, "method not allowed")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, s.guardRef().state(clientIP(r)))
}

// handleLoginInfo 登录页提示信息（是否为初始密码）。
func (s *Server) handleLoginInfo(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]bool{
		"default_pass": s.cfg != nil && s.cfg.PasswordIsDefault(),
	})
}

// handleLogout 退出登录。
func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		s.sess.drop(c.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1})
	writeJSON(w, 200, map[string]string{"ok": "1"})
}
