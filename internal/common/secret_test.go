package common

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestSecretRoundTrip(t *testing.T) {
	const plain = "abcdefghijklmnopqrstuvwxyz0123456789"
	enc := EncryptSecret(plain)
	if !IsCipher(enc) {
		t.Fatalf("密文格式不符: %q", enc)
	}
	if strings.Contains(enc, plain) {
		t.Fatal("密文中出现明文令牌")
	}
	got, ok := DecryptSecret(enc)
	if !ok || got != plain {
		t.Fatalf("解密失败: got=%q ok=%v", got, ok)
	}
	if _, ok := DecryptSecret(plain); ok {
		t.Fatal("明文不应被当作密文")
	}
}

func TestTicketVerify(t *testing.T) {
	const token = "ticket-test-token-0123456789"
	ticket := MakeTicket(token, "agent", time.Hour)
	if !VerifyTicket(token, "agent", ticket) {
		t.Fatal("有效凭证校验失败")
	}
	if VerifyTicket(token, "other", ticket) {
		t.Fatal("用途不符的凭证不应通过")
	}
	if VerifyTicket("wrong-token", "agent", ticket) {
		t.Fatal("错误令牌签发的凭证不应通过")
	}
	if VerifyTicket(token, "agent", ticket+"x") {
		t.Fatal("篡改后的凭证不应通过")
	}
	expired := MakeTicket(token, "agent", -time.Hour)
	if VerifyTicket(token, "agent", expired) {
		t.Fatal("过期凭证不应通过")
	}
}

func TestShortTicketAndLegacy(t *testing.T) {
	const token = "ticket-length-test-token"
	ticket := MakeTicket(token, "agent", time.Hour)
	if len(ticket) > 40 {
		t.Fatalf("短期凭证过长: %d 字符 %q", len(ticket), ticket)
	}
	if !VerifyTicket(token, "agent", ticket) {
		t.Fatal("短凭证校验失败")
	}
	// 旧版长凭证（16 位 nonce + 64 位签名）仍需可用，避免升级瞬间已复制的安装命令失效
	exp := time.Now().Add(time.Hour).Unix()
	nonce := randomHex(8)
	legacy := fmt.Sprintf("%d.%s.%s", exp, nonce, hmacHex(token, fmt.Sprintf("ticket|agent|%d|%s", exp, nonce)))
	if !VerifyTicket(token, "agent", legacy) {
		t.Fatal("旧版长凭证应继续兼容")
	}
}

func TestPollProof(t *testing.T) {
	const token = "poll-test-token-0123456789"
	req := PollReq{AgentID: "ag_test", Name: "node", Results: []ProbeResult{{AgentID: "ag_test"}}}
	if err := SignPoll(&req, token); err != nil {
		t.Fatal(err)
	}
	if req.Token != "" {
		t.Fatal("心跳请求不应携带明文令牌")
	}
	if !VerifyPoll(&req, token) {
		t.Fatal("有效凭证校验失败")
	}
	modified := req
	modified.Name = "tampered"
	if VerifyPoll(&modified, token) {
		t.Fatal("正文被篡改的凭证不应通过")
	}
	if VerifyPoll(&req, "wrong-token") {
		t.Fatal("错误令牌不应通过校验")
	}

	// SignPollAt 允许用校准后的时间签发，校验仍以主控当前时间为准。
	at := time.Now()
	req2 := PollReq{AgentID: "ag_test", ClientTS: at.UnixMilli()}
	if err := SignPollAt(&req2, token, at); err != nil {
		t.Fatal(err)
	}
	if req2.ProofTS != at.Unix() || !VerifyPoll(&req2, token) {
		t.Fatal("SignPollAt 生成的凭证应能被当前时间校验通过")
	}
}
