package agent

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"x-watch/internal/common"
)

// wsReadTimeout 是 WS 读协程的读超时。握手阶段用 10 秒短超时防止半开连接，
// 握手成功后改用本值并在每次成功读取后续期；必须大于正常心跳间隔与 Ping 间隔。
// 关键：不能让读协程继承 hello 的 10 秒绝对 deadline，否则约 10 秒后必然超时，
// Agent 主动关 TCP，主控看到 1006，节点退回 HTTP 后 30 秒重连——反复切换。
const wsReadTimeout = 75 * time.Second

// wsPingInterval 是 Agent 主动发送协议层 Ping 的间隔，与主控 pingLoop 双向保活。
// 20 秒可穿透常见 Nginx / NAT / 防火墙的 60 秒空闲断链阈值。
// 声明为变量仅便于单元测试缩短等待，生产固定 20 秒。
var wsPingInterval = 20 * time.Second

const wsControlWait = 1 * time.Second // Ping / Close 控制帧写入上限（gorilla 默认值）

// wsMsg 与主控 internal/master.WSMsg 结构一致（分属不同包，各自定义避免耦合）。
type wsMsg struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data,omitempty"`
	Msg  string          `json:"msg,omitempty"`
	Code int             `json:"code,omitempty"` // error 业务码（如 410 已卸载）
}

// wsState 管理 WebSocket 主通道，HTTP poll 作为断线兜底。
type wsState struct {
	mu         sync.Mutex
	enabled    bool // -ws 开关（默认开启）
	conn       *websocket.Conn
	queue      chan []byte // 写队列，串行化写入
	done       chan struct{}
	pendingReq common.PollReq // 最近一次通过 WS 发出的心跳，用于回执处理
	lastErr    error
}

func (a *Agent) wsEnabled() bool {
	return a.ws != nil && a.ws.enabled
}

// wsLoop 后台维持 WS 连接：连上后接管心跳；断开则回到 HTTP 兜底并退避重连。
// 退避按「连续握手失败次数」计算：只要成功连上过（哪怕随后因网络断开），就重置为
// 最短退避。旧实现只在 wsConnect 返回 nil 时重置，而正常断开都返回 error，导致
// 一次抖动后退避永久停在 5 分钟，WS 通道迟迟不恢复。
func (a *Agent) wsLoop() {
	bo := []time.Duration{30 * time.Second, time.Minute, 5 * time.Minute}
	fails := 0
	for {
		select {
		case <-a.stopCh:
			return
		default:
		}
		connected, err := a.wsConnect()
		a.ws.mu.Lock()
		a.ws.lastErr = err
		a.ws.mu.Unlock()
		if connected {
			fails = 0 // 成功建立过连接：重置连续失败计数
		} else if err != nil {
			fails++
			log.Printf("[agent] WS 连接失败，使用 HTTP 心跳兜底: %v", err)
		}
		if fails >= len(bo) {
			fails = len(bo) - 1
		}
		d := bo[fails]
		// 抖动：±20%，避免大量节点同时重连
		jitter := time.Duration(float64(d) * (0.8 + 0.4*float64(time.Now().UnixNano()%1000)/1000))
		select {
		case <-a.stopCh:
			return
		case <-time.After(jitter):
		}
	}
}

