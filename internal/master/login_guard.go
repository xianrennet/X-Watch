package master

// 登录安全防护：按来源 IP 统计连续登录失败次数，分级启用验证码、临时封禁与全站锁定。
//
// 阈值（编译期常量，不提供配置文件 / 环境变量 / 设置页覆盖）：
//   连续失败 3 次  → 后续登录必须先通过图片验证码；
//   连续失败 5 次  → 该 IP 封禁 30 分钟，到期自动解封（解封后失败计数保留）；
//   连续失败 10 次 → 在程序目录生成 lock 文件，全站禁止任何人登录；
//   解除全站锁定   → 只能由管理员手动删除程序目录下的 lock 文件；
//   登录成功       → 清空该 IP 的失败计数。
//
// 计数保存在内存，主控重启后重新计数；全站锁定以磁盘上的 lock 文件为准，重启后仍有效。

import (
	"bytes"
	crand "crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"log"
	"math/rand"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	loginCaptchaThreshold = 3
	loginBanThreshold     = 5
	loginLockThreshold    = 10
	loginBanDuration      = 30 * time.Minute
	loginLockFileName     = "lock"
	loginRecordTTL        = 24 * time.Hour // 长时间无失败后自动重新计数，避免陈旧计数与内存膨胀
	captchaTTL            = 5 * time.Minute
	captchaLength         = 4
	captchaMaxItems       = 500 // 验证码接口可被匿名调用，限制内存占用
)

// loginLockPath 全站锁定文件的完整路径（程序目录/lock）。
func loginLockPath() string { return filepath.Join(ProgramDir(), loginLockFileName) }

// loginState 是 GET /api/v1/login-state 的响应结构，同时供登录失败响应携带。
type loginState struct {
	CaptchaRequired bool `json:"captcha_required"` // 本次登录是否必须先通过验证码
	Locked          bool `json:"locked"`           // 全站锁定（lock 文件存在）
	Banned          bool `json:"banned"`           // 该 IP 是否处于 30 分钟封禁期
	BanSeconds      int  `json:"ban_seconds"`      // 封禁剩余秒数
	FailCount       int  `json:"fail_count"`       // 当前连续失败次数
	RemainCaptcha   int  `json:"remain_captcha"`   // 距离要求验证码还剩几次
	RemainBan       int  `json:"remain_ban"`       // 距离封禁还剩几次
	RemainLock      int  `json:"remain_lock"`      // 距离全站锁定还剩几次
}

type loginFailRecord struct {
	Count       int
	BannedUntil time.Time
	LastFailed  time.Time
}

type captchaItem struct {
	Answer  string
	Expires time.Time
}

type loginGuard struct {
	mu       sync.Mutex
	fails    map[string]*loginFailRecord
	captchas map[string]*captchaItem
	lockPath string
	now      func() time.Time // 测试可注入时钟
}

func newLoginGuard(dir string) *loginGuard {
	return &loginGuard{
		fails:    map[string]*loginFailRecord{},
		captchas: map[string]*captchaItem{},
		lockPath: filepath.Join(dir, loginLockFileName),
		now:      time.Now,
	}
}

// clientIP 取登录来源 IP。
// 只信任 TCP 连接地址；仅当连接来自本机回环（典型 Nginx / Caddy 本机反代）时，
// 才采信 X-Forwarded-For 的第一个地址或 X-Real-IP，避免外部伪造请求头绕过按 IP 计数。
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil {
		host = strings.TrimSpace(r.RemoteAddr)
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			first := strings.TrimSpace(strings.Split(xff, ",")[0])
			if v := net.ParseIP(first); v != nil {
				return v.String()
			}
		}
		if v := net.ParseIP(strings.TrimSpace(r.Header.Get("X-Real-IP"))); v != nil {
			return v.String()
		}
	}
	if host == "" {
		return "unknown"
	}
	return host
}

// siteLocked 全站锁定状态以 lock 文件是否存在为准：手动删除即解锁，不缓存。
func (g *loginGuard) siteLocked() bool {
	_, err := os.Stat(g.lockPath)
	return err == nil
}

// cleanup 惰性清理过期验证码与长期无失败的记录（调用方须持有 g.mu）。
func (g *loginGuard) cleanup(now time.Time) {
	for id, c := range g.captchas {
		if now.After(c.Expires) {
			delete(g.captchas, id)
		}
	}
	for ip, rec := range g.fails {
		if now.Sub(rec.LastFailed) > loginRecordTTL && now.After(rec.BannedUntil) {
			delete(g.fails, ip)
		}
	}
}

