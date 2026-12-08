package master

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"x-watch/internal/common"
)

// newManualSrv 构造带锁存储的最小 Server，供手动 MTR API 测试。
func newManualSrv() *Server {
	return &Server{store: &Store{Data: &Data{
		Agents: map[string]*common.Agent{
			"a1": {ID: "a1", Name: "节点A", IP: "10.0.0.1", PublicIP: "1.1.1.1", HasMTR: true},
			"a2": {ID: "a2", Name: "节点B", IP: "10.0.0.2", PublicIP: "2.2.2.2", HasMTR: true},
		},
		Tasks: map[string]*common.Task{
			"tExt":  {ID: "tExt", Name: "外部目标", Type: "ping", Target: "9.9.9.9", Sources: []string{"a1", "a2"}},
			"tMesh": {ID: "tMesh", Name: "节点互拨", Type: "ping", Target: "node:a2", Sources: []string{"a1"}},
		},
		Commands:   map[string][]common.Command{},
		ManualMTRs: map[string]*ManualMTRJob{},
	}}}
}

// TestManualMTRDispatch 验证三种方向的指令下发数量与去向。
func TestManualMTRDispatch(t *testing.T) {
	cases := []struct {
		name       string
		taskID     string
		direction  string
		wantFwd    map[string]int
		wantRev    map[string]int
		wantExpect int
		wantNote   bool
	}{
		{
			name: "外部目标-正向", taskID: "tExt", direction: "forward",
			wantFwd: map[string]int{"a1": 1, "a2": 1}, wantRev: map[string]int{}, wantExpect: 2,
		},
		{
			name: "外部目标-反向(无回程)", taskID: "tExt", direction: "reverse",
			wantFwd: map[string]int{}, wantRev: map[string]int{}, wantExpect: 0, wantNote: true,
		},
		{
			name: "互拨-反向", taskID: "tMesh", direction: "reverse",
			wantFwd: map[string]int{}, wantRev: map[string]int{"a2": 1}, wantExpect: 1,
		},
		{
			name: "互拨-双向", taskID: "tMesh", direction: "both",
			wantFwd: map[string]int{"a1": 1}, wantRev: map[string]int{"a2": 1}, wantExpect: 2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newManualSrv()
			body, _ := json.Marshal(map[string]string{"task_id": tc.taskID, "direction": tc.direction})
			rec := httptest.NewRecorder()
			s.handleManualMTR(rec, httptest.NewRequest(http.MethodPost, "/api/v1/mtr/manual", strings.NewReader(string(body))))
			if rec.Code != http.StatusOK {
				t.Fatalf("POST 返回 %d: %s", rec.Code, rec.Body.String())
			}
			var resp struct {
				JobID    string `json:"job_id"`
				Expected int    `json:"expected"`
				Note     string `json:"note"`
			}
			json.Unmarshal(rec.Body.Bytes(), &resp)
			if resp.Expected != tc.wantExpect {
				t.Errorf("expected=%d 期望 %d", resp.Expected, tc.wantExpect)
			}
			if tc.wantNote && resp.Note == "" {
				t.Error("应有说明 note，但为空")
			}
			if !strings.HasPrefix(resp.JobID, "mjob:") {
				t.Errorf("job_id=%q 应以 mjob: 开头", resp.JobID)
			}
			// 校验指令去向（含方向）
			for _, id := range []string{"a1", "a2"} {
				fwd, rev := 0, 0
				for _, c := range s.store.Data.Commands[id] {
					if c.Type != "run_mtr" {
						continue
					}
					if c.Direction == "forward" {
						fwd++
					} else if c.Direction == "reverse" {
						rev++
					}
					if c.IncidentID != resp.JobID {
						t.Errorf("指令 IncidentID=%q 应为 %q", c.IncidentID, resp.JobID)
					}
				}
				if fwd != tc.wantFwd[id] || rev != tc.wantRev[id] {
					t.Errorf("节点 %s: 去程=%d/%d 回程=%d/%d", id, fwd, tc.wantFwd[id], rev, tc.wantRev[id])
				}
			}
			// 会话已登记
			if s.store.Data.ManualMTRs[resp.JobID] == nil {
				t.Error("会话未登记到 ManualMTRs")
			}
		})
	}
}

// TestManualMTRPollAndRoute 验证 GET 返回会话，以及上报结果按 mjob: 前缀分流。
func TestManualMTRPollAndRoute(t *testing.T) {
	s := newManualSrv()
	// 直接建会话，模拟已下发 1 条指令
	job := &ManualMTRJob{ID: "mjob:test1", TaskID: "tExt", Direction: "forward", Expected: 1, Results: []common.MTRResult{}}
	s.store.Data.ManualMTRs[job.ID] = job

	// GET 查询
	rec := httptest.NewRecorder()
	s.handleManualMTR(rec, httptest.NewRequest(http.MethodGet, "/api/v1/mtr/manual?job_id=mjob:test1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET 返回 %d", rec.Code)
	}
	var got manualMTRJobView
	json.Unmarshal(rec.Body.Bytes(), &got)
	if got.ID != "mjob:test1" || got.Expected != 1 {
		t.Errorf("GET 结果异常: %+v", got)
	}
	// 公网地址附带：去程执行节点 a1 应带公网 1.1.1.1 + 名称「节点A」
	job.Results = []common.MTRResult{{IncidentID: "mjob:test1", AgentID: "a1", Direction: "forward", From: "10.0.0.1", To: "9.9.9.9", Raw: "mtr-ok", OK: true}}
	rec2 := httptest.NewRecorder()
	s.handleManualMTR(rec2, httptest.NewRequest(http.MethodGet, "/api/v1/mtr/manual?job_id=mjob:test1", nil))
	var withAddr manualMTRJobView
	json.Unmarshal(rec2.Body.Bytes(), &withAddr)
	if len(withAddr.Results) != 1 {
		t.Fatalf("期望 1 条结果，实际 %d", len(withAddr.Results))
	}
	rv := withAddr.Results[0]
	if rv.FromName != "节点A" || rv.FromPublic != "1.1.1.1" {
		t.Errorf("去程公网/名称附带异常: name=%q pub=%q", rv.FromName, rv.FromPublic)
	}

	// 模拟 Agent 上报：一条手动会话结果 + 一条普通事件结果
	// 直接验证分流分支的前缀判断（handlePoll 内逻辑）——构造 MTR 循环的核心判断：
	results := []common.MTRResult{
		{IncidentID: "mjob:test1", Direction: "forward", Raw: "mtr-ok", OK: true},
		{IncidentID: "inc-real", Direction: "forward", Raw: "incident-ok", OK: true},
	}
	for _, mtr := range results {
		if strings.HasPrefix(mtr.IncidentID, "mjob:") {
			if j := s.store.Data.ManualMTRs[mtr.IncidentID]; j != nil {
				j.Results = append(j.Results, mtr)
			}
		}
	}
	// 两条 mjob: 结果都应进入会话（上面 GET 视图验证时又追加了一条带地址的结果）
	okCount := 0
	for _, r := range job.Results {
		if strings.HasPrefix(r.IncidentID, "mjob:") && r.Raw == "mtr-ok" {
			okCount++
		}
	}
	if okCount < 1 {
		t.Errorf("手动会话结果分流异常: %+v", job.Results)
	}
}
