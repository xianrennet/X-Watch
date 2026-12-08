package master

import (
	"crypto/subtle"
	"encoding/json"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"x-watch/internal/common"
)

// wsPingInterval 是主控向节点发送 WebSocket 协议层 Ping 的间隔。
// 必须显著小于读超时，且允许中间设备（Nginx / NAT / 防火墙）的空闲超时：
// 常见反代默认 60s 静默断链，20s 一次 Ping 可稳定保活。
// 声明为变量仅便于单元测试缩短等待，生产固定 20 秒。
var wsPingInterval = 20 * time.Second

const (
	// wsReadTimeout 是读协程的读超时。收到业务帧或 Pong 后续期。
	// 需 > 3 倍 Ping 间隔，容忍连续丢包而不误断链。
	wsReadTimeout = 60 * time.Second
	// wsControlWait 是 Close / Ping 等控制帧的写入等待上限。
	// 用 gorilla 默认的 1 秒上限：Close 可能在持锁路径调用，绝不能长时间阻塞。
	wsControlWait = 1 * time.Second
)

// WSMsg 是 Agent 与主控之间的 WebSocket 消息信封。
// 数据部分复用 PollReq / PollResp，HTTP 与 WS 共用同一套业务结构。
type WSMsg struct {
	Type string          `json:"type"`           // hello | poll | poll_resp | push_cmd | error
	Data json.RawMessage `json:"data,omitempty"` // 载荷：PollReq / PollResp / Command
	Msg  string          `json:"msg,omitempty"`  // error 说明
	Code int             `json:"code,omitempty"` // error 对应的业务码（如 410 已卸载），供 Agent 自清理
}

// wsConn 是单个节点的连接：写入操作串行化（gorilla/websocket 不支持并发写）。
type wsConn struct {
	id    string
	conn  *websocket.Conn
	write chan []byte
	done  chan struct{}
	once  sync.Once
}

func (c *wsConn) close() {
	c.closeWithCode(websocket.CloseNormalClosure, "")
}

// closeWithCode 在关闭 TCP 前发送 Close 控制帧，让对端读到明确关闭码而不是
// 1006 (abnormal closure): unexpected EOF。WriteControl 可与其它写并发调用
// （gorilla 保证），失败说明链路已断，忽略即可。
func (c *wsConn) closeWithCode(code int, reason string) {
	c.once.Do(func() {
		close(c.done)
		_ = c.conn.WriteControl(websocket.CloseMessage,
			websocket.FormatCloseMessage(code, reason),
			time.Now().Add(wsControlWait))
		_ = c.conn.Close()
	})
}

// writeLoop 单一写协程，避免多路推送并发写同一连接。
func (c *wsConn) writeLoop() {
	for {
		select {
		case <-c.done:
			return
		case b := <-c.write:
			_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := c.conn.WriteMessage(websocket.TextMessage, b); err != nil {
				log.Printf("[ws] 节点 %s 写入失败: %v", c.id, err)
				c.close()
				return
			}
		}
	}
}

// pingLoop 定期发送 WebSocket 协议层 Ping，维持中间设备（Nginx / NAT / 防火墙）
// 的空闲映射，避免连接在无业务数据时被静默丢弃而对端读到 1006。
// 对端回 Pong 后由 handleAgentWS 里注册的 PongHandler 续期读超时。
func (c *wsConn) pingLoop() {
	t := time.NewTicker(wsPingInterval)
	defer t.Stop()
	for {
		select {
		case <-c.done:
			return
		case <-t.C:
			// WriteControl 可与 writeLoop 的 WriteMessage 并发，无需走写队列。
			if err := c.conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(wsControlWait)); err != nil {
				log.Printf("[ws] 节点 %s ping 失败: %v", c.id, err)
				c.close()
				return
			}
		}
	}
}

func (c *wsConn) send(m WSMsg) bool {
	b, err := json.Marshal(m)
	if err != nil {
		return false
	}
	select {
	case c.write <- b:
		return true
	case <-c.done:
		return false
	case <-time.After(2 * time.Second):
		return false
	}
}