// state 返回该 IP 当前的登录防护状态，并顺带完成封禁到期自动解封。
func (g *loginGuard) state(ip string) loginState {
	st := loginState{Locked: g.siteLocked()}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	g.cleanup(now)
	if rec := g.fails[ip]; rec != nil {
		st.FailCount = rec.Count
		if rec.BannedUntil.After(now) {
			st.Banned = true
			st.BanSeconds = int((rec.BannedUntil.Sub(now) + time.Second - 1) / time.Second)
		} else if !rec.BannedUntil.IsZero() {
			rec.BannedUntil = time.Time{} // 到期自动解封，失败次数保留
			log.Printf("[auth] IP %s 封禁到期，已自动解封（累计失败 %d 次，仍需验证码）", ip, rec.Count)
		}
	}
	st.CaptchaRequired = st.FailCount >= loginCaptchaThreshold && !st.Banned && !st.Locked
	st.RemainCaptcha = max(0, loginCaptchaThreshold-st.FailCount)
	st.RemainBan = max(0, loginBanThreshold-st.FailCount)
	st.RemainLock = max(0, loginLockThreshold-st.FailCount)
	return st
}

// banned 供 Basic Auth 旁路快速判定（调用方须自行处理未登录响应）。
func (g *loginGuard) banned(ip string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	rec := g.fails[ip]
	if rec == nil {
		return false
	}
	now := g.now()
	if rec.BannedUntil.After(now) {
		return true
	}
	if !rec.BannedUntil.IsZero() {
		rec.BannedUntil = time.Time{}
	}
	return false
}

// failure 记录一次登录失败，返回记录后的防护状态。
func (g *loginGuard) failure(ip string) loginState {
	g.mu.Lock()
	now := g.now()
	g.cleanup(now)
	rec := g.fails[ip]
	if rec == nil {
		rec = &loginFailRecord{}
		g.fails[ip] = rec
	}
	rec.Count++
	rec.LastFailed = now

	switch {
	case rec.Count == loginBanThreshold:
		rec.BannedUntil = now.Add(loginBanDuration)
		log.Printf("[auth] IP %s 连续登录失败 %d 次，临时封禁 %v", ip, rec.Count, loginBanDuration)
	case rec.Count >= loginLockThreshold:
		// 每次达到 / 超过阈值都重试写盘：程序目录临时不可写时可恢复。
		g.writeLock(ip, rec.Count, now)
	}
	g.mu.Unlock()
	return g.state(ip)
}

// writeLock 生成全站锁定文件（调用方须持有 g.mu）。
func (g *loginGuard) writeLock(ip string, count int, now time.Time) {
	content := fmt.Sprintf(
		"X-Watch 全站登录锁定\n触发时间: %s\n触发来源 IP: %s\n连续失败次数: %d\n解除方式: 由管理员手动删除本文件（%s）后重启或刷新页面即可恢复登录。\n",
		now.Format("2006-01-02 15:04:05"), ip, count, g.lockPath)
	if err := os.WriteFile(g.lockPath, []byte(content), 0600); err != nil {
		log.Printf("[auth] 生成全站锁定文件失败 %s: %v", g.lockPath, err)
		return
	}
	log.Printf("[auth] IP %s 连续登录失败 %d 次，已生成全站锁定文件 %s", ip, count, g.lockPath)
}

// reset 登录成功后清空该 IP 的连续失败计数（不影响全站 lock 文件）。
func (g *loginGuard) reset(ip string) {
	g.mu.Lock()
	delete(g.fails, ip)
	g.mu.Unlock()
}

// newCaptcha 生成一次性图片验证码，返回验证码 ID 与可直接用于 <img src> 的 data URL。
func (g *loginGuard) newCaptcha() (string, string) {
	b := make([]byte, captchaLength)
	if _, err := crand.Read(b); err != nil {
		// crypto/rand 失败时不应发生；退化为本时间戳异或，保证仍有验证码可用
		n := time.Now().UnixNano()
		for i := range b {
			b[i] = byte(n >> (8 * i))
		}
	}
	answer := ""
	for _, v := range b {
		answer += string(rune('0' + int(v)%10))
	}
	idb := make([]byte, 16)
	_, _ = crand.Read(idb)
	id := hex.EncodeToString(idb)

	g.mu.Lock()
	now := g.now()
	g.cleanup(now)
	if len(g.captchas) >= captchaMaxItems {
		// 达到上限时清掉一半，防止匿名刷接口撑爆内存
		n := 0
		for k := range g.captchas {
			delete(g.captchas, k)
			n++
			if n >= captchaMaxItems/2 {
				break
			}
		}
	}
	g.captchas[id] = &captchaItem{Answer: answer, Expires: now.Add(captchaTTL)}
	g.mu.Unlock()
	return id, "data:image/png;base64," + base64.StdEncoding.EncodeToString(renderCaptchaPNG(answer))
}

