package master

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"x-watch/internal/common"
)

// TestWSHandshakeAndHeartbeat 端到端验证：WS 握手鉴权 → 心跳帧 → 节点注册与数据入库。
func TestWSHandshakeAndHeartbeat(t *testing.T) {
	srv, _ := newBatchPatchServer(t)
	token := srv.store.Data.Settings.Token
	if token == "" {
		token = "ws-test-token"
		srv.store.Data.Settings.Token = token
	}
	ts := httptest.NewServer(http.HandlerFunc(srv.handleAgentWS))
	defer ts.Close()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http")
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("WS 拨号失败: %v", err)
	}
	defer conn.Close()

	// hello：一次性 HMAC 凭证
	agentID := "ag_ws_test_00000001"
	helloReq := common.PollReq{AgentID: agentID, Name: "ws节点", Version: common.Version, ClientTS: time.Now().UnixMilli()}
	if err := common.SignPoll(&helloReq, token); err != nil {
		t.Fatal(err)
	}
	hb, _ := json.Marshal(helloReq)
	if err := conn.WriteJSON(WSMsg{Type: "hello", Data: hb}); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, raw, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("读取 hello 回执失败: %v", err)
	}
	var ack WSMsg
	_ = json.Unmarshal(raw, &ack)
	if ack.Type == "error" {
		t.Fatalf("hello 被拒绝: %s", ack.Msg)
	}

	// poll：带一个探测结果
	now := time.Now()
	pollReq := common.PollReq{
		AgentID:   agentID,
		Name:      "ws节点",
		Version:   common.Version,
		Transport: "ws", // 真实新版 Agent 心跳必带此字段，测试需覆盖
		ClientTS:  now.UnixMilli(),
		Results: []common.ProbeResult{{
			TaskID: "task1", AgentID: agentID, OK: true, AvgMs: 12.5, TS: now,
		}},
	}
	if err := common.SignPoll(&pollReq, token); err != nil {
		t.Fatal(err)
	}
	pb, _ := json.Marshal(pollReq)
	if err := conn.WriteJSON(WSMsg{Type: "poll", Data: pb}); err != nil {
		t.Fatal(err)
	}
	_, raw, err = conn.ReadMessage()
	if err != nil {
		t.Fatalf("读取 poll 回执失败: %v", err)
	}
	var respMsg WSMsg
	if err := json.Unmarshal(raw, &respMsg); err != nil {
		t.Fatalf("解析回执失败: %v", err)
	}
	if respMsg.Type != "poll_resp" {
		t.Fatalf("期望 poll_resp，实际 %s (%s)", respMsg.Type, respMsg.Msg)
	}
	var resp common.PollResp
	if err := json.Unmarshal(respMsg.Data, &resp); err != nil {
		t.Fatalf("解析 PollResp 失败: %v", err)
	}
	if resp.ServerTS == 0 {
		t.Errorf("回执缺少 ServerTS")
	}

	srv.store.Lock()
	a := srv.store.Data.Agents[agentID]
	srv.store.Unlock()
	if a == nil || !a.Online {
		t.Errorf("节点未注册或未置在线")
	}
}

// TestWSPushCommand 验证指令实时推送：指令入队时通过 WS 连接立即送达。
func TestWSPushCommand(t *testing.T) {
	srv, _ := newBatchPatchServer(t)
	token := srv.store.Data.Settings.Token
	if token == "" {
		token = "ws-test-token"
		srv.store.Data.Settings.Token = token
	}
	ts := httptest.NewServer(http.HandlerFunc(srv.handleAgentWS))
	defer ts.Close()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http")
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	agentID := "ag_ws_test_00000002"
	helloReq := common.PollReq{AgentID: agentID, ClientTS: time.Now().UnixMilli()}
	_ = common.SignPoll(&helloReq, token)
	hb, _ := json.Marshal(helloReq)
	_ = conn.WriteJSON(WSMsg{Type: "hello", Data: hb})
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, _, _ = conn.ReadMessage()

	// 确认 wsHub 已登记该节点
	if srv.ws.get(agentID) == nil {
		t.Fatalf("wsHub 未登记节点 %s", agentID)
	}

	cmd := common.Command{ID: "cmd_ws_1", Type: "run_mtr", Target: "1.2.3.4"}
	srv.pushCommandWS(agentID, cmd)

	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, raw, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("未收到实时指令: %v", err)
	}
	var msg WSMsg
	_ = json.Unmarshal(raw, &msg)
	if msg.Type != "push_cmd" {
		t.Fatalf("期望 push_cmd，实际 %s", msg.Type)
	}
	var got common.Command
	_ = json.Unmarshal(msg.Data, &got)
	if got.ID != cmd.ID || got.Type != cmd.Type {
		t.Errorf("指令内容不符: got=%+v", got)
	}
}

// TestWSRoutesPublic 验证 WS 路由在免登录白名单中（握手不带 Web 会话）。
func TestWSRoutesPublic(t *testing.T) {
	srv, _ := newBatchPatchServer(t)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 不带任何会话 Cookie 直接拨号，应能完成 Upgrade（后续 hello 鉴权由业务层负责）
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http")
	conn, resp, err := websocket.DefaultDialer.Dial(wsURL+"/api/v1/agent/ws", nil)
	if err != nil {
		t.Fatalf("WS 路由被网关拦截（应公开）: %v (status=%v)", err, resp)
	}
	conn.Close()
}

// TestApplyPollRejectsTamperedTransport 锁定故障因果链：签名后篡改报文字段
// （如 transport）会被主控 applyPoll 以 401 拒绝。合法带 transport 的心跳必须放行。
func TestApplyPollRejectsTamperedTransport(t *testing.T) {
	srv, _ := newBatchPatchServer(t)
	token := srv.store.Data.Settings.Token
	if token == "" {
		token = "tamper-token"
		srv.store.Data.Settings.Token = token
	}
	base := common.PollReq{
		AgentID: "ag_tamper_00000001", Name: "n", Version: common.Version,
		Transport: "ws", ClientTS: time.Now().UnixMilli(),
	}
	good := base
	if err := common.SignPoll(&good, token); err != nil {
		t.Fatal(err)
	}
	bad := base
	if err := common.SignPoll(&bad, token); err != nil {
		t.Fatal(err)
	}
	bad.Transport = "http" // 签名后篡改：模拟旧版实现里 WS 循环改写 transport

	if out := srv.applyPoll(&good, "127.0.0.1:1", time.Now()); out.Code != 0 {
		t.Fatalf("合法 WS 心跳被拒: code=%d err=%s", out.Code, out.Err)
	}
	if out := srv.applyPoll(&bad, "127.0.0.1:1", time.Now()); out.Code != 401 {
		t.Fatalf("签名后篡改的心跳应被 401 拒绝，实际 code=%d", out.Code)
	}
}
