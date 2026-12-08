package master

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"x-watch/internal/common"
)

func osReadWeb(name string) (string, error) {
	b, err := os.ReadFile(filepath.Join("..", "..", "cmd", "master", "web", name))
	return string(b), err
}

// TestAgentResetIDMigration 回归：节点重置 ID 后以新 ID 心跳并携带旧 ID，
// 主控应把旧条目迁移到新 ID——保留自定义名称，任务引用、监控历史、失败状态、
// 待执行指令、节点告警状态与采样时间戳同步改键。
func TestAgentResetIDMigration(t *testing.T) {
	srv, s := newBatchPatchServer(t)
	now := time.Now()
	s.Lock()
	s.Data.Settings.Token = "tok"
	s.Data.Agents["old"] = &common.Agent{ID: "old", CustomName: "节点A", Group: "华东", FirstSeen: now, Version: "1.0.0"}
	s.Data.Tasks["t1"].Sources = []string{"old"}
	s.Data.Results["t1|old"] = []common.ProbeResult{{TaskID: "t1", AgentID: "old", OK: true}}
	s.Data.FailStates["t1|old"] = &FailState{LossStreak: 1}
	s.Data.Commands["old"] = []common.Command{{ID: "cmd1", Type: "run_mtr"}}
	s.Data.AgentAlerts["old"] = &AgentAlertState{}
	s.Data.agentSampleAt["old"] = 12345
	// 节点互拨任务：目标是被重置节点时，Target 的 node:<旧ID> 必须同步改指新 ID
	s.Data.Tasks["t2"].Target = "node:old"
	s.Unlock()

	// 下发重置指令：应入队 reset_id
	rr := httptest.NewRecorder()
	srv.handleAgentResetID(rr, httptest.NewRequest("POST", "/api/v1/agent/reset-id",
		bytes.NewReader([]byte(`{"id":"old"}`))))
	if rr.Code != 200 {
		t.Fatalf("reset-id 应返回 200，实际 %d：%s", rr.Code, rr.Body.String())
	}
	s.Lock()
	cs := s.Data.Commands["old"]
	s.Unlock()
	if len(cs) != 2 || cs[1].Type != "reset_id" {
		t.Fatalf("reset_id 指令应追加到待执行队列，实际 %+v", cs)
	}

	// 节点以新 ID 心跳并携带旧 ID
	body, _ := json.Marshal(common.PollReq{AgentID: "new", PrevID: "old", Token: "tok", Name: "节点A"})
	rr = httptest.NewRecorder()
	srv.handlePoll(rr, httptest.NewRequest("POST", "/api/v1/agent/poll", bytes.NewReader(body)))
	if rr.Code != 200 {
		t.Fatalf("带旧 ID 的新心跳应返回 200，实际 %d：%s", rr.Code, rr.Body.String())
	}

	s.Lock()
	defer s.Unlock()
	if _, ok := s.Data.Agents["old"]; ok {
		t.Fatal("旧 ID 条目应被删除")
	}
	na, ok := s.Data.Agents["new"]
	if !ok {
		t.Fatal("新 ID 条目应已注册")
	}
	if na.Group != "华东" {
		t.Fatalf("重置 ID 后应保留节点标签，得到 %q", na.Group)
	}
	if na.CustomName != "节点A" {
		t.Fatalf("自定义名称应迁移到新 ID，实际 %q", na.CustomName)
	}
	if got := s.Data.Tasks["t1"].Sources; len(got) != 1 || got[0] != "new" {
		t.Fatalf("任务引用应迁移到新 ID，实际 %v", got)
	}
	if got := s.Data.Tasks["t2"].Target; got != "node:new" {
		t.Fatalf("互拨任务目标应迁移到新 ID，实际 %q", got)
	}
	if rs, ok := s.Data.Results["t1|new"]; !ok || len(rs) != 1 {
		t.Fatal("监控历史应迁移到新 ID 键")
	}
	if _, ok := s.Data.Results["t1|old"]; ok {
		t.Fatal("旧 ID 键的结果应被清理")
	}
	if _, ok := s.Data.FailStates["t1|new"]; !ok {
		t.Fatal("失败状态应迁移到新 ID 键")
	}
	if _, ok := s.Data.AgentAlerts["new"]; !ok {
		t.Fatal("节点告警状态应迁移到新 ID")
	}
	if s.Data.agentSampleAt["new"] != 12345 {
		t.Fatalf("采样时间戳应迁移到新 ID，实际 %v", s.Data.agentSampleAt["new"])
	}
}

