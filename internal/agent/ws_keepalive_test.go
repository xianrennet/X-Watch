package agent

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

// TestWSConnectionStaysAliveBeyondHelloDeadline 回归：hello 阶段为握手设置的 10 秒读超时，
// 在握手完成后必须清除/重置。若读协程继承了 hello 的绝对 deadline，连接建立约 10 秒后
// ReadMessage 必然超时，Agent 主动关 TCP，主控看到 1006，节点退回 HTTP，30 秒后重连——
// 表现为「节点都在线但 WS/HTTP 不停切换」。
func TestWSConnectionStaysAliveBeyondHelloDeadline(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		// hello
		_, raw, err := c.ReadMessage()
		if err != nil {
			return
		}
		var m wsMsg
		if json.Unmarshal(raw, &m) != nil || m.Type != "hello" {
			return
		}
		hb, _ := json.Marshal(wsMsg{Type: "hello_resp"})
		if c.WriteMessage(websocket.TextMessage, hb) != nil {
			return
		}
		// 心跳回执：每个 poll 都回 poll_resp
		for {
			_, raw, err := c.ReadMessage()
			if err != nil {
				return
			}
			var m2 wsMsg
			if json.Unmarshal(raw, &m2) != nil || m2.Type != "poll" {
				continue
			}
			pr, _ := json.Marshal(common.PollResp{ServerTS: time.Now().UnixMilli()})
			b, _ := json.Marshal(wsMsg{Type: "poll_resp", Data: pr})
			if c.WriteMessage(websocket.TextMessage, b) != nil {
				return
			}
		}
	}))
	defer ts.Close()

	a := &Agent{
		cfg:      Config{PollSec: 1, MasterURL: ts.URL, Token: "keepalive-token", Name: "n"},
		ws:       &wsState{enabled: true},
		id:       "ag_keepalive_test",
		stopCh:   make(chan struct{}),
		resultCh: make(chan common.ProbeResult, 4),
		mtrCh:    make(chan common.MTRResult, 4),
		cmdCh:    make(chan common.Command, 4),
		workers:  map[string]*worker{},
		pubNext:  time.Now().Add(time.Hour),
		pubNext6: time.Now().Add(time.Hour),
	}

	done := make(chan error, 1)
	go func() {
		_, err := a.wsConnect()
		done <- err
	}()

	select {
	case err := <-done:
		t.Fatalf("WS 连接在 hello 超时窗口内提前断开（%v）；读协程继承了 hello 的 10 秒 deadline，会导致 WS/HTTP 不停切换", err)
	case <-time.After(14 * time.Second):
		// 超过 hello 的 10 秒 deadline 仍存活：修复有效
	}
	close(a.stopCh)
	_ = strings.TrimSpace
}