// wsConnect 建立 WS 连接、握手鉴权，并在此连接上执行心跳直到断开。
// 返回值 connected 表示是否成功完成握手并接入（用于退避重置）：只要 hello 通过、
// 连接进入心跳循环，即使随后断开也视为曾连接成功。
func (a *Agent) wsConnect() (connected bool, err error) {
	master := strings.TrimRight(a.cfg.MasterURL, "/")
	wsURL := "ws" + strings.TrimPrefix(master, "http") + "/api/v1/agent/ws"
	dialer := websocket.Dialer{HandshakeTimeout: 8 * time.Second}
	conn, resp, err := dialer.Dial(wsURL, nil)
	if err != nil {
		if resp != nil {
			return false, fmt.Errorf("ws 握手 %d: %w", resp.StatusCode, err)
		}
		return false, err
	}
	// 关闭前先发 Close 控制帧，让主控读到正常 1000 而非 1006 (unexpected EOF)；
	// 无此帧时主控日志会反复出现「节点断开: websocket: close 1006」。
	defer func() { closeWSConn(conn, websocket.CloseNormalClosure, "") }()
	// 连接生命周期结束时统一清理：让 wsConnected() 立刻变 false，HTTP 主循环
	// 立即接管心跳，并关闭 done 通知心跳/写协程退出（幂等，可被多处并发调用）。
	defer a.wsDrop(conn)

	// hello：只带身份与一次性 HMAC 凭证，令牌不上网。
	// 不能复用 buildReq（会取走 pending 结果但主控 hello 阶段不入库）。
	hello := a.buildHello()
	hb, _ := json.Marshal(hello)
	if err := conn.WriteJSON(wsMsg{Type: "hello", Data: hb}); err != nil {
		return false, err
	}
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	_, raw, err := conn.ReadMessage()
	if err != nil {
		return false, err
	}
	var ack wsMsg
	if err := json.Unmarshal(raw, &ack); err != nil {
		return false, err
	}
	if ack.Type == "error" {
		a.refreshClockOffset() // 可能是本机时钟跑偏导致 ProofTS 被拒，立即校准后走 HTTP 兜底重试
		return false, fmt.Errorf("ws 鉴权失败: %s", ack.Msg)
	}
	// 握手完成：必须清除 hello 阶段设置的 10 秒读超时。
	// gorilla/websocket 的 SetReadDeadline 是绝对时间且对后续所有 ReadMessage 生效，
	// 读协程若继承它，连接建成约 10 秒后必然超时 → wsDrop → Agent 主动关 TCP →
	// 主控看到 1006 → 回退 HTTP → 30 秒后重连 → 再 10 秒断开，形成反复切换。
	_ = conn.SetReadDeadline(time.Time{})
	_ = conn.SetWriteDeadline(time.Time{})

	a.ws.mu.Lock()
	a.ws.conn = conn
	a.ws.queue = make(chan []byte, 32)
	a.ws.done = make(chan struct{})
	queue, done := a.ws.queue, a.ws.done
	a.ws.mu.Unlock()
	connected = true // 握手成功、连接已接入；后续断开也属"曾连接成功"

	// 写协程：串行化所有推送（含主控异步下发的指令）。
	go func() {
		for {
			select {
			case <-done:
				return
			case b := <-queue:
				_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
				if err := conn.WriteMessage(websocket.TextMessage, b); err != nil {
					a.wsDrop(conn)
					return
				}
			}
		}
	}()

	// pingLoop：主动发协议层 Ping，穿透反代/NAT 空闲超时。
	// 主控回的 Pong 由下方 PongHandler 续期读超时；主控发的 Ping 由 gorilla
	// 默认 PingHandler 自动回 Pong，两端形成双向保活。
	go func() {
		t := time.NewTicker(wsPingInterval)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(wsControlWait)); err != nil {
					a.wsDrop(conn)
					return
				}
			}
		}
	}()

	// 读协程：处理 poll_resp；收到 push_cmd 立即入队执行。
	// 用独立的长读超时（非 hello 的 10 秒），每次成功读取后续期：正常心跳持续保活，
	// 对端假死（无 FIN）时也能在 wsReadTimeout 内自愈回退 HTTP，避免心跳静默丢失。
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(wsReadTimeout))
	})
	go func() {
		_ = conn.SetReadDeadline(time.Now().Add(wsReadTimeout))
		for {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				a.wsDrop(conn)
				return
			}
			_ = conn.SetReadDeadline(time.Now().Add(wsReadTimeout))
			var msg wsMsg
			if err := json.Unmarshal(raw, &msg); err != nil {
				continue
			}
			switch msg.Type {
			case "poll_resp":
				var pr common.PollResp
				if json.Unmarshal(msg.Data, &pr) == nil {
					a.ws.mu.Lock()
					req := a.ws.pendingReq
					a.ws.mu.Unlock()
					a.handleResp(req, pr)
					a.ackSent()
				}
			case "push_cmd":
				var c common.Command
				if json.Unmarshal(msg.Data, &c) == nil {
					a.dispatchCommand(c)
				}
			case "error":
				if msg.Code == 410 {
					// 与 HTTP poll 的 410 处理一致：节点已被主控卸载删除。
					// 必须自清理退出，否则 WS 模式会每 30 秒重连一次，持续制造
					// 1006 且节点永远无法完成卸载。
					log.Printf("[agent] 主控已移除本节点（WS 410），开始自动卸载…")
					a.wsDrop(conn)
					a.doUninstall()
					return
				}
				// 鉴权/业务被拒（如凭证校验失败）：立即回退 HTTP，避免心跳全被拒后
				// 节点状态不再更新、40 秒后被误判离线。同时重取主控时间，修复
				// 重启后 RTC 跑偏导致的 ProofTS 超窗问题。
				log.Printf("[agent] 主控 WS 错误: %s，回退 HTTP 心跳", msg.Msg)
				a.refreshClockOffset()
				a.wsDrop(conn)
				return
			}
		}
	}()

	// 心跳循环：按 PollSec 定期通过 WS 发送 poll 帧。
	ticker := time.NewTicker(time.Duration(a.cfg.PollSec) * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-a.stopCh:
			return connected, nil
		case <-done:
			return connected, fmt.Errorf("ws 连接已断开")
		case <-ticker.C:
		}
		// transport 必须在签名前确定：HMAC 绑定整个报文体，签名后改写任何字段
		// 都会让主控 VerifyPoll 失败并回 401，节点心跳被全量拒绝后离线。
		req := a.buildReq("ws")
		b, _ := json.Marshal(req)
		// 先记录待确认请求再发送，避免回执比赋值更快到达时读到旧值。
		a.ws.mu.Lock()
		a.ws.pendingReq = req
		a.ws.mu.Unlock()
		// 写队列满时不再直接断连退回 HTTP（会叠加退避、表现为 WS/HTTP 反复切换），
		// 而是限时等待写协程排空；超时才认定连接写死并回退。
		select {
		case queue <- mustWSMsg("poll", b):
		case <-done:
			return connected, fmt.Errorf("ws 写通道关闭")
		case <-time.After(3 * time.Second):
			return connected, fmt.Errorf("ws 写队列持续已满")
		}
	}
}

