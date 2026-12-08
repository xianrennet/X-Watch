package master

import (
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"x-watch/internal/common"
)

// newDeleteAgentServer 构造删除节点回归环境：两个节点 + 一条双节点任务。
func newDeleteAgentServer(t *testing.T) (*Server, *Store) {
	t.Helper()
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "x-watch.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	srv := &Server{store: s, cfg: &Config{}}
	s.Lock()
	s.Data.Settings.Token = "tk"
	s.Data.Agents["A"] = &common.Agent{ID: "A", Name: "节点A"}
	s.Data.Agents["B"] = &common.Agent{ID: "B", Name: "节点B"}
	s.Data.Tasks["t1"] = &common.Task{ID: "t1", Name: "任务1", Type: "ping", Target: "1.2.3.4",
		Sources: []string{"A", "B"}, IntervalSec: 60, FailThreshold: 3, SuccessThreshold: 2, Enabled: true}
	s.Unlock()
	return srv, s
}

// TestDeleteAgentKeepsTaskRunning 回归：删除一个执行节点后任务绝不停发，
// 被删节点仍留在 Sources 里占位（供前端在对应时延胶囊标记异常），其余节点照常下发。
func TestDeleteAgentKeepsTaskRunning(t *testing.T) {
	srv, s := newDeleteAgentServer(t)
	rr := httptest.NewRecorder()
	srv.handleAgentDelete(rr, httptest.NewRequest("DELETE", "/api/v1/agents?id=A", nil))
	if rr.Code != 200 {
		t.Fatalf("删除节点应返回 200，实际 %d：%s", rr.Code, rr.Body.String())
	}

	s.Lock()
	task := s.Data.Tasks["t1"]
	enabled, sources, flagged := task.Enabled, append([]string(nil), task.Sources...), append([]string(nil), task.IssueNodeDeleted...)
	s.Unlock()
	if !enabled {
		t.Fatal("删除一个执行节点后任务不应被停用")
	}
	// 被删节点保留占位，剩余节点仍在 Sources 中
	if len(sources) != 2 || sources[0] != "A" || sources[1] != "B" {
		t.Fatalf("被删节点应保留占位、Sources 仍为 A,B，实际 %v", sources)
	}
	if len(flagged) != 1 || flagged[0] != "节点A" {
		t.Fatalf("异常标记应记录被删节点名，实际 %v", flagged)
	}

	// 剩余节点 B 心跳时仍能领到任务（下发链路未断）。
	oc := srv.applyPoll(&common.PollReq{Token: "tk", AgentID: "B"}, "127.0.0.1", time.Now())
	if oc.Code != 0 {
		t.Fatalf("剩余节点心跳应通过，实际 %d：%s", oc.Code, oc.Err)
	}
	found := false
	for _, ta := range oc.Resp.Tasks {
		if ta.ID == "t1" {
			found = true
		}
	}
	if !found {
		t.Fatal("剩余节点 B 未收到任务下发，删除节点后任务仍无数据")
	}
}

// TestDeleteAgentMarksProbeNodeDeleted 回归：overview 里被删节点对应的探针必须带
// node_deleted 标记，前端据此在对应时延胶囊显示「节点已删除」，其余节点不带该标记。
func TestDeleteAgentMarksProbeNodeDeleted(t *testing.T) {
	srv, s := newDeleteAgentServer(t)
	_ = s
	rr := httptest.NewRecorder()
	srv.handleAgentDelete(rr, httptest.NewRequest("DELETE", "/api/v1/agents?id=A", nil))
	if rr.Code != 200 {
		t.Fatalf("删除节点应返回 200，实际 %d", rr.Code)
	}
	ovr := httptest.NewRecorder()
	srv.handleOverview(ovr, httptest.NewRequest("GET", "/api/v1/overview", nil))
	var ov struct {
		Tasks []struct {
			ID     string `json:"id"`
			Probes []struct {
				AgentID     string `json:"agent_id"`
				NodeDeleted bool   `json:"node_deleted"`
			} `json:"probes"`
		} `json:"tasks"`
	}
	if err := json.Unmarshal(ovr.Body.Bytes(), &ov); err != nil {
		t.Fatal(err)
	}
	var task *struct {
		ID     string `json:"id"`
		Probes []struct {
			AgentID     string `json:"agent_id"`
			NodeDeleted bool   `json:"node_deleted"`
		} `json:"probes"`
	}
	for i := range ov.Tasks {
		if ov.Tasks[i].ID == "t1" {
			task = &ov.Tasks[i]
		}
	}
	if task == nil {
		t.Fatal("overview 缺少任务 t1")
	}
	marked := map[string]bool{}
	for _, p := range task.Probes {
		marked[p.AgentID] = p.NodeDeleted
	}
	if !marked["A"] {
		t.Fatalf("被删节点 A 的探针应带 node_deleted 标记，实际 %v", marked)
	}
	if marked["B"] {
		t.Fatalf("在线节点 B 的探针不应带 node_deleted 标记，实际 %v", marked)
	}

	// 关键回归：模拟被删节点以 Fresh 重新接入（或重置 ID）导致 d.Removed 被清除后，
	// 胶囊标记仍须稳定显示——这正是用户反馈「任务名旁有节点异常、但胶囊没标记」的根因。
	s.Lock()
	delete(s.Data.Removed, "A")
	// 模拟节点回魂：重新注册并恢复数据（此时如果没有稳定 ID 快照，胶囊会变回绿色时延）。
	s.Data.Agents["A"] = &common.Agent{ID: "A", Name: "节点A"}
	s.Data.Results["t1|A"] = []common.ProbeResult{{OK: true, AvgMs: 20.0, TS: time.Now()}}
	s.Unlock()
	ovr2 := httptest.NewRecorder()
	srv.handleOverview(ovr2, httptest.NewRequest("GET", "/api/v1/overview", nil))
	var ov2 struct {
		Tasks []struct {
			ID     string `json:"id"`
			Probes []struct {
				AgentID     string `json:"agent_id"`
				NodeDeleted bool   `json:"node_deleted"`
			} `json:"probes"`
		} `json:"tasks"`
	}
	if err := json.Unmarshal(ovr2.Body.Bytes(), &ov2); err != nil {
		t.Fatal(err)
	}
	marked2 := map[string]bool{}
	for _, task := range ov2.Tasks {
		if task.ID == "t1" {
			for _, p := range task.Probes {
				marked2[p.AgentID] = p.NodeDeleted
			}
		}
	}
	if !marked2["A"] {
		t.Fatalf("d.Removed 被清除后，被删节点 A 的胶囊标记仍须稳定，实际 %v", marked2)
	}
}

