package master

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"x-watch/internal/common"
)

// v6 互拨历史事件：即使快照里是旧版误存的 v4 回程目标/节点 IP，
// 事件接口也应展示 IPv6（截图场景）。
func TestIncidentViewIPv6ShowsV6(t *testing.T) {
	src := &common.Agent{ID: "src", IP: "172.16.10.102", PublicIP: "111.18.246.93",
		IP6: "2409:8a70:2c11::1001", PublicIP6: ""}
	tgt := &common.Agent{ID: "tgt", IP6: "2409:8a70:2c11:b5e0::55d4"}
	data := &Data{
		Agents: map[string]*common.Agent{"src": src, "tgt": tgt},
		Tasks: map[string]*common.Task{
			"t6": {ID: "t6", Name: "互拨 A→B v6", Type: "ping", Target: "node:tgt",
				Sources: []string{"src"}, IPVersion: common.IPVersionIPv6},
		},
		Incidents: []*common.Incident{
			{ID: "inc1", TaskID: "t6", AgentID: "src",
				AgentIPSnap:   "172.16.10.102",                       // 旧版误存 v4
				ReverseTarget: "111.18.246.93（源节点为内网地址，已自动改用其公网出口）"}, // 旧版误存 v4
		},
	}
	s := &Server{store: &Store{Data: data}}
	rec := httptest.NewRecorder()
	s.handleIncidents(rec, httptest.NewRequest(http.MethodGet, "/api/v1/incidents", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("返回 %d", rec.Code)
	}
	var out []incidentView
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("JSON 解析失败: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("事件数 %d", len(out))
	}
	iv := out[0]
	if !strings.Contains(iv.AgentIP, ":") {
		t.Errorf("v6 事件节点地址应显示 IPv6，实际=%q", iv.AgentIP)
	}
	if !strings.Contains(iv.ReverseTarget, ":") || strings.Contains(iv.ReverseTarget, "111.18.246.93") {
		t.Errorf("v6 事件回程目标应显示 IPv6，实际=%q", iv.ReverseTarget)
	}
	if iv.IPVersion != common.IPVersionIPv6 {
		t.Errorf("事件应带 ip_version=ipv6，实际=%q", iv.IPVersion)
	}
}
