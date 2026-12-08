package agent

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"x-watch/internal/common"
)

func newPingTestAgent(tsURL string) *Agent {
	return &Agent{
		cfg:      Config{PollSec: 1, MasterURL: tsURL, Token: "ping-token", Name: "n"},
		ws:       &wsState{enabled: true},
		id:       "ag_ping_test",
		stopCh:   make(chan struct{}),
		resultCh: make(chan common.ProbeResult, 4),
		mtrCh:    make(chan common.MTRResult, 4),
		cmdCh:    make(chan common.Command, 4),
		workers:  map[string]*worker{},
		pubNext:  time.Now().Add(time.Hour),
		pubNext6: time.Now().Add(time.Hour),
	}
}

// TestAgentSendsPingKeepalive 回归：Agent 必须主动发送协议层 Ping，
// 否则经过反代/NAT 的空闲连接会被静默丢弃，读到 1006 unexpected EOF。
func TestAgentSendsPingKeepalive(t *testing.T) {
	old := wsPingInterval
	wsPingInterval = 60 * time.Millisecond
	defer func() { wsPingInterval = old }()

	pings := make(chan struct{}, 8)
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		// 覆盖默认 PingHandler 计数，并手动回 Pong（否则主控侧读超时）
		c.SetPingHandler(func(data string) error {
			select {
			case pings <- struct{}{}:
			default:
			}
			return c.WriteControl(websocket.PongMessage, []byte(data), time.Now().Add(time.Second))
		})
		_, _, err = c.ReadMessage() // hello
		if err != nil {
			return
		}
		if c.WriteMessage(websocket.TextMessage, mustWSMsg("hello_resp", nil)) != nil {
			return
		}
		for {
			_, raw, err := c.ReadMessage()
			if err != nil {
				return
			}
			var m wsMsg
			if json.Unmarshal(raw, &m) != nil || m.Type != "poll" {
				continue
			}
			pr, _ := json.Marshal(common.PollResp{ServerTS: time.Now().UnixMilli()})
			if c.WriteMessage(websocket.TextMessage, mustWSMsg("poll_resp", pr)) != nil {
				return
			}
		}
	}))
	defer ts.Close()

	a := newPingTestAgent(ts.URL)
	done := make(chan error, 1)
	go func() {
		_, err := a.wsConnect()
		done <- err
	}()
	defer func() {
		close(a.stopCh)
		<-done
	}()

	select {
	case <-pings:
		// Agent 已发送 Ping
	case <-time.After(3 * time.Second):
		t.Fatal("Agent 未发送 WebSocket Ping，空闲连接会被反代/NAT 静默断开导致 1006")
	}
}

// TestAgentRepliesPongToMasterPing 回归：主控发 Ping 时 Agent 必须自动回 Pong，
// 否则主控的 PongHandler 无法续期读超时，60 秒后主控主动断链，节点读到 1006。
func TestAgentRepliesPongToMasterPing(t *testing.T) {
	pongs := make(chan struct{}, 8)
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		c.SetPongHandler(func(string) error {
			select {
			case pongs <- struct{}{}:
			default:
			}
			return nil
		})
		_, _, err = c.ReadMessage() // hello
		if err != nil {
			return
		}
		if c.WriteMessage(websocket.TextMessage, mustWSMsg("hello_resp", nil)) != nil {
			return
		}
		// 立即向 Agent 发 Ping
		if err := c.WriteControl(websocket.PingMessage, nil, time.Now().Add(time.Second)); err != nil {
			return
		}
		for {
			_, raw, err := c.ReadMessage()
			if err != nil {
				return
			}
			var m wsMsg
			if json.Unmarshal(raw, &m) != nil || m.Type != "poll" {
				continue
			}
			pr, _ := json.Marshal(common.PollResp{ServerTS: time.Now().UnixMilli()})
			if c.WriteMessage(websocket.TextMessage, mustWSMsg("poll_resp", pr)) != nil {
				return
			}
		}
	}))
	defer ts.Close()

	a := newPingTestAgent(ts.URL)
	done := make(chan error, 1)
	go func() {
		_, err := a.wsConnect()
		done <- err
	}()
	defer func() {
		close(a.stopCh)
		<-done
	}()

	select {
	case <-pongs:
		// Agent 自动回了 Pong
	case <-time.After(3 * time.Second):
		t.Fatal("Agent 未回应主控 Ping 的 Pong，主控读超时后会断链导致 1006")
	}
}
