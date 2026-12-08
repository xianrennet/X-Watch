package master

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/smtp"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"x-watch/internal/common"
)

const alertTimeLayout = "2006-01-02 15:04:05" // 告警文案统一时间戳（服务器本地时间）

// 告警通知模板默认格式（用户留空时使用）。支持占位符：{系统名称}{时间}{类型}{任务}{节点}{消息}{详情}
const (
	defaultAlertTplIssue          = "{系统名称} 告警\n时间：{时间}\n{消息}\n{详情}"
	defaultAlertTplRecover        = "{系统名称} 恢复\n时间：{时间}\n{消息}\n{详情}"
	defaultAlertSubjectTpl        = "{系统名称} 告警 [{时间}]"
	defaultAlertRecoverSubjectTpl = "{系统名称} 恢复 [{时间}]"
)

// isAlertSymbol 判断是否为需要去掉的图形 / 装饰符号。
// 只认非 ASCII 的符号类字符（⚫🔴🟢✅▲●◆★ 等，含变体选择符与零宽连接符），
// ASCII 的 | + = % 等保持原样——MTR 原始输出靠 | 与空格对齐，不能动。
// 方向箭头（← → ↔ ↑ ↓）是有语义的分隔符：任务名「互拨 A→B」、正文「节点 X → 目标 Y」
// 都依赖它区分两端，误删会让两个节点名黏在一起，故列入白名单保留。
func isAlertSymbol(r rune) bool {
	if r <= 127 {
		return false
	}
	switch r {
	case '\uFE0E', '\uFE0F', '\u200D', '\u20E3': // 变体选择符 / 零宽连接符 / 键帽
		return true
	case '\u2190', '\u2191', '\u2192', '\u2193', '\u2194': // ← ↑ → ↓ ↔ 方向箭头保留
		return false
	}
	return unicode.IsSymbol(r)
}

// stripAlertDecor 去掉告警正文中的图形符号及其后紧跟的一个空格；行首符号连同前面的缩进一起去掉。
// 其余缩进原样保留（MTR 代码块靠缩进对齐，不能整行 TrimSpace）。
func stripAlertDecor(s string) string {
	if s == "" {
		return s
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(s, "\n")
	for i, ln := range lines {
		lead := strings.TrimLeft(ln, " \t\u3000")
		if lead != ln {
			if r, _ := utf8.DecodeRuneInString(lead); isAlertSymbol(r) {
				ln = lead
			}
		}
		var b strings.Builder
		skipSpace := false
		for _, r := range ln {
			if isAlertSymbol(r) {
				skipSpace = true
				continue
			}
			if skipSpace && (r == ' ' || r == '\t' || r == '\u3000') {
				skipSpace = false
				continue
			}
			skipSpace = false
			b.WriteRune(r)
		}
		lines[i] = strings.TrimRight(b.String(), " \t\r")
	}
	return strings.Join(lines, "\n")
}

// blankBeforeAlertTime 匹配时间行前的空行（{详情} 为空时模板会留下一个空行）。
var blankBeforeAlertTime = regexp.MustCompile(`\n[ \t]*\n+([ \t]*时间[ \t]*[：:])`)

// removeBlankBeforeTime 去掉时间戳行前的空行，让「时间」紧贴正文最后一行。
func removeBlankBeforeTime(s string) string {
	for blankBeforeAlertTime.MatchString(s) {
		s = blankBeforeAlertTime.ReplaceAllString(s, "\n$1")
	}
	return s
}

// alertTimeLine 匹配模板里独立成行的「时间：{时间}」。
var alertTimeLine = regexp.MustCompile(`(?m)^[ \t]*时间[ \t]*[：:][ \t]*\{时间\}[ \t]*\r?\n?`)

// moveAlertTimeToEnd 把模板中的时间戳行统一挪到正文最后一行；
// 模板没写时间（用户主动去掉）时保持原样，不强行补。
func moveAlertTimeToEnd(tpl string) string {
	if !alertTimeLine.MatchString(tpl) {
		return tpl
	}
	rest := strings.TrimRight(alertTimeLine.ReplaceAllString(tpl, ""), " \t\r\n")
	if rest == "" {
		return "时间：{时间}"
	}
	return rest + "\n时间：{时间}"
}

// alertTypeCN 把内部告警类型映射为中文展示词（用于模板 {类型} 占位符）。
var alertTypeCN = map[string]string{
	"fail":    "故障",
	"recover": "恢复",
	"latency": "延迟过高",
	"ssl":     "证书告警",
	"loss":    "丢包异常",
	"offline": "节点离线",
	"info":    "提示",
}

func alertTypeLabel(t string) string {
	if s, ok := alertTypeCN[t]; ok {
		return s
	}
	return t
}

// renderAlertTpl 把模板中的 {占位符} 替换为实际值；未提供的占位符保持原样（便于排查）。
func renderAlertTpl(tpl string, vars map[string]string) string {
	for k, v := range vars {
		tpl = strings.ReplaceAll(tpl, "{"+k+"}", v)
	}
	return tpl
}

// cleanAlertText 折叠多余空行并去掉尾部空白，避免 {详情} 为空时残留空行。
func cleanAlertText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	for strings.Contains(s, "\n\n\n") {
		s = strings.ReplaceAll(s, "\n\n\n", "\n\n")
	}
	return strings.TrimRight(s, " \t\n")
}

