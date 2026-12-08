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

// TestWSConnectReportsConnectedOnHandshake 回归：wsConnect 必须区分"握手成功但随后断开"
// （connected=true）与"握手失败"（connected=false）。wsLoop 依赖该语义重置退避——
// 旧实现把正常断开也当连接失败，退避永久停在 5 分钟，WS 通道迟迟不恢复。
func TestWSConnectReportsConnectedOnHandshake(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		_, raw, err := c.ReadMessage()
		if err != nil {
			return
		}
		var m wsMsg
		_ = json.Unmarshal(raw, &m)
		// 回 hello_resp 完成握手
		if c.WriteMessage(websocket.TextMessage, mustWSMsg("hello_resp", nil)) != nil {
			return
		}
		// 等第一个 poll，回执后主动关闭——模拟"连上后网络断开"
		_, _, err = c.ReadMessage()
		if err != nil {
			return
		}
		pr, _ := json.Marshal(common.PollResp{ServerTS: time.Now().UnixMilli()})
		_ = c.WriteMessage(websocket.TextMessage, mustWSMsg("poll_resp", pr))
	}))
	defer ts.Close()

	a := &Agent{
		cfg:      Config{PollSec: 1, MasterURL: ts.URL, Token: "tk", Name: "n"},
		ws:       &wsState{enabled: true},
		id:       "ag_reconnect_test",
		stopCh:   make(chan struct{}),
		resultCh: make(chan common.ProbeResult, 4),
		mtrCh:    make(chan common.MTRResult, 4),
		cmdCh:    make(chan common.Command, 4),
		workers:  map[string]*worker{},
		pubNext:  time.Now().Add(time.Hour),
		pubNext6: time.Now().Add(time.Hour),
	}
	connected, err := a.wsConnect()
	if !connected {
		t.Fatalf("握手成功后断开应返回 connected=true（用于退避重置），实际 connected=%v err=%v", connected, err)
	}
}

// TestWSConnectReportsNotConnectedOnAuthFailure 回归：握手被拒（hello error）必须返回
// connected=false，避免 wsLoop 误重置退避而在鉴权故障时疯狂重连。
func TestWSConnectReportsNotConnectedOnAuthFailure(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		_, _, _ = c.ReadMessage()
		_ = c.WriteMessage(websocket.TextMessage, mustWSMsg("error", nil))
	}))
	defer ts.Close()

	a := &Agent{
		cfg:      Config{PollSec: 1, MasterURL: ts.URL, Token: "tk", Name: "n"},
		ws:       &wsState{enabled: true},
		id:       "ag_reconnect_auth_test",
		stopCh:   make(chan struct{}),
		resultCh: make(chan common.ProbeResult, 4),
		mtrCh:    make(chan common.MTRResult, 4),
		cmdCh:    make(chan common.Command, 4),
		workers:  map[string]*worker{},
		pubNext:  time.Now().Add(time.Hour),
		pubNext6: time.Now().Add(time.Hour),
	}
	connected, err := a.wsConnect()
	if connected {
		t.Fatal("握手被拒必须返回 connected=false")
	}
	if err == nil {
		t.Fatal("握手被拒必须返回 error")
	}
}
