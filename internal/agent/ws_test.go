package agent

import (
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"x-watch/internal/common"
)

// TestWSCommandDedup 验证指令去重：WS 实时推送与心跳回执携带同一 ID 时只执行一次。
func TestWSCommandDedup(t *testing.T) {
	a := &Agent{cmdCh: make(chan common.Command, 8)}
	cmd := common.Command{ID: "cmd_dup_1", Type: "run_mtr", Target: "1.1.1.1"}

	a.dispatchCommand(cmd)
	a.dispatchCommand(cmd)
	a.dispatchCommand(common.Command{ID: "cmd_new_2", Type: "upgrade"})

	if len(a.cmdCh) != 2 {
		t.Fatalf("期望 2 条指令（去重后），实际 %d", len(a.cmdCh))
	}
	first := <-a.cmdCh
	second := <-a.cmdCh
	if first.ID != "cmd_dup_1" || second.ID != "cmd_new_2" {
		t.Errorf("指令顺序/内容不符: %s, %s", first.ID, second.ID)
	}
}

// TestWSConnectedFalse 未启用 WS 时 wsConnected 必须为 false（HTTP 兜底接管）。
func TestWSConnectedFalse(t *testing.T) {
	a := &Agent{}
	if a.wsConnected() {
		t.Errorf("未启用 WS 时 wsConnected 应为 false")
	}
	a.ws = &wsState{enabled: true}
	if a.wsConnected() {
		t.Errorf("WS 未连接时 wsConnected 应为 false")
	}
}

// TestBuildHelloCarriesNoResults 验证握手报文不携带探测结果（避免 hello 阶段丢数据）。
func TestBuildHelloCarriesNoResults(t *testing.T) {
	a := &Agent{
		cfg:            Config{Name: "test", Token: "tok", MasterURL: "http://127.0.0.1:1"},
		pendingResults: []common.ProbeResult{{TaskID: "t1"}},
	}
	a.id = "ag_test"
	req := a.buildHello()
	if len(req.Results) != 0 {
		t.Errorf("hello 不应携带探测结果，实际 %d 条", len(req.Results))
	}
	if req.Proof == "" {
		t.Errorf("hello 缺少一次性 HMAC 凭证")
	}
	if len(a.pendingResults) != 1 {
		t.Errorf("buildHello 不应消耗 pending 结果")
	}
}

// TestBuildReqWSSignature 回归「升级后节点全离线」：HMAC 凭证绑定整个报文体，
// transport 必须在 SignPoll 之前确定。若签名后再改写 transport，主控 VerifyPoll
// 重算哈希不匹配返回 401，WS 心跳被全量拒绝，节点状态不再更新、40 秒后被判离线。
func TestBuildReqWSSignature(t *testing.T) {
	const token = "ws-sig-token"
	a := &Agent{
		cfg:      Config{Name: "test", Token: token},
		resultCh: make(chan common.ProbeResult, 1),
		mtrCh:    make(chan common.MTRResult, 1),
		pubNext:  time.Now().Add(time.Hour), // 避免触发异步公网出口检测
		pubNext6: time.Now().Add(time.Hour),
	}
	a.id = "ag_sig_test"
	for _, tp := range []string{"http", "ws"} {
		req := a.buildReq(tp)
		if req.Transport != tp {
			t.Fatalf("buildReq(%q).Transport=%q", tp, req.Transport)
		}
		if !common.VerifyPoll(&req, token) {
			t.Fatalf("buildReq(%q) 凭证校验失败：签名后篡改字段会导致 WS 心跳全 401", tp)
		}
		// 对照：签名后修改 transport 必须使凭证失效，证明签名确实绑定该字段。
		tampered := req
		if tp == "ws" {
			tampered.Transport = "http"
		} else {
			tampered.Transport = "ws"
		}
		if common.VerifyPoll(&tampered, token) {
			t.Fatalf("签名未绑定 transport，凭证校验形同虚设")
		}
	}
}

// TestWSDropRestoresHTTP 回归：WS 断开后必须立刻让 wsConnected() 变 false，
// 否则 HTTP 兜底不接管，节点心跳中断被判离线。
func TestWSDropRestoresHTTP(t *testing.T) {
	a := &Agent{}
	a.ws = &wsState{enabled: true}
	a.ws.conn = &websocket.Conn{} // 占位，仅用于非空判断
	a.ws.queue = make(chan []byte, 1)
	a.ws.done = make(chan struct{})
	orig, done := a.ws.conn, a.ws.done
	if !a.wsConnected() {
		t.Fatal("前置条件：应视为已连接")
	}
	a.wsDrop(orig)
	if a.wsConnected() {
		t.Fatal("wsDrop 后 wsConnected 应立刻为 false（HTTP 主循环接管）")
	}
	select {
	case <-done:
	default:
		t.Fatal("wsDrop 应关闭 done 以通知心跳/写协程退出")
	}
	// 幂等：同一连接重复调用不得 panic（重复 close channel）。
	a.wsDrop(orig)
}