func (c *wsConn) sendPollResp(resp common.PollResp) bool {
	b, _ := json.Marshal(resp)
	return c.send(WSMsg{Type: "poll_resp", Data: b})
}

func (c *wsConn) sendCommand(cmd common.Command) bool {
	b, _ := json.Marshal(cmd)
	return c.send(WSMsg{Type: "push_cmd", Data: b})
}

// wsHub 维护 agentID 到活跃连接的映射。
type wsHub struct {
	mu    sync.RWMutex
	conns map[string]*wsConn
}

func newWSHub() *wsHub {
	return &wsHub{conns: make(map[string]*wsConn)}
}

func (h *wsHub) add(c *wsConn) {
	if h == nil {
		return
	}
	h.mu.Lock()
	old := h.conns[c.id]
	h.conns[c.id] = c
	h.mu.Unlock()
	// 必须在解锁后关闭旧连接：close 会写 Close 控制帧（最长 1 秒），
	// 在锁内调用会阻塞所有节点的接入与指令推送。
	if old != nil {
		old.close()
	}
	go c.writeLoop()
	go c.pingLoop()
}

func (h *wsHub) remove(c *wsConn) {
	if h == nil {
		c.close()
		return
	}
	h.mu.Lock()
	if h.conns[c.id] == c {
		delete(h.conns, c.id)
	}
	h.mu.Unlock()
	c.close()
}

func (h *wsHub) get(id string) *wsConn {
	if h == nil {
		return nil
	}
	h.mu.RLock()
	c := h.conns[id]
	h.mu.RUnlock()
	return c
}

func (h *wsHub) count() int {
	if h == nil {
		return 0
	}
	h.mu.RLock()
	n := len(h.conns)
	h.mu.RUnlock()
	return n
}

// shutdown 在主控退出时广播 Close 帧（1001 Going Away），避免所有在线节点
// 因进程直接消失而同时读到 1006 并一起重连。
func (h *wsHub) shutdown() {
	if h == nil {
		return
	}
	h.mu.RLock()
	conns := make([]*wsConn, 0, len(h.conns))
	for _, c := range h.conns {
		conns = append(conns, c)
	}
	h.mu.RUnlock()
	for _, c := range conns {
		c.closeWithCode(websocket.CloseGoingAway, "master shutdown")
	}
}

// ShutdownWS 由主控优雅退出流程调用，通知所有 WS 节点正常断开。
func (s *Server) ShutdownWS() {
	s.ws.shutdown()
}

// pushCommandWS 在指令入队后尝试通过 WS 实时推送。
// 若该节点无 WS 连接或推送失败，指令仍留在持久队列中，下一次心跳（HTTP 或 WS）照常下发，不丢。
func (s *Server) pushCommandWS(agentID string, cmd common.Command) {
	c := s.ws.get(agentID)
	if c == nil {
		return
	}
	if !c.sendCommand(cmd) {
		log.Printf("[ws] 节点 %s 指令 %s 实时推送失败，回退心跳下发", agentID, cmd.ID)
	}
}

var wsUpgrader = websocket.Upgrader{
	ReadBufferSize:  4096,
	WriteBufferSize: 4096,
	CheckOrigin: func(r *http.Request) bool {
		return true // Agent 是非浏览器客户端，鉴权在 hello 报文里用一次性 HMAC 完成
	},
}

