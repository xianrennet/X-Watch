package master

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"x-watch/internal/common"
)

// TestResolvedIPPassThrough 回归：Agent 上报的本节点实际探测 IP（resolved_ip）
// 必须经 overview 的 probes / history 与 task-history 完整透传给前端，
// 这样 CDN 域名在不同节点解析到不同 IP 时，界面按「任务 + 节点」展示正确地址。
func TestResolvedIPPassThrough(t *testing.T) {
	data := &Data{
		Agents: map[string]*common.Agent{"a1": {ID: "a1", Name: "节点A"}},
		Tasks: map[string]*common.Task{
			"t1": {ID: "t1", Name: "百度HTTP", Type: "http", Target: "https://www.baidu.com", Sources: []string{"a1"}},
			"t2": {ID: "t2", Name: "百度DNS", Type: "dns", Target: "www.baidu.com", Sources: []string{"a1"}},
		},
		Results: map[string][]common.ProbeResult{
			"t1|a1": {
				{TaskID: "t1", AgentID: "a1", OK: true, TS: time.Now().Add(-2 * time.Minute), ResolvedIP: "1.1.1.1"},
				{TaskID: "t1", AgentID: "a1", OK: true, TS: time.Now(), ResolvedIP: "39.156.66.10, 110.242.68.3"},
			},
			"t2|a1": {
				{TaskID: "t2", AgentID: "a1", OK: true, TS: time.Now(), ResolvedIP: "110.242.68.4"},
			},
		},
		FailStates: map[string]*FailState{},
	}
	s := &Server{store: &Store{Data: data}, cfg: &Config{AdminUser: "admin"}}

	// overview：最新状态与历史采样点都带 resolved_ip
	rec := httptest.NewRecorder()
	s.handleOverview(rec, httptest.NewRequest(http.MethodGet, "/api/v1/overview", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("overview 返回 %d，期望 200", rec.Code)
	}
	var ov struct {
		Tasks []struct {
			ID     string `json:"id"`
			Probes []struct {
				ResolvedIP string `json:"resolved_ip"`
			} `json:"probes"`
			History map[string][]struct {
				ResolvedIP string `json:"resolved_ip"`
			} `json:"history"`
		} `json:"tasks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &ov); err != nil {
		t.Fatalf("overview JSON 解析失败: %v", err)
	}
	want := map[string]string{"t1": "39.156.66.10, 110.242.68.3", "t2": "110.242.68.4"}
	for _, tv := range ov.Tasks {
		exp, ok := want[tv.ID]
		if !ok {
			continue
		}
		if len(tv.Probes) != 1 || tv.Probes[0].ResolvedIP != exp {
			t.Errorf("任务 %s probes.resolved_ip=%v，期望 %q", tv.ID, tv.Probes, exp)
		}
		pts := tv.History["a1"]
		if len(pts) == 0 || pts[len(pts)-1].ResolvedIP != exp {
			t.Errorf("任务 %s history.resolved_ip 缺失最新值，期望 %q", tv.ID, exp)
		}
	}

	// task-history：大图弹窗的完整历史同样按采样携带 resolved_ip
	rec2 := httptest.NewRecorder()
	s.handleTaskHistory(rec2, httptest.NewRequest(http.MethodGet, "/api/v1/task-history?task_id=t1&agent_id=a1", nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("task-history 返回 %d，期望 200", rec2.Code)
	}
	var hist struct {
		Points []struct {
			ResolvedIP string `json:"resolved_ip"`
		} `json:"points"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &hist); err != nil {
		t.Fatalf("task-history JSON 解析失败: %v", err)
	}
	if len(hist.Points) != 2 {
		t.Fatalf("历史点数 %d，期望 2", len(hist.Points))
	}
	if hist.Points[0].ResolvedIP != "1.1.1.1" || hist.Points[1].ResolvedIP != want["t1"] {
		t.Errorf("task-history resolved_ip 透传错误: %+v", hist.Points)
	}
}

// TestResolvedIPFallback 最新一条缺失 resolved_ip（旧版 Agent）时回溯最近一条有效值。
func TestResolvedIPFallback(t *testing.T) {
	data := &Data{
		Agents: map[string]*common.Agent{"a1": {ID: "a1"}},
		Tasks: map[string]*common.Task{
			"t1": {ID: "t1", Type: "http", Target: "https://example.com", Sources: []string{"a1"}},
		},
		Results: map[string][]common.ProbeResult{
			"t1|a1": {
				{TaskID: "t1", AgentID: "a1", OK: true, TS: time.Now().Add(-time.Minute), ResolvedIP: "93.184.216.34"},
				{TaskID: "t1", AgentID: "a1", OK: true, TS: time.Now()},
			},
		},
		FailStates: map[string]*FailState{},
	}
	s := &Server{store: &Store{Data: data}, cfg: &Config{}}
	rec := httptest.NewRecorder()
	s.handleOverview(rec, httptest.NewRequest(http.MethodGet, "/api/v1/overview", nil))
	var ov struct {
		Tasks []struct {
			Probes []struct {
				ResolvedIP string `json:"resolved_ip"`
			} `json:"probes"`
		} `json:"tasks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &ov); err != nil {
		t.Fatalf("overview JSON 解析失败: %v", err)
	}
	if len(ov.Tasks) != 1 || len(ov.Tasks[0].Probes) != 1 || ov.Tasks[0].Probes[0].ResolvedIP != "93.184.216.34" {
		t.Errorf("旧版结果缺失时应回溯最近有效 IP，实际 %+v", ov.Tasks)
	}
}

// benchmarkOverviewData 构造「任务多 + 每个节点历史长」的典型负载：
// 120 个任务 × 4 个节点 × 720 条历史 = 34.5 万条采样，用来回归总览接口耗时。
func benchmarkOverviewData(taskN, agentN, histN int) (*Data, []string) {
	agents := map[string]*common.Agent{}
	srcs := make([]string, 0, agentN)
	for j := 0; j < agentN; j++ {
		id := fmt.Sprintf("a%d", j)
		srcs = append(srcs, id)
		agents[id] = &common.Agent{ID: id, Name: "节点" + id, IP: fmt.Sprintf("10.0.0.%d", j+1)}
	}
	tasks := map[string]*common.Task{}
	results := map[string][]common.ProbeResult{}
	for i := 0; i < taskN; i++ {
		tid := fmt.Sprintf("t%d", i)
		tasks[tid] = &common.Task{ID: tid, Name: "任务" + tid, Type: "ping", Target: "1.1.1.1", Sources: append([]string(nil), srcs...)}
		for _, aid := range srcs {
			rs := make([]common.ProbeResult, histN)
			for k := range rs {
				rs[k] = common.ProbeResult{TaskID: tid, AgentID: aid, OK: true, AvgMs: 12.5,
					TS: time.UnixMilli(int64(1700000000000 + k*60000)), ResolvedIP: "1.1.1.1"}
			}
			results[tid+"|"+aid] = rs
		}
	}
	return &Data{Agents: agents, Tasks: tasks, Results: results,
		FailStates: map[string]*FailState{}, Removed: map[string]int64{}}, srcs
}

// TestLoginPageVersion 登录页版本号由主控注入，升级后不再停留在硬编码的旧版本。
func TestLoginPageVersion(t *testing.T) {
	page := `<html><body><div class="author">© <span id="loginVer">v{{VERSION}}</span></div></body></html>`
	s := &Server{ui: fstest.MapFS{"login.html": &fstest.MapFile{Data: []byte(page)}}, cfg: &Config{}}
	rec := httptest.NewRecorder()
	s.handleLoginPage(rec, httptest.NewRequest(http.MethodGet, "/login", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("登录页返回 %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "v"+common.Version) || strings.Contains(body, "{{VERSION}}") {
		t.Fatalf("登录页版本号未正确注入: %s", body)
	}
}

// TestOverviewGzipAndHistoryLimit 总览只带最近 overviewHist 条历史，且支持 gzip 压缩传输。
func TestOverviewGzipAndHistoryLimit(t *testing.T) {
	const histN = 120
	data, _ := benchmarkOverviewData(2, 1, histN)
	s := &Server{store: &Store{Data: data}, cfg: &Config{}}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/overview", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	s.handleOverview(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("未启用 gzip: code=%d encoding=%q", rec.Code, rec.Header().Get("Content-Encoding"))
	}
	gz, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("gzip 头解析失败: %v", err)
	}
	plain, err := io.ReadAll(gz)
	if err != nil {
		t.Fatalf("gzip 解压失败: %v", err)
	}
	var ov struct {
		Tasks []struct {
			History map[string][]struct {
				TS int64 `json:"ts"`
			} `json:"history"`
		} `json:"tasks"`
	}
	if err := json.Unmarshal(plain, &ov); err != nil {
		t.Fatalf("JSON 解析失败: %v", err)
	}
	for i, tv := range ov.Tasks {
		pts := tv.History["a0"]
		if len(pts) != overviewHist {
			t.Fatalf("任务 %d 历史点数 %d，期望 %d", i, len(pts), overviewHist)
		}
		want := time.UnixMilli(int64(1700000000000 + (histN-1)*60000)).UnixMilli()
		if pts[len(pts)-1].TS != want {
			t.Fatalf("历史最后一点时间戳 %d，期望最新采样 %d", pts[len(pts)-1].TS, want)
		}
	}
	if rec.Body.Len() > len(plain)*3/4 {
		t.Fatalf("gzip 压缩效果异常：压缩后 %d 字节，原文 %d 字节", rec.Body.Len(), len(plain))
	}
}

func BenchmarkOverviewLarge(b *testing.B) {
	data, _ := benchmarkOverviewData(120, 4, 720)
	s := &Server{store: &Store{Data: data}, cfg: &Config{}}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/overview", nil)
	b.ReportAllocs()
	b.ResetTimer()
	var size int
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		s.handleOverview(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("overview 返回 %d", rec.Code)
		}
		size = rec.Body.Len()
	}
	b.SetBytes(int64(size))
}

func BenchmarkOverviewLargeGzip(b *testing.B) {
	data, _ := benchmarkOverviewData(120, 4, 720)
	s := &Server{store: &Store{Data: data}, cfg: &Config{}}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/overview", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	b.ReportAllocs()
	b.ResetTimer()
	var size int
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		s.handleOverview(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("overview 返回 %d", rec.Code)
		}
		size = rec.Body.Len()
	}
	b.SetBytes(int64(size))
}