// alertChannelEnabled 判断某渠道本次是否应推送：需在全局启用且配置完整，并落在 channels 选择内。
// channels 为空表示不限制（推所有已启用渠道）。抽出为纯函数便于单测。
func alertChannelEnabled(st common.Settings, channels []string, id string) bool {
	if !common.AlertChannelWanted(channels, id) {
		return false
	}
	switch id {
	case common.AlertChannelWecom:
		return st.AlertWecom && strings.TrimSpace(st.WebhookURL) != ""
	case common.AlertChannelDingtalk:
		return st.AlertDingtalk && strings.TrimSpace(st.DingTalkURL) != ""
	case common.AlertChannelFeishu:
		return st.AlertFeishu && strings.TrimSpace(st.FeishuURL) != ""
	case common.AlertChannelCustom:
		return st.AlertCustom && strings.TrimSpace(st.CustomURL) != ""
	case common.AlertChannelEmail:
		return st.AlertEmail && strings.TrimSpace(st.SMTPHost) != "" && strings.TrimSpace(st.EmailTo) != ""
	}
	return false
}

// sendAlert 推送告警到所有启用渠道（兼容旧调用：等价于 sendAlertTo 传空渠道列表）。
func (s *Server) sendAlert(alertType, taskName, agentName, message, detail string) {
	s.sendAlertTo(alertType, taskName, agentName, message, detail, nil)
}

