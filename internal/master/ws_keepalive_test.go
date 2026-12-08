package master

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"x-watch/internal/common"
)

// newKeepaliveWSConn 建立一条已完成 hello 鉴权的 WS 连接，返回连接与清理函数。
func newKeepaliveWSConn(t *testing.T, srv *Server, id string) (*websocket.Conn, func()) {
	t.Helper()
	token := srv.store.Data.Settings.Token
	if token == "" {
		token = "keepalive-token"
		srv.store.Data.Settings.Token = token
	}
	ts := httptest.NewServer(http.HandlerFunc(srv.handleAgentWS))
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http")
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		ts.Close()
		t.Fatalf("WS 拨号失败: %v", err)
	}
	cleanup := func() {
		_ = conn.Close()
		ts.Close()
	}

	hello := common.PollReq{AgentID: id, ClientTS: time.Now().UnixMilli()}
	if err := common.SignPoll(&hello, token); err != nil {
		cleanup()
		t.Fatal(err)
	}
	hb, _ := json.Marshal(hello)
	if err := conn.WriteJSON(WSMsg{Type: "hello", Data: hb}); err != nil {
		cleanup()
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, raw, err := conn.ReadMessage()
	if err != nil {
		cleanup()
		t.Fatalf("读取 hello 回执失败: %v", err)
	}
	var ack WSMsg
	_ = json.Unmarshal(raw, &ack)
	if ack.Type == "error" {
		cleanup()
		t.Fatalf("hello 被拒: %s", ack.Msg)
	}
	_ = conn.SetReadDeadline(time.Time{})
	return conn, cleanup
}

// TestWSPingKeepalive 回归：主控必须定期发送协议层 Ping。
// 缺失 Ping 时，经过 Nginx / NAT 的空闲连接会被静默丢弃，节点读到
// 1006 (abnormal closure): unexpected EOF 并频繁退回 HTTP 重连。
func TestWSPingKeepalive(t *testing.T) {
	srv, _ := newBatchPatchServer(t)
	old := wsPingInterval
	wsPingInterval = 60 * time.Millisecond
	defer func() { wsPingInterval = old }()

	conn, cleanup := newKeepaliveWSConn(t, srv, "ag_ping_keepalive")
	defer cleanup()
	defer func() {
		if c := srv.ws.get("ag_ping_keepalive"); c != nil {
			c.close()
		}
	}()

	// gorilla 默认 PingHandler 自动回 Pong；这里覆盖为计数版并保持回 Pong，
	// 否则主控读超时会因收不到 Pong 而误断链。
	pings := make(chan struct{}, 8)
	conn.SetPingHandler(func(data string) error {
		select {
		case pings <- struct{}{}:
		default:
		}
		return conn.WriteControl(websocket.PongMessage, []byte(data), time.Now().Add(time.Second))
	})
	// gorilla 只在 ReadMessage 内部处理控制帧，必须持续读取才能触发 PingHandler。
	go func() {
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}()

	select {
	case <-pings:
		// 收到主控 Ping：协议层保活生效
	case <-time.After(2 * time.Second):
		t.Fatal("主控未发送 WebSocket Ping，空闲连接会被反代/NAT 静默断开导致 1006")
	}
}

// TestWSCloseSendsCloseFrame 回归：关闭连接必须先发 Close 控制帧，
// 让对端读到正常关闭码（1000）而不是 1006 unexpected EOF。
func TestWSCloseSendsCloseFrame(t *testing.T) {
	srv, _ := newBatchPatchServer(t)
	conn, cleanup := newKeepaliveWSConn(t, srv, "ag_close_frame")
	defer cleanup()

	c := srv.ws.get("ag_close_frame")
	if c == nil {
		t.Fatal("wsHub 未登记连接")
	}
	c.close()

	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, _, err := conn.ReadMessage()
	if err == nil {
		t.Fatal("期望收到 Close 控制帧")
	}
	var ce *websocket.CloseError
	if !errors.As(err, &ce) {
		t.Fatalf("期望 CloseError，实际 %T: %v", err, err)
	}
	if ce.Code == websocket.CloseAbnormalClosure {
		t.Fatalf("对端读到 1006 异常关闭，说明未发送 Close 控制帧: %v", err)
	}
	if ce.Code != websocket.CloseNormalClosure {
		t.Fatalf("期望正常关闭码 1000，实际 %d", ce.Code)
	}
}

// TestWSErrorCarriesBusinessCode 回归：applyPoll 的业务码必须通过 error 帧透传。
// 410（已卸载）若只带文本不带码，Agent 会当作普通错误每 30 秒重连一次，
// 持续制造 1006 且节点永远不自清理。
func TestWSErrorCarriesBusinessCode(t *testing.T) {
	srv, _ := newBatchPatchServer(t)
	token := srv.store.Data.Settings.Token
	if token == "" {
		token = "code-token"
		srv.store.Data.Settings.Token = token
	}
	const id = "ag_removed_ws"
	srv.store.Lock()
	if srv.store.Data.Removed == nil {
		srv.store.Data.Removed = map[string]int64{}
	}
	srv.store.Data.Removed[id] = time.Now().Unix()
	srv.store.Unlock()

	conn, cleanup := newKeepaliveWSConn(t, srv, id)
	defer cleanup()

	poll := common.PollReq{AgentID: id, Fresh: false, Transport: "ws", ClientTS: time.Now().UnixMilli()}
	if err := common.SignPoll(&poll, token); err != nil {
		t.Fatal(err)
	}
	pb, _ := json.Marshal(poll)
	if err := conn.WriteJSON(WSMsg{Type: "poll", Data: pb}); err != nil {
		t.Fatal(err)
	}

	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, raw, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("读取 error 帧失败: %v", err)
	}
	var m WSMsg
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if m.Type != "error" {
		t.Fatalf("期望 error 帧，实际 %s", m.Type)
	}
	if m.Code != 410 {
		t.Fatalf("error 帧必须携带 410 业务码供 Agent 自卸载，实际 code=%d msg=%s", m.Code, m.Msg)
	}
}

// TestWSShutdownBroadcastsGoingAway 回归：主控退出必须广播 Close(1001)，
// 否则所有节点同时读到 1006 并一起重连，日志瞬间刷屏。
func TestWSShutdownBroadcastsGoingAway(t *testing.T) {
	srv, _ := newBatchPatchServer(t)
	conn, cleanup := newKeepaliveWSConn(t, srv, "ag_shutdown_ws")
	defer cleanup()

	if srv.ws.get("ag_shutdown_ws") == nil {
		t.Fatal("wsHub 未登记连接")
	}
	srv.ShutdownWS()

	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, _, err := conn.ReadMessage()
	var ce *websocket.CloseError
	if !errors.As(err, &ce) {
		t.Fatalf("期望 CloseError，实际 %T: %v", err, err)
	}
	if ce.Code != websocket.CloseGoingAway {
		t.Fatalf("期望主控退出码 1001 Going Away，实际 %d", ce.Code)
	}
}