func mustWSMsg(typ string, data []byte) []byte {
	b, _ := json.Marshal(wsMsg{Type: typ, Data: data})
	return b
}

// closeWSConn 在关闭 TCP 前发送 Close 控制帧，使对端读到正常关闭码而非
// 1006 (abnormal closure): unexpected EOF。链路已断时 WriteControl 会失败，忽略即可。
func closeWSConn(conn *websocket.Conn, code int, reason string) {
	if conn == nil {
		return
	}
	_ = conn.WriteControl(websocket.CloseMessage,
		websocket.FormatCloseMessage(code, reason),
		time.Now().Add(wsControlWait))
	_ = conn.Close()
}

// dispatchCommand 指令幂等接收：同一 ID 只执行一次（WS 推送 + 心跳回执可能重复到达）。
func (a *Agent) dispatchCommand(c common.Command) {
	a.cmdSeenMu.Lock()
	if a.cmdSeen == nil {
		a.cmdSeen = make(map[string]bool)
	}
	if c.ID != "" && a.cmdSeen[c.ID] {
		a.cmdSeenMu.Unlock()
		return
	}
	if c.ID != "" {
		a.cmdSeen[c.ID] = true
		if len(a.cmdSeen) > 256 {
			// 简单裁剪：清空重来（指令量小，重复窗口远小于此）
			a.cmdSeen = make(map[string]bool)
		}
	}
	a.cmdSeenMu.Unlock()
	select {
	case a.cmdCh <- c:
	default:
		log.Printf("[agent] 指令队列已满，丢弃 %s", c.ID)
	}
}

// wsSendPoll 保留给测试与未来扩展：当前心跳循环直接写 queue。
func (a *Agent) wsSendPoll(req common.PollReq) error {
	b, _ := json.Marshal(req)
	a.ws.mu.Lock()
	q, done := a.ws.queue, a.ws.done
	a.ws.mu.Unlock()
	if q == nil {
		return fmt.Errorf("ws 未连接")
	}
	select {
	case q <- mustWSMsg("poll", b):
		return nil
	case <-done:
		return fmt.Errorf("ws 已断开")
	case <-time.After(time.Second):
		return fmt.Errorf("ws 写队列已满")
	}
}

var _ = http.StatusOK

// wsConnected 报告 WS 主通道当前是否可用。
func (a *Agent) wsConnected() bool {
	if a.ws == nil {
		return false
	}
	a.ws.mu.Lock()
	defer a.ws.mu.Unlock()
	return a.ws.conn != nil && a.ws.queue != nil
}

// wsDrop 立即标记当前 WS 连接失效，可被读/写/心跳/主循环并发安全调用：
//   - conn/queue/done 置空，使 wsConnected() 立刻返回 false，HTTP 主循环接管心跳；
//   - 关闭 done，通知心跳与写协程退出；
//   - done==nil 兼作幂等标志，重复调用不会重复 close channel。
//
// 断线时若不立即清理，心跳循环会继续往已死的连接写、wsConnected() 长期为 true，
// HTTP 兜底迟迟不接管，节点会因心跳中断被判离线。
func (a *Agent) wsDrop(conn *websocket.Conn) {
	if a.ws == nil {
		return
	}
	a.ws.mu.Lock()
	if conn != nil && a.ws.conn != conn {
		a.ws.mu.Unlock()
		return // 已被更新的连接取代，不要误清新连接
	}
	done := a.ws.done
	a.ws.conn = nil
	a.ws.queue = nil
	a.ws.done = nil
	a.ws.mu.Unlock()
	if done != nil {
		close(done)
	}
}

// buildHello 构造握手报文：仅身份信息与一次性 HMAC 凭证。
// 不携带任何结果数据——主控在 hello 阶段只校验凭证，不写入节点状态。
func (a *Agent) buildHello() common.PollReq {
	hostname, _ := os.Hostname()
	req := common.PollReq{
		AgentID: a.curID(),
		// PrevID 由第一帧 poll 携带：hello 阶段主控只校验凭证，不处理 ID 迁移。
		Name:      a.cfg.Name,
		Hostname:  hostname,
		Version:   common.Version,
		Transport: "ws",
		OS:        runtime.GOOS + "/" + runtime.GOARCH,
		ClientTS:  a.now().UnixMilli(),
		SystemTS:  time.Now().UnixMilli(), // 真实系统时钟（未校准）：主控据此仲裁节点校时
	}
	if err := common.SignPollAt(&req, a.cfg.Token, a.now()); err != nil {
		log.Printf("[agent] 生成 WS 握手凭证失败: %v", err)
	}
	return req
}