// sendAlertTo 推送告警到指定渠道并落告警记录（异步调用安全）。
// channels 为渠道标识（见 common.AlertChannel*）；为空表示推送到所有已启用渠道（兼容旧行为）。
func (s *Server) sendAlertTo(alertType, taskName, agentName, message, detail string, channels []string) {
	// 告警记录与推送共用同一份纯文字文案：图形符号在这里统一去掉，记录里看到的也不带符号。
	message = stripAlertDecor(message)
	detail = stripAlertDecor(detail)
	now := time.Now()
	stamp := now.Format(alertTimeLayout)
	alert := common.Alert{
		ID:        genID("al"),
		Time:      now,
		Type:      alertType,
		TaskName:  taskName,
		AgentName: agentName,
		Message:   message,
		Detail:    detail,
	}

	s.store.Lock()
	st := s.store.Data.Settings
	s.store.Unlock()

	// 渲染通知文案（模板优先，留空回退内置默认）
	sysName := strings.TrimSpace(st.SystemName)
	if sysName == "" {
		sysName = "X-Watch"
	}
	taskLabel := strings.TrimSpace(taskName)
	if taskLabel == "" {
		taskLabel = "—"
	}
	agentLabel := strings.TrimSpace(agentName)
	if agentLabel == "" {
		agentLabel = "—"
	}
	// 各渠道统一推送纯文本（含企业微信 markdown 也仅当普通文本处理），
	// 因此先去掉拨测逻辑里用于加粗的标记 **，避免钉钉/飞书/邮件出现裸星号、企业微信出现多余加粗。
	vars := map[string]string{
		"系统名称": sysName,
		"时间":   stamp,
		"类型":   alertTypeLabel(alertType),
		"任务":   taskLabel,
		"节点":   agentLabel,
		"消息":   strings.ReplaceAll(message, "**", ""),
		"详情":   strings.ReplaceAll(detail, "**", ""),
	}
	tpl := st.AlertTplIssue
	defTpl := defaultAlertTplIssue
	if alertType == "recover" {
		tpl = st.AlertTplRecover
		defTpl = defaultAlertTplRecover
	}
	if strings.TrimSpace(tpl) == "" {
		tpl = defTpl
	}
	// 时间戳一律收到最后一行；正文里的装饰性符号（⚫🔴🟢 等）统一去掉。
	text := cleanAlertText(stripAlertDecor(renderAlertTpl(moveAlertTimeToEnd(tpl), vars)))
	text = removeBlankBeforeTime(text)

	subjTpl := st.AlertSubjectTpl
	defSubjTpl := defaultAlertSubjectTpl
	if alertType == "recover" {
		subjTpl = st.AlertRecoverSubjectTpl
		defSubjTpl = defaultAlertRecoverSubjectTpl
	}
	if strings.TrimSpace(subjTpl) == "" {
		subjTpl = defSubjTpl
	}
	subject := strings.ReplaceAll(renderAlertTpl(subjTpl, vars), "\n", " ")
	subject = strings.ReplaceAll(subject, "\r", " ")

	enabled := 0
	delivered := false
	var errs []string
	push := func(name string, fn func(string) bool, content string) {
		if fn(content) {
			delivered = true
		} else {
			errs = append(errs, name)
		}
	}
	// 指定渠道时只推所选渠道；未指定则推所有已启用渠道（兼容旧行为）。
	// 注意：所选渠道仍需在全局配置中"启用且已配置地址/账号"，否则不会发送。
	if alertChannelEnabled(st, channels, common.AlertChannelWecom) {
		enabled++
		push("企业微信", postWebhook(st.WebhookURL, st.WecomSecret), text)
	}
	if alertChannelEnabled(st, channels, common.AlertChannelDingtalk) {
		enabled++
		push("钉钉", postDingtalk(st.DingTalkURL, st.DingTalkSecret), text)
	}
	if alertChannelEnabled(st, channels, common.AlertChannelFeishu) {
		enabled++
		push("飞书", postFeishuTo(st.FeishuURL, st.FeishuSecret), text)
	}
	if alertChannelEnabled(st, channels, common.AlertChannelCustom) {
		enabled++
		push("自定义", postCustomWebhook(st.CustomURL), text)
	}
	if alertChannelEnabled(st, channels, common.AlertChannelEmail) {
		enabled++
		push("邮件", func(content string) bool {
			return sendEmail(st, strings.Split(st.EmailTo, ","), subject, content)
		}, text)
	}

	if enabled == 0 {
		if common.IsNoAlertChannel(channels) {
			alert.Detail = "(任务未勾选告警渠道，仅记录) " + detail
		} else {
			alert.Detail = "(未启用任何告警渠道，仅记录) " + detail
		}
		// 告警明细仅留进程日志，不进入「系统日志」页面：
		// 探测失败会高频触发，整段 ping 输出/连续失败文案会把系统日志刷屏，
		// 告警本身已在「告警记录」「故障事件」里完整留存，无需重复入库。
		logfQuiet("[alert] %s | %s | %s", alertType, taskName, message)
	} else {
		alert.Detail = detail
		alert.Delivered = delivered
		if !delivered {
			alert.Detail = "(推送失败渠道: " + strings.Join(errs, ",") + ") " + detail
		}
	}

	s.store.Lock()
	s.store.Data.AddAlert(alert)
	s.store.Unlock()
	logfQuiet("[alert] %s | %s | %s | delivered=%v", alertType, taskName, message, alert.Delivered)
}