// TestDeleteAgentStopsMeshTaskWhenTargetDeleted 回归：互拨任务的目标节点被删时任务停用（目标已不存在）。
func TestDeleteAgentStopsMeshTaskWhenTargetDeleted(t *testing.T) {
	srv, s := newDeleteAgentServer(t)
	s.Lock()
	s.Data.Tasks["mesh"] = &common.Task{ID: "mesh", Name: "互拨", Type: "ping", Target: "node:B",
		Sources: []string{"A"}, IntervalSec: 60, Enabled: true}
	s.Unlock()
	rr := httptest.NewRecorder()
	srv.handleAgentDelete(rr, httptest.NewRequest("DELETE", "/api/v1/agents?id=B", nil))
	if rr.Code != 200 {
		t.Fatalf("删除节点应返回 200，实际 %d", rr.Code)
	}
	s.Lock()
	task := s.Data.Tasks["mesh"]
	if task.Enabled {
		t.Fatal("互拨目标节点被删后任务应停用")
	}
	if len(task.IssueNodeDeleted) != 1 {
		t.Fatalf("互拨目标删除也应记异常标记，实际 %v", task.IssueNodeDeleted)
	}
	s.Unlock()
}

// TestOverviewMarksLegacyDeletedNode 回归：存量任务只有 IssueNodeDeleted（旧版本删除时
// 节点已不在 Agents 里，名字快照存的就是 ID），没有 DeletedNodeIDs；overview 仍需在
// 对应探针上标记 node_deleted，否则胶囊显示绿色时延而无「节点已删除」。
func TestOverviewMarksLegacyDeletedNode(t *testing.T) {
	srv, s := newDeleteAgentServer(t)
	s.Lock()
	t1 := s.Data.Tasks["t1"]
	t1.IssueNodeDeleted = []string{"A"} // 旧版本写入：无 DeletedNodeIDs
	t1.DeletedNodeIDs = nil
	delete(s.Data.Agents, "A") // 节点已删除，d.AgentName("A") 返回 "A"
	// 该节点仍残留历史结果（升级前未清理干净），HasData=true
	s.Data.Results["t1|A"] = []common.ProbeResult{{TaskID: "t1", AgentID: "A", OK: true, AvgMs: 38.4, TS: time.Now()}}
	s.Unlock()

	rr := httptest.NewRecorder()
	srv.handleOverview(rr, httptest.NewRequest("GET", "/api/v1/overview", nil))
	if rr.Code != 200 {
		t.Fatalf("overview 应返回 200，实际 %d", rr.Code)
	}
	var ov struct {
		Tasks []struct {
			ID     string               `json:"id"`
			Probes []common.ProbeStatus `json:"probes"`
		} `json:"tasks"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &ov); err != nil {
		t.Fatal(err)
	}
	marked := map[string]bool{}
	for _, tk := range ov.Tasks {
		if tk.ID != "t1" {
			continue
		}
		for _, p := range tk.Probes {
			marked[p.AgentID] = p.NodeDeleted
		}
	}
	if !marked["A"] {
		t.Fatalf("存量被删节点 A 的探针应带 node_deleted 标记（即使有残留绿色时延数据），实际 %v", marked)
	}
	if marked["B"] {
		t.Fatalf("在线节点 B 不应带 node_deleted 标记，实际 %v", marked)
	}
}

// TestOverviewMarksNodeMissingFromAgents 回归：终极兜底——任务 Sources 里的执行节点
// 不在 d.Agents 里即视为已删除（在线/离线节点都保留在 Agents 表，只有被删节点会消失）。
// 旧版本删除时可能什么快照都没留下（无 DeletedNodeIDs、无 IssueNodeDeleted、
// d.Removed 已清），此时也必须在对应胶囊上显示「节点已删除」，而不是残留绿色时延。
func TestOverviewMarksNodeMissingFromAgents(t *testing.T) {
	srv, s := newDeleteAgentServer(t)
	s.Lock()
	t1 := s.Data.Tasks["t1"]
	t1.IssueNodeDeleted = nil
	t1.DeletedNodeIDs = nil
	delete(s.Data.Removed, "A")
	delete(s.Data.Agents, "A") // 节点已删除且无任何快照痕迹
	// 残留历史结果：不清理就会显示绿色时延（正是用户截图的现象）
	s.Data.Results["t1|A"] = []common.ProbeResult{{TaskID: "t1", AgentID: "A", OK: true, AvgMs: 20.0, TS: time.Now()}}
	// 对照：离线但未被删除的节点必须在 Agents 里，不得误标
	s.Data.Agents["B"].Online = false
	s.Unlock()

	rr := httptest.NewRecorder()
	srv.handleOverview(rr, httptest.NewRequest("GET", "/api/v1/overview", nil))
	if rr.Code != 200 {
		t.Fatalf("overview 应返回 200，实际 %d", rr.Code)
	}
	var ov struct {
		Tasks []struct {
			ID     string               `json:"id"`
			Probes []common.ProbeStatus `json:"probes"`
		} `json:"tasks"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &ov); err != nil {
		t.Fatal(err)
	}
	marked := map[string]bool{}
	for _, tk := range ov.Tasks {
		if tk.ID != "t1" {
			continue
		}
		for _, p := range tk.Probes {
			marked[p.AgentID] = p.NodeDeleted
		}
	}
	if !marked["A"] {
		t.Fatalf("不在 Agents 表的节点 A 应带 node_deleted 标记（残留绿色时延也应标记），实际 %v", marked)
	}
	if marked["B"] {
		t.Fatalf("离线但未删除的节点 B 不应带 node_deleted 标记，实际 %v", marked)
	}
}

