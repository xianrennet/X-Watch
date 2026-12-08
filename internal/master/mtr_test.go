package master

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"x-watch/internal/common"
)

// TestPushIncidentMTRPingOnly 回归：只有 ICMP Ping 任务在故障触发时采集双向 MTR，
// TCP / HTTP / DNS 任务不下发任何 run_mtr 指令，也不产生「采集中」状态。
func TestPushIncidentMTRPingOnly(t *testing.T) {
	newData := func() *Data {
		return &Data{
			Agents: map[string]*common.Agent{
				"a1": {ID: "a1", IP: "10.0.0.1", HasMTR: true},
				"a2": {ID: "a2", IP: "10.0.0.2", HasMTR: true},
			},
			Commands: map[string][]common.Command{},
		}
	}
	src := &common.Agent{ID: "a1", IP: "10.0.0.1", HasMTR: true}
	inc := &common.Incident{ID: "inc1"}

	// 外部目标：Ping 只下发去程，其余类型一条都不下发
	for _, tc := range []struct {
		typ  string
		want int
	}{
		{"ping", 1},
		{"tcp", 0},
		{"http", 0},
		{"dns", 0},
	} {
		d := newData()
		task := &common.Task{ID: "t1", Type: tc.typ, Target: "9.9.9.9"}
		pushIncidentMTR(d, task, src, "9.9.9.9", inc)
		if got := len(d.Commands["a1"]); got != tc.want {
			t.Errorf("type=%s 外部目标: 下发 %d 条指令，期望 %d 条", tc.typ, got, tc.want)
		}
	}

	// 节点互拨：Ping 下发去程 + 回程，非 Ping 两条都不下发
	for _, tc := range []struct {
		typ         string
		wantForward int
		wantReverse int
	}{
		{"ping", 1, 1},
		{"http", 0, 0},
	} {
		d := newData()
		task := &common.Task{ID: "t2", Type: tc.typ, Target: "node:a2"}
		pushIncidentMTR(d, task, src, "10.0.0.2", inc)
		if got := len(d.Commands["a1"]); got != tc.wantForward {
			t.Errorf("type=%s 互拨去程: 下发 %d 条，期望 %d 条", tc.typ, got, tc.wantForward)
		}
		if got := len(d.Commands["a2"]); got != tc.wantReverse {
			t.Errorf("type=%s 互拨回程: 下发 %d 条，期望 %d 条", tc.typ, got, tc.wantReverse)
		}
	}

	// 空任务不应 panic，也不下发
	d := newData()
	pushIncidentMTR(d, nil, src, "9.9.9.9", inc)
	if got := len(d.Commands["a1"]); got != 0 {
		t.Errorf("nil task 下发 %d 条指令，期望 0 条", got)
	}
}

// TestIncidentsMTRApplicable 回归：事件接口输出 mtr_applicable，非 Ping 任务为 false
// （前端据此把去程 / 回程两列显示成「无数据」），任务已删除的历史事件保持 true。
func TestIncidentsMTRApplicable(t *testing.T) {
	data := &Data{
		Agents: map[string]*common.Agent{"a1": {ID: "a1", Name: "节点A"}},
		Tasks: map[string]*common.Task{
			"tPing": {ID: "tPing", Name: "互拨Ping", Type: "ping", Target: "node:a2"},
			"tHTTP": {ID: "tHTTP", Name: "站点HTTP", Type: "http", Target: "https://example.com"},
		},
		Incidents: []*common.Incident{
			{ID: "incPing", TaskID: "tPing", AgentID: "a1"},
			{ID: "incHTTP", TaskID: "tHTTP", AgentID: "a1"},
			{ID: "incOld", TaskID: "deleted", AgentID: "a1"},
		},
	}
	s := &Server{store: &Store{Data: data}}
	rec := httptest.NewRecorder()
	s.handleIncidents(rec, httptest.NewRequest(http.MethodGet, "/api/v1/incidents", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("事件接口返回 %d，期望 200", rec.Code)
	}
	var out []struct {
		ID              string `json:"id"`
		MTRApplicable   bool   `json:"mtr_applicable"`
		ReverseExpected bool   `json:"reverse_expected"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("事件接口 JSON 解析失败: %v", err)
	}
	want := map[string]bool{"incPing": true, "incHTTP": false, "incOld": true}
	if len(out) != len(want) {
		t.Fatalf("事件数 %d，期望 %d", len(out), len(want))
	}
	for _, v := range out {
		expected, ok := want[v.ID]
		if !ok {
			t.Errorf("意外事件 %s", v.ID)
			continue
		}
		if v.MTRApplicable != expected {
			t.Errorf("事件 %s mtr_applicable=%v，期望 %v", v.ID, v.MTRApplicable, expected)
		}
		wantReverse := v.ID == "incPing"
		if v.ReverseExpected != wantReverse {
			t.Errorf("事件 %s reverse_expected=%v，期望 %v", v.ID, v.ReverseExpected, wantReverse)
		}
	}
}