// postWebhook 发送企业微信 markdown 消息。secret 为可选的 Webhook key：
// 配置后覆盖 URL 中的 key 参数；留空则沿用 URL 自带 key。
func postWebhook(url_, secret string) func(string) bool {
	target := webhookWithSecret(url_, secret)
	return func(content string) bool {
		// 企业微信 markdown 上限 4096 字节，超出截断（保留 UTF-8 完整性）
		if len(content) > 4000 {
			content = truncateUTF8(content, 4000)
		}
		body, _ := json.Marshal(map[string]any{
			"msgtype":  "markdown",
			"markdown": map[string]string{"content": content},
		})
		return postJSON(target, body)
	}
}

// webhookWithSecret 把企业微信密钥写入 Webhook 的 key 查询参数。
func webhookWithSecret(url_, secret string) string {
	secret = strings.TrimSpace(secret)
	if secret == "" || strings.Contains(secret, "*") {
		return url_
	}
	u, err := url.Parse(url_)
	if err != nil || u.Scheme == "" {
		return url_
	}
	q := u.Query()
	q.Set("key", secret)
	u.RawQuery = q.Encode()
	return u.String()
}

// postDingtalk 发送钉钉机器人 text 消息（支持加签）。返回闭包以便携带配置。
func postDingtalk(webhook, secret string) func(string) bool {
	return func(content string) bool {
		u := webhook
		if secret != "" {
			ts := time.Now().UnixMilli()
			sign := dingTalkSign(ts, secret)
			sep := "?"
			if strings.Contains(u, "?") {
				sep = "&"
			}
			u = fmt.Sprintf("%s%stimestamp=%d&sign=%s", u, sep, ts, url.QueryEscape(sign))
		}
		body, _ := json.Marshal(map[string]any{
			"msgtype": "text",
			"text":    map[string]string{"content": content},
		})
		return postJSON(u, body)
	}
}

// dingTalkSign 钉钉加签：HMAC-SHA256(secret, "timestamp\nsecret") 后 base64。
func dingTalkSign(ts int64, secret string) string {
	h := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(h, "%d\n%s", ts, secret)
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

// postFeishuTo 发送飞书机器人 text 消息。secret 可选，配置后按飞书签名校验规则附带 timestamp / sign。
func postFeishuTo(webhook, secret string) func(string) bool {
	secret = strings.TrimSpace(secret)
	if strings.Contains(secret, "*") {
		secret = ""
	}
	return func(content string) bool {
		payload := map[string]any{
			"msg_type": "text",
			"content":  map[string]string{"text": content},
		}
		if secret != "" {
			ts := time.Now().Unix()
			payload["timestamp"] = strconv.FormatInt(ts, 10)
			payload["sign"] = feishuSign(secret, ts)
		}
		body, _ := json.Marshal(payload)
		return postJSON(webhook, body)
	}
}

// feishuSign 飞书加签：HMAC-SHA256(secret, "timestamp\nsecret") 后 base64。
func feishuSign(secret string, ts int64) string {
	h := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(h, "%d\n%s", ts, secret)
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

// postCustomWebhook 向自定义 Webhook 推送 JSON：{"text": 告警正文}。
func postCustomWebhook(url_ string) func(string) bool {
	return func(content string) bool {
		body, _ := json.Marshal(map[string]string{"text": content})
		return postJSON(url_, body)
	}
}

// sendEmail 通过 SMTP 发送告警邮件。
// 传输安全模式：显式设置优先，否则按端口自动（465=隐式 TLS，其余=STARTTLS）。
// EmailSkipVerify=true 时跳过 TLS 证书校验（自签名证书场景）。
func sendEmail(st common.Settings, to []string, subject, body string) bool {
	port := st.SMTPPort
	if port == 0 {
		port = 587
	}
	addr := st.SMTPHost + ":" + strconv.Itoa(port)
	from := st.EmailFrom
	if from == "" {
		from = st.SMTPUser
	}
	host := st.SMTPHost
	msg := buildMail(from, to, subject, body)
	rcpts := []string{}
	for _, r := range to {
		if r = strings.TrimSpace(r); r != "" {
			rcpts = append(rcpts, r)
		}
	}
	if len(rcpts) == 0 {
		return false
	}

	tlsCfg := &tls.Config{ServerName: host, InsecureSkipVerify: st.EmailSkipVerify}

	// 传输模式：显式设置优先，否则按端口自动（465=隐式 TLS，其余=STARTTLS）
	mode := st.EmailTLS
	if mode != "implicit" && mode != "starttls" {
		if port == 465 {
			mode = "implicit"
		} else {
			mode = "starttls"
		}
	}

	if mode == "implicit" {
		conn, err := tls.Dial("tcp", addr, tlsCfg)
		if err != nil {
			log.Printf("[email] 连接失败: %v", err)
			return false
		}
		c, err := smtp.NewClient(conn, host)
		if err != nil {
			log.Printf("[email] 客户端创建失败: %v", err)
			return false
		}
		defer c.Close()
		if st.SMTPUser != "" {
			if ok, _ := c.Extension("AUTH"); ok {
				_ = c.Auth(smtp.PlainAuth("", st.SMTPUser, st.SMTPPass, host))
			}
		}
		return smtpSend(c, from, rcpts, msg)
	}

	// STARTTLS（服务器支持则升级加密；不支持则按明文继续，兼容本地/内网 SMTP 中继）
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		log.Printf("[email] 连接失败: %v", err)
		return false
	}
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		log.Printf("[email] 客户端创建失败: %v", err)
		conn.Close()
		return false
	}
	defer c.Close()
	if ok, _ := c.Extension("STARTTLS"); ok {
		if err := c.StartTLS(tlsCfg); err != nil {
			log.Printf("[email] STARTTLS 失败: %v", err)
			return false
		}
	}
	if st.SMTPUser != "" {
		if ok, _ := c.Extension("AUTH"); ok {
			_ = c.Auth(smtp.PlainAuth("", st.SMTPUser, st.SMTPPass, host))
		}
	}
	return smtpSend(c, from, rcpts, msg)
}