// verifyCaptcha 校验验证码；无论对错都立即消费（一次性），防止重放。
func (g *loginGuard) verifyCaptcha(id, code string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	item := g.captchas[id]
	delete(g.captchas, id)
	if item == nil || g.now().After(item.Expires) {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(code), item.Answer)
}

// 5x7 点阵数字字模（仅 0-9，避免字母形近歧义）。
var captchaDigitFont = [10][7]string{
	{"01110", "10001", "10011", "10101", "11001", "10001", "01110"},
	{"00100", "01100", "00100", "00100", "00100", "00100", "01110"},
	{"01110", "10001", "00001", "00010", "00100", "01000", "11111"},
	{"11111", "00010", "00100", "00010", "00001", "10001", "01110"},
	{"00010", "00110", "01010", "10010", "11111", "00010", "00010"},
	{"11111", "10000", "11110", "00001", "00001", "10001", "01110"},
	{"00110", "01000", "10000", "11110", "10001", "10001", "01110"},
	{"11111", "00001", "00010", "00100", "01000", "01000", "01000"},
	{"01110", "10001", "10001", "01110", "10001", "10001", "01110"},
	{"01110", "10001", "10001", "01111", "00001", "00010", "01100"},
}

// renderCaptchaPNG 用标准库绘制 PNG 验证码：点阵数字 + 干扰线 + 噪点，无第三方依赖。
func renderCaptchaPNG(text string) []byte {
	const (
		scale   = 4
		padX    = 14
		charGap = 6
	)
	w, h := 150, 48
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	// 浅色底：深色 / 亮色主题下都能看清，图片不依赖页面主题变量
	bg := color.RGBA{R: 238, G: 243, B: 251, A: 255}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, bg)
		}
	}
	randColor := func() color.RGBA {
		pal := []color.RGBA{
			{R: 30, G: 64, B: 120, A: 255},
			{R: 47, G: 88, B: 180, A: 255},
			{R: 88, G: 60, B: 150, A: 255},
			{R: 12, G: 120, B: 140, A: 255},
		}
		return pal[rand.Intn(len(pal))]
	}
	setPx := func(x, y int, c color.RGBA) {
		if x >= 0 && x < w && y >= 0 && y < h {
			img.Set(x, y, c)
		}
	}
	// 干扰线
	for i := 0; i < 4; i++ {
		c := color.RGBA{R: uint8(120 + rand.Intn(110)), G: uint8(130 + rand.Intn(100)), B: uint8(170 + rand.Intn(80)), A: 255}
		x0, y0 := rand.Intn(w), rand.Intn(h)
		x1, y1 := rand.Intn(w), rand.Intn(h)
		steps := w
		for k := 0; k <= steps; k++ {
			x := x0 + (x1-x0)*k/steps
			y := y0 + (y1-y0)*k/steps
			setPx(x, y, c)
			setPx(x, y+1, c)
		}
	}
	// 噪点
	for i := 0; i < 160; i++ {
		setPx(rand.Intn(w), rand.Intn(h), color.RGBA{R: uint8(150 + rand.Intn(90)), G: uint8(160 + rand.Intn(80)), B: uint8(190 + rand.Intn(60)), A: 255})
	}
	// 字符
	for idx, ch := range text {
		if ch < '0' || ch > '9' {
			continue
		}
		font := captchaDigitFont[ch-'0']
		c := randColor()
		ox := padX + idx*(5*scale+charGap)
		oy := 9 + rand.Intn(4)
		for row, bits := range font {
			for col, bit := range bits {
				if bit != '1' {
					continue
				}
				for dy := 0; dy < scale; dy++ {
					for dx := 0; dx < scale; dx++ {
						setPx(ox+col*scale+dx, oy+row*scale+dy, c)
					}
				}
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		log.Printf("[auth] 验证码图片编码失败: %v", err)
		return nil
	}
	return buf.Bytes()
}