// TestAgentResetIDNotFound 回归：reset-id 指向不存在的节点返回 404。
func TestAgentResetIDNotFound(t *testing.T) {
	srv, _ := newBatchPatchServer(t)
	rr := httptest.NewRecorder()
	srv.handleAgentResetID(rr, httptest.NewRequest("POST", "/api/v1/agent/reset-id",
		bytes.NewReader([]byte(`{"id":"ghost"}`))))
	if rr.Code != 404 {
		t.Fatalf("不存在的节点应返回 404，实际 %d", rr.Code)
	}
}

// TestAgentResetIDOldVersionBlocked 回归：旧版 Agent（或未上报版本）不支持 reset_id，
// 应返回 400 并提示先远程升级，而不是静默入队一条永远不会被执行的指令。
func TestAgentResetIDOldVersionBlocked(t *testing.T) {
	srv, s := newBatchPatchServer(t)
	s.Lock()
	s.Data.Agents["v3"] = &common.Agent{ID: "v3", Version: "1.0.0"} // 新版：放行
	s.Data.Agents["old"] = &common.Agent{ID: "old", Version: "0.9.9"}
	s.Data.Agents["empty"] = &common.Agent{ID: "empty"} // 未上报版本：按旧版拦截
	s.Unlock()
	cases := []struct {
		id   string
		want int
	}{
		{"v3", 200},
		{"old", 400},
		{"empty", 400},
	}
	for _, c := range cases {
		rr := httptest.NewRecorder()
		srv.handleAgentResetID(rr, httptest.NewRequest("POST", "/api/v1/agent/reset-id",
			bytes.NewReader([]byte(`{"id":"`+c.id+`"}`))))
		if rr.Code != c.want {
			t.Errorf("节点 %s 应返回 %d，实际 %d：%s", c.id, c.want, rr.Code, rr.Body.String())
		}
	}
	s.Lock()
	defer s.Unlock()
	if cs := s.Data.Commands["old"]; len(cs) != 0 {
		t.Errorf("旧版节点不应入队指令，实际 %+v", cs)
	}
	if cs := s.Data.Commands["empty"]; len(cs) != 0 {
		t.Errorf("未上报版本的节点不应入队指令，实际 %+v", cs)
	}
	if cs := s.Data.Commands["v3"]; len(cs) != 1 || cs[0].Type != "reset_id" {
		t.Errorf("新版节点应入队 reset_id，实际 %+v", cs)
	}
}

// TestMeshAlertChannels 回归：全网互拨创建/更新任务时应用所选告警渠道（非法值过滤）。
func TestMeshAlertChannels(t *testing.T) {
	srv, s := newBatchPatchServer(t)
	s.Lock()
	s.Data.Agents["a"] = &common.Agent{ID: "a", Name: "甲"}
	s.Data.Agents["b"] = &common.Agent{ID: "b", Name: "乙"}
	s.Data.Tasks["t1"].Name = "互拨 乙→甲" // 预置同名任务走"更新"分支
	s.Data.Settings.DefaultInterval = 60
	s.Unlock()
	body := `{"type":"ping","ip_version":"","interval_sec":60,"fail_threshold":3,"success_threshold":2,` +
		`"alert_channels":["wecom","bogus"],"sources":["a","b"]}`
	rr := httptest.NewRecorder()
	srv.handleMesh(rr, httptest.NewRequest("POST", "/api/v1/mesh", bytes.NewReader([]byte(body))))
	if rr.Code != 200 {
		t.Fatalf("mesh 应返回 200，实际 %d：%s", rr.Code, rr.Body.String())
	}
	s.Lock()
	defer s.Unlock()
	var withCh int
	for _, tk := range s.Data.Tasks {
		if !strings.HasPrefix(tk.Name, "互拨 ") {
			continue
		}
		if len(tk.AlertChannels) != 1 || tk.AlertChannels[0] != "wecom" {
			t.Errorf("互拨任务 %s 渠道应规范化为 [wecom]，实际 %v", tk.Name, tk.AlertChannels)
		}
		withCh++
	}
	if withCh < 2 {
		t.Fatalf("应至少覆盖新建+更新两个互拨任务，实际 %d", withCh)
	}
}

// TestResetIDUI 回归：节点状态页操作列具备「重置节点 ID」入口与提交逻辑。
func TestResetIDUI(t *testing.T) {
	js := func() string {
		b, err := osReadWeb("app.js")
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}()
	for _, m := range []string{"function resetAgentID", "/api/v1/agent/reset-id", "resetAgentID('${a.id}'"} {
		if !strings.Contains(js, m) {
			t.Fatalf("app.js 缺少重置 ID 标记 %s", m)
		}
	}
}
