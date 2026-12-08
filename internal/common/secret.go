package common

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// 敏感字符串统一以 ENC[base64(nonce|密文)] 形式落盘，格式与旧版主控密码密文保持一致。
const (
	encPrefix = "ENC["
	encSuffix = "]"
	// ProofMaxSkew 挑战应答凭证允许的时间偏差。
	ProofMaxSkew = 5 * time.Minute
	// TicketTTL 安装/下载短期凭证有效期。
	TicketTTL = 7 * 24 * time.Hour
	// ticketSigLen 短期凭证签名长度（十六进制字符，16 = 64 bit），兼顾安全与链接长度。
	ticketSigLen = 16
)

// secretKey 敏感信息加密主密钥。派生盐为历史固定值，修改会导致已有配置无法解密，请勿改动。
var secretKey = sha256.Sum256([]byte("dialtest|config|v1|9f2c7a41b8de6053e17ac4d0"))

// IsCipher 判断字符串是否为 ENC[...] 密文。
func IsCipher(s string) bool {
	return strings.HasPrefix(s, encPrefix) && strings.HasSuffix(s, encSuffix)
}

func secretAEAD() (cipher.AEAD, error) {
	blk, err := aes.NewCipher(secretKey[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(blk)
}

// EncryptSecret 明文 -> ENC[base64(nonce|密文)]。加密不可用时退回明文，避免功能中断。
func EncryptSecret(plain string) string {
	aead, err := secretAEAD()
	if err != nil {
		return plain
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return plain
	}
	out := aead.Seal(nonce, nonce, []byte(plain), nil)
	return encPrefix + base64.StdEncoding.EncodeToString(out) + encSuffix
}

// DecryptSecret ENC[...] -> 明文；非密文或解密失败返回 false。
func DecryptSecret(s string) (string, bool) {
	if !IsCipher(s) {
		return "", false
	}
	body := strings.TrimSuffix(strings.TrimPrefix(s, encPrefix), encSuffix)
	raw, err := base64.StdEncoding.DecodeString(body)
	if err != nil {
		return "", false
	}
	aead, err := secretAEAD()
	if err != nil || len(raw) < aead.NonceSize() {
		return "", false
	}
	nonce, ct := raw[:aead.NonceSize()], raw[aead.NonceSize():]
	plain, err := aead.Open(nil, nonce, ct, nil)
	if err != nil {
		return "", false
	}
	return string(plain), true
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%016x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func hmacHex(key, msg string) string {
	m := hmac.New(sha256.New, []byte(key))
	_, _ = m.Write([]byte(msg))
	return hex.EncodeToString(m.Sum(nil))
}

// MakeTicket 以接入令牌为密钥签发短期凭证，用于安装脚本与二进制下载链接。
// 凭证本身泄露不能直接还原令牌，且过期后失效。
func MakeTicket(token, purpose string, ttl time.Duration) string {
	exp := time.Now().Add(ttl).Unix()
	nonce := randomHex(4) // 32 bit 随机串：短期凭证无需更长，显著缩短安装命令
	sig := hmacHex(token, fmt.Sprintf("ticket|%s|%d|%s", purpose, exp, nonce))
	return fmt.Sprintf("%d.%s.%s", exp, nonce, sig[:ticketSigLen])
}

// VerifyTicket 校验短期凭证。兼容旧版「16 位随机串 + 64 位签名」的长凭证。
func VerifyTicket(token, purpose, ticket string) bool {
	parts := strings.Split(ticket, ".")
	if len(parts) != 3 || parts[1] == "" {
		return false
	}
	if len(parts[2]) != ticketSigLen && len(parts[2]) != 64 {
		return false
	}
	var exp int64
	if _, err := fmt.Sscanf(parts[0], "%d", &exp); err != nil {
		return false
	}
	if exp < time.Now().Unix() || exp > time.Now().Add(TicketTTL).Unix()+int64(ProofMaxSkew/time.Second) {
		return false
	}
	want := hmacHex(token, fmt.Sprintf("ticket|%s|%s|%s", purpose, parts[0], parts[1]))
	return subtle.ConstantTimeCompare([]byte(want[:len(parts[2])]), []byte(parts[2])) == 1
}

// SignPoll 给心跳请求生成一次性 HMAC 凭证，令牌不进入网络。
// 凭证绑定 agentID、时间、随机串和请求正文（凭证字段除外），防止抓包重放与篡改。
func SignPoll(req *PollReq, token string) error {
	return SignPollAt(req, token, time.Now())
}

// SignPollAt 与 SignPoll 相同，但允许调用方传入已按主控时间校准过的时刻。
// 节点重启后本机 RTC 可能有较大偏差，Agent 先用 /api/v1/time 取得偏移，
// 再用这里的时间生成 ProofTS，避免 5 分钟偏差窗口拒绝全部心跳导致永远离线。
func SignPollAt(req *PollReq, token string, at time.Time) error {
	body, err := pollBodyWithoutProof(req)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(body)
	ts := at.Unix()
	nonce := randomHex(12)
	req.ProofTS = ts
	req.ProofNonce = nonce
	req.Proof = hmacHex(token, fmt.Sprintf("poll|%s|%d|%s|%x", req.AgentID, ts, nonce, sum))
	return nil
}

// VerifyPoll 校验心跳凭证。兼容旧版明文令牌请求。
func VerifyPoll(req *PollReq, token string) bool {
	if req.Proof == "" || req.ProofTS == 0 || req.ProofNonce == "" {
		return false
	}
	if diff := time.Now().Unix() - req.ProofTS; diff > int64(ProofMaxSkew/time.Second) || diff < -int64(ProofMaxSkew/time.Second) {
		return false
	}
	body, err := pollBodyWithoutProof(req)
	if err != nil {
		return false
	}
	sum := sha256.Sum256(body)
	want := hmacHex(token, fmt.Sprintf("poll|%s|%d|%s|%x", req.AgentID, req.ProofTS, req.ProofNonce, sum))
	return subtle.ConstantTimeCompare([]byte(want), []byte(req.Proof)) == 1
}

func pollBodyWithoutProof(req *PollReq) ([]byte, error) {
	cp := *req
	cp.Token = ""
	cp.Proof = ""
	cp.ProofTS = 0
	cp.ProofNonce = ""
	return json.Marshal(&cp)
}