// smtpSend 在已建立（可选已加密）的连接上完成 MAIL / RCPT / DATA / QUIT。
func smtpSend(c *smtp.Client, from string, rcpts []string, msg []byte) bool {
	if err := c.Mail(from); err != nil {
		log.Printf("[email] MAIL 失败: %v", err)
		return false
	}
	for _, rcpt := range rcpts {
		if err := c.Rcpt(rcpt); err != nil {
			log.Printf("[email] RCPT %s 失败: %v", rcpt, err)
		}
	}
	w, err := c.Data()
	if err != nil {
		return false
	}
	if _, err := w.Write(msg); err != nil {
		return false
	}
	if err := w.Close(); err != nil {
		return false
	}
	return c.Quit() == nil
}

// buildMail 构造 UTF-8 邮件报文。
func buildMail(from string, to []string, subject, body string) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "From: %s\r\n", from)
	fmt.Fprintf(&b, "To: %s\r\n", strings.Join(to, ", "))
	fmt.Fprintf(&b, "Subject: =?UTF-8?B?%s?=\r\n", base64.StdEncoding.EncodeToString([]byte(subject)))
	fmt.Fprintf(&b, "MIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n")
	b.WriteString(strings.ReplaceAll(body, "\n", "\r\n"))
	return b.Bytes()
}

// postJSON 通用 JSON POST。
func postJSON(url_ string, body []byte) bool {
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Post(url_, "application/json", bytes.NewReader(body))
	if err != nil {
		// 出站 webhook 的 err 会拼进完整 URL（含 key 密钥），且失败高频重复。
		// 只写进程日志留档，不进入「系统日志」页面：既避免刷屏，也不泄露 webhook key。
		logfQuiet("[webhook] 发送失败: %v", err)
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		logfQuiet("[webhook] 响应状态: %d", resp.StatusCode)
	}
	return resp.StatusCode == http.StatusOK
}

func truncateUTF8(s string, n int) string {
	for n < len(s) && (s[n]&0xC0) == 0x80 {
		n--
	}
	return s[:n]
}