// TestDeleteAgentRemovedFromOverviewImmediately 回归：删除节点后，overview.agents
// 必须立刻不再包含该节点——否则前端列表在「删除成功」后仍显示该节点。
// 同时验证被删节点沿用旧 ID 心跳会被拒绝（410），不会把自己重新注册回列表。
func TestDeleteAgentRemovedFromOverviewImmediately(t *testing.T) {
	srv, s := newDeleteAgentServer(t)
	rr := httptest.NewRecorder()
	srv.handleAgentDelete(rr, httptest.NewRequest("DELETE", "/api/v1/agents?id=A", nil))
	if rr.Code != 200 {
		t.Fatalf("删除节点应返回 200，实际 %d", rr.Code)
	}

	// 删除后 overview.agents 不得再含 A（B 仍在）。
	ovr := httptest.NewRecorder()
	srv.handleOverview(ovr, httptest.NewRequest("GET", "/api/v1/overview", nil))
	var ov common.Overview
	if err := json.Unmarshal(ovr.Body.Bytes(), &ov); err != nil {
		t.Fatal(err)
	}
	for _, a := range ov.Agents {
		if a.ID == "A" {
			t.Fatal("删除后 overview.agents 不应再包含被删节点 A")
		}
		if a.ID == "B" {
			continue
		}
	}
	foundB := false
	for _, a := range ov.Agents {
		if a.ID == "B" {
			foundB = true
		}
	}
	if !foundB {
		t.Fatal("未删除的节点 B 应仍在 overview.agents 中")
	}

	// 关键：删除后第一次心跳会领到 uninstall 指令（此时 code=0，节点据此自清理），
	// 但绝不能借此重新注册回 Agents；指令消费后若仍沿用旧 ID 心跳，必须被 410 拒绝。
	// 这正是「删掉又复活、列表一直有」的后端诱因。
	first := srv.applyPoll(&common.PollReq{Token: "tk", AgentID: "A", Fresh: false}, "127.0.0.1", time.Now())
	gotUninstall := false
	for _, c := range first.Resp.Commands {
		if c.Type == "uninstall" {
			gotUninstall = true
		}
	}
	if !gotUninstall {
		t.Fatal("被删节点首次心跳应领到 uninstall 指令")
	}
	s.Lock()
	_, revived := s.Data.Agents["A"]
	s.Unlock()
	if revived {
		t.Fatal("被删节点领取卸载指令后不得重新出现在 Agents 表中")
	}
	second := srv.applyPoll(&common.PollReq{Token: "tk", AgentID: "A", Fresh: false}, "127.0.0.1", time.Now())
	if second.Code != 410 {
		t.Fatalf("卸载指令消费后仍沿用旧 ID 心跳应被 410 拒绝，实际 code=%d err=%s", second.Code, second.Err)
	}
	s.Lock()
	_, revived = s.Data.Agents["A"]
	s.Unlock()
	if revived {
		t.Fatal("被删节点被 410 拒绝后不得重新出现在 Agents 表中")
	}
}
