package master

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"x-watch/internal/common"
)

// TestManualTimesyncCommand 回归：节点列表「时间校准」按钮调用 POST /api/v1/agent/timesync，
// 手动下发不受 AgentTimeSyncEnabled 开关、10 分钟节流限制；离线节点同样入队。
func TestManualTimesyncCommand(t *testing.T) {
	srv, s := newBatchPatchServer(t)
	s.Lock()
	// 故意关闭自动节点时间同步，验证手动按钮仍可下发
	s.Data.Settings.AgentTimeSyncEnabled = false
	s.Data.Settings.TimeSyncServer = "aliyun"
	s.Data.Agents["a"] = &common.Agent{ID: "a", Name: "节点A", Online: true}
	s.Data.Agents["b"] = &common.Agent{ID: "b", Name: "节点B", Online: false}
	s.Data.Agents["a"].TimeSyncLastCmd = time.Now() // 刚刚自动下发过，手动仍应下发
	s.Unlock()

	for _, body := range []string{
		`{"id":"a"}`,
		`{"ids":["a","b"]}`,
	} {
		s.Lock()
		s.Data.Commands["a"] = nil
		s.Data.Commands["b"] = nil
		s.Unlock()
		rr := httptest.NewRecorder()
		srv.handleAgentTimesync(rr, httptest.NewRequest("POST", "/api/v1/agent/timesync", bytes.NewBufferString(body)))
		if rr.Code != 200 {
			t.Fatalf("手动校时应返回 200，实际 %d: %s", rr.Code, rr.Body.String())
		}
		var resp struct {
			OK     string `json:"ok"`
			Queued int    `json:"queued"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		want := 1
		if body == `{"ids":["a","b"]}` {
			want = 2
		}
		if resp.Queued != want {
			t.Fatalf("入队数应为 %d，实际 %d（%s）", want, resp.Queued, rr.Body.String())
		}
		s.Lock()
		cmds := s.Data.Commands["a"]
		s.Unlock()
		if len(cmds) != 1 || cmds[0].Type != "time_sync" || cmds[0].NTPAddr == "" {
			t.Fatalf("应下发带 NTP 地址的 time_sync 指令，实际 %+v", cmds)
		}
	}
}

// TestSyncAllAgentsTimeQueuesAll 回归：主控同步时间（「立即同步」或定时）时，只要勾选
// 「节点时间同步」，就必须给所有节点下发同一 NTP 地址的校时指令；离线节点也入队。
func TestSyncAllAgentsTimeQueuesAll(t *testing.T) {
	srv, s := newBatchPatchServer(t)
	s.Lock()
	s.Data.Settings.AgentTimeSyncEnabled = true
	s.Data.Settings.TimeSyncServer = "aliyun"
	s.Data.Settings.TimeSyncCustom = ""
	s.Data.Agents["a"] = &common.Agent{ID: "a", Name: "A", Online: true}
	s.Data.Agents["b"] = &common.Agent{ID: "b", Name: "B", Online: false}
	s.Unlock()

	queued, online, err := srv.syncAllAgentsTime()
	if err != nil {
		t.Fatalf("下发校时失败: %v", err)
	}
	if queued != 2 || online != 1 {
		t.Fatalf("应入队 2 个节点（在线 1），实际 queued=%d online=%d", queued, online)
	}
	s.Lock()
	defer s.Unlock()
	for _, id := range []string{"a", "b"} {
		cs := s.Data.Commands[id]
		if len(cs) != 1 || cs[0].Type != "time_sync" || cs[0].NTPAddr == "" {
			t.Fatalf("节点 %s 应收到带 NTP 地址的 time_sync 指令，实际 %+v", id, cs)
		}
		if cs[0].NTPAddr != s.Data.Commands["a"][0].NTPAddr {
			t.Fatalf("节点校时地址应与主控一致，实际 %s", cs[0].NTPAddr)
		}
	}
}

// TestSyncAllAgentsTimeDisabled 未勾选「节点时间同步」时不得下发节点校时。
func TestSyncAllAgentsTimeDisabled(t *testing.T) {
	srv, s := newBatchPatchServer(t)
	s.Lock()
	s.Data.Settings.AgentTimeSyncEnabled = false
	s.Data.Settings.TimeSyncServer = "aliyun"
	s.Data.Agents["a"] = &common.Agent{ID: "a", Name: "A", Online: true}
	s.Unlock()

	queued, _, err := srv.syncAllAgentsTime()
	if err != nil {
		t.Fatal(err)
	}
	if queued != 0 {
		t.Fatalf("未勾选节点同步时不应下发，实际 queued=%d", queued)
	}
	s.Lock()
	defer s.Unlock()
	if len(s.Data.Commands["a"]) != 0 {
		t.Fatalf("不应产生指令，实际 %+v", s.Data.Commands["a"])
	}
}

// TestSystemTSTimeSyncArbitration 回归：Agent 逻辑时钟已校准到主控（ClientTS≈主控时间，偏差≈0），
// 但真实系统时钟( SystemTS )偏差超阈值时，主控必须基于 SystemTS 下发校时指令。
// 这正是「节点时间同步开关已开启但节点时间没同步」的根因修复。
func TestSystemTSTimeSyncArbitration(t *testing.T) {
	srv, s := newBatchPatchServer(t)
	const token = "system-ts-token"
	s.Lock()
	s.Data.Settings.Token = token
	s.Data.Settings.AgentTimeSyncEnabled = true
	s.Data.Settings.TimeSyncServer = "aliyun"
	s.Data.Agents["a"] = &common.Agent{ID: "a", Name: "节点A"}
	s.Unlock()

	slowBy := 90 * time.Second
	realNow := time.Now()
	req := &common.PollReq{
		AgentID:  "a",
		Name:     "节点A",
		ClientTS: realNow.UnixMilli(),              // 逻辑时钟已校准：偏差≈0
		SystemTS: realNow.Add(-slowBy).UnixMilli(), // 真实系统时钟慢 90 秒
	}
	if err := common.SignPoll(req, token); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(req)
	rr := httptest.NewRecorder()
	srv.handlePoll(rr, httptest.NewRequest("POST", "/api/v1/agent/poll", bytes.NewReader(body)))
	if rr.Code != 200 {
		t.Fatalf("心跳应返回 200，实际 %d: %s", rr.Code, rr.Body.String())
	}
	var pr common.PollResp
	if err := json.Unmarshal(rr.Body.Bytes(), &pr); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range pr.Commands {
		if c.Type == "time_sync" && c.NTPAddr != "" {
			found = true
		}
	}
	if !found {
		t.Fatalf("真实系统时钟偏差 %v 应下发 time_sync 指令，实际 %+v", slowBy, pr.Commands)
	}
	s.Lock()
	ag := s.Data.Agents["a"]
	s.Unlock()
	if ag.ClockOffsetMs < 80000 || ag.ClockOffsetMs > 100000 {
		t.Fatalf("节点时钟偏差应记录真实系统偏差约 90s，实际 %d ms", ag.ClockOffsetMs)
	}
}
