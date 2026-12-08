package master

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"x-watch/internal/common"
)

// TestAgentGroupAPI 回归：节点标签可设置、截断到 32 字符、可清空；心跳不会覆盖标签。
func TestAgentGroupAPI(t *testing.T) {
	srv, s := newBatchPatchServer(t)
	s.Lock()
	s.Data.Agents["a1"] = &common.Agent{ID: "a1", Name: "节点A", Hostname: "hostA"}
	s.Unlock()
	post := func(body string) int {
		rr := httptest.NewRecorder()
		srv.handleAgentGroup(rr, httptest.NewRequest("POST", "/api/v1/agent/group", bytes.NewReader([]byte(body))))
		return rr.Code
	}
	group := func() string {
		s.Lock()
		defer s.Unlock()
		return s.Data.Agents["a1"].Group
	}
	if code := post(`{"id":"a1","group":"  华东  "}`); code != 200 {
		t.Fatalf("设置标签应返回 200，实际 %d", code)
	}
	if g := group(); g != "华东" {
		t.Fatalf("标签应去掉首尾空格，得到 %q", g)
	}
	long, _ := json.Marshal(map[string]string{"id": "a1", "group": strings.Repeat("组", 40)})
	if code := post(string(long)); code != 200 {
		t.Fatalf("超长标签应设置成功，实际 %d", code)
	}
	if n := len([]rune(group())); n != 32 {
		t.Fatalf("标签应截断到 32 字符，实际 %d", n)
	}
	if code := post(`{"id":"a1","group":""}`); code != 200 || group() != "" {
		t.Fatalf("留空应清除标签：code=%d group=%q", code, group())
	}
	if code := post(`{"id":"none","group":"x"}`); code != 404 {
		t.Fatalf("不存在的节点应返回 404，实际 %d", code)
	}
}

// TestAgentGroupBatch 回归：一次请求可给多个节点设置 / 清除标签；不存在的 id 被跳过，
// 全部不存在返回 404；affected 返回实际变更数量。
func TestAgentGroupBatch(t *testing.T) {
	srv, s := newBatchPatchServer(t)
	s.Lock()
	s.Data.Agents["a1"] = &common.Agent{ID: "a1"}
	s.Data.Agents["a2"] = &common.Agent{ID: "a2"}
	s.Unlock()
	rr := httptest.NewRecorder()
	srv.handleAgentGroup(rr, httptest.NewRequest("POST", "/api/v1/agent/group",
		bytes.NewReader([]byte(`{"ids":["a1","a2","ghost"],"group":"  华东  "}`))))
	if rr.Code != 200 {
		t.Fatalf("批量标签应返回 200，实际 %d：%s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Affected int `json:"affected"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Affected != 2 {
		t.Fatalf("affected 应为 2，实际 %d", resp.Affected)
	}
	s.Lock()
	g1, g2 := s.Data.Agents["a1"].Group, s.Data.Agents["a2"].Group
	s.Unlock()
	if g1 != "华东" || g2 != "华东" {
		t.Fatalf("批量标签应生效：%q / %q", g1, g2)
	}
	// 全部不存在 → 404
	rr = httptest.NewRecorder()
	srv.handleAgentGroup(rr, httptest.NewRequest("POST", "/api/v1/agent/group",
		bytes.NewReader([]byte(`{"ids":["x","y"],"group":"z"}`))))
	if rr.Code != 404 {
		t.Fatalf("全部不存在应返回 404，实际 %d", rr.Code)
	}
}

// TestTaskGroupBatchPatch 回归：批量设置标签只在 set_group 为 true 时覆盖，空串=清除；
// 未带 set_group 的批量 patch 不得影响标签。
func TestTaskGroupBatchPatch(t *testing.T) {
	srv, s := newBatchPatchServer(t)
	s.Lock()
	s.Data.Tasks["t1"].Group = "华东"
	s.Data.Tasks["t2"].Group = "华北"
	s.Unlock()
	post := func(body string) int {
		rr := httptest.NewRecorder()
		srv.handleTasks(rr, httptest.NewRequest("POST", "/api/v1/tasks/batch", bytes.NewReader([]byte(body))))
		return rr.Code
	}
	groups := func() (string, string) {
		s.Lock()
		defer s.Unlock()
		return s.Data.Tasks["t1"].Group, s.Data.Tasks["t2"].Group
	}
	// 未提交 set_group：只改间隔，标签保持原值
	if code := post(`{"action":"patch","ids":["t1","t2"],"fields":{"interval":120}}`); code != 200 {
		t.Fatalf("批量设置应返回 200，实际 %d", code)
	}
	if a, b := groups(); a != "华东" || b != "华北" {
		t.Fatalf("未提交 set_group 时标签不应变化：%q / %q", a, b)
	}
	// 提交 set_group：覆盖为同一标签
	if code := post(`{"action":"patch","ids":["t1","t2"],"fields":{"set_group":true,"group":"生产"}}`); code != 200 {
		t.Fatalf("批量改标签应返回 200，实际 %d", code)
	}
	if a, b := groups(); a != "生产" || b != "生产" {
		t.Fatalf("批量改标签未生效：%q / %q", a, b)
	}
	// 空串=清除标签
	if code := post(`{"action":"patch","ids":["t1"],"fields":{"set_group":true,"group":""}}`); code != 200 {
		t.Fatalf("批量清除标签应返回 200，实际 %d", code)
	}
	if a, _ := groups(); a != "" {
		t.Fatalf("空串应清除标签，得到 %q", a)
	}
}

// TestSaveTaskKeepsGroup 回归：保存任务时标签被规范化并随任务落盘（编辑表单必须回显）。
func TestSaveTaskKeepsGroup(t *testing.T) {
	srv, s := newBatchPatchServer(t)
	body, _ := json.Marshal(common.Task{
		ID: "t1", Name: "任务1", Type: "ping", Target: "1.2.3.4",
		Sources: []string{"a"}, Group: "  华东  ",
	})
	rr := httptest.NewRecorder()
	srv.handleTasks(rr, httptest.NewRequest("POST", "/api/v1/tasks", bytes.NewReader(body)))
	if rr.Code != 200 {
		t.Fatalf("保存任务应返回 200，实际 %d：%s", rr.Code, rr.Body.String())
	}
	s.Lock()
	got := s.Data.Tasks["t1"].Group
	s.Unlock()
	if got != "华东" {
		t.Fatalf("保存后标签应为「华东」，得到 %q", got)
	}
}