// handleAgentWS 处理 Agent 的 WebSocket 接入。
// 握手后第一个报文必须是 hello（带一次性 HMAC 凭证），校验通过才进入心跳循环。
func (s *Server) handleAgentWS(w http.ResponseWriter, r *http.Request) {
	conn, err := wsUpgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("[ws] 升级失败: %v", err)
		return
	}
	c := &wsConn{conn: conn, write: make(chan []byte, 32), done: make(chan struct{})}
	defer c.close()

	// hello 鉴权：超时 10 秒，防止半开连接占资源。
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	_, raw, err := conn.ReadMessage()
	if err != nil {
		log.Printf("[ws] 读取 hello 失败: %v", err)
		return
	}
	var hello WSMsg
	if err := json.Unmarshal(raw, &hello); err != nil || hello.Type != "hello" {
		_ = conn.WriteJSON(WSMsg{Type: "error", Msg: "hello required"})
		return
	}
	var req common.PollReq
	if err := json.Unmarshal(hello.Data, &req); err != nil {
		_ = conn.WriteJSON(WSMsg{Type: "error", Msg: "bad hello"})
		return
	}
	// 复用 HTTP 心跳的凭证校验（仅鉴权，不写入节点状态）。
	if !s.verifyPollToken(&req) {
		_ = conn.WriteJSON(WSMsg{Type: "error", Msg: "invalid token proof"})
		return
	}
	if req.AgentID == "" {
		_ = conn.WriteJSON(WSMsg{Type: "error", Msg: "missing agent_id"})
		return
	}
	c.id = req.AgentID
	if s.ws == nil {
		s.ws = newWSHub()
	}
	s.ws.add(c)
	defer s.ws.remove(c)
	currentID := req.AgentID
	// hello 确认帧：走统一写队列，避免与 writeLoop 并发写同一连接
	//（gorilla/websocket 只允许单个并发写者）。
	c.send(WSMsg{Type: "hello_resp"})
	// 节点接入/断开是高频例行事件（读超时会反复重连），只写进程日志留档，
	// 不进入「系统日志」页面，避免刷屏有用的运维日志。
	logfQuiet("[ws] 节点 %s 接入（当前连接 %d）", currentID, s.ws.count())

	// 读超时：业务帧或 Pong 均续期。Agent 正常 5 秒一次心跳，
	// 空闲时由 pingLoop 每 20 秒发一次 Ping 保活，避免反代/NAT 静默断链。
	_ = conn.SetReadDeadline(time.Now().Add(wsReadTimeout))
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(wsReadTimeout))
	})
	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			logfQuiet("[ws] 节点 %s 断开: %v", currentID, err)
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(wsReadTimeout))
		var msg WSMsg
		if err := json.Unmarshal(raw, &msg); err != nil {
			continue
		}
		switch msg.Type {
		case "poll":
			var p common.PollReq
			if err := json.Unmarshal(msg.Data, &p); err != nil {
				continue
			}
			if p.AgentID != "" && p.AgentID != currentID {
				// 节点 ID 刚变更：迁移连接映射键
				s.ws.mu.Lock()
				if s.ws.conns[currentID] == c {
					delete(s.ws.conns, currentID)
					s.ws.conns[p.AgentID] = c
				}
				s.ws.mu.Unlock()
				c.id = p.AgentID
				currentID = p.AgentID
			}
			out := s.applyPoll(&p, conn.RemoteAddr().String(), time.Now())
			if out.Code != 0 {
				// 必须带上业务码：410（已卸载）若按普通错误处理，节点会回退 HTTP
				// 每 30 秒重连一次，持续制造 1006 且自身永远不自清理。
				c.send(WSMsg{Type: "error", Code: out.Code, Msg: out.Err})
				continue
			}
			for _, j := range out.Jobs {
				go j()
			}
			c.sendPollResp(out.Resp)
		default:
			// 忽略未知消息类型，保持前向兼容
		}
	}
}

// verifyPollToken 只做凭证校验，不改动节点状态。
func (s *Server) verifyPollToken(req *common.PollReq) bool {
	s.store.Lock()
	defer s.store.Unlock()
	if req.Proof != "" {
		return common.VerifyPoll(req, s.store.Data.Settings.Token) && s.takeProofNonce(req.ProofNonce)
	}
	return subtle.ConstantTimeCompare([]byte(req.Token), []byte(s.store.Data.Settings.Token)) == 1
}
