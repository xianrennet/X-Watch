package master

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"x-watch/internal/common"
)

// newBatchPatchServer 构造批量设置测试环境：两个任务 + 全局默认间隔/失败次数。
func newBatchPatchServer(t *testing.T) (*Server, *Store) {
	t.Helper()
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "x-watch.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	s.Lock()
	s.Data.Tasks["t1"] = &common.Task{ID: "t1", Name: "任务1", Type: "ping", Target: "1.2.3.4",
		Sources: []string{"a"}, IntervalSec: 60, FailThreshold: 3, SuccessThreshold: 2,
		LatencyMs: 5000, SSLWarnDays: 30, LossThreshold: 100}
	s.Data.Tasks["t2"] = &common.Task{ID: "t2", Name: "任务2", Type: "http", Target: "https://a.com",
		Sources: []string{"a"}, IntervalSec: 60, FailThreshold: 3, SuccessThreshold: 2}
	s.Data.Settings.DefaultInterval = 10
	s.Data.Settings.DefaultFail = 5
	s.Unlock()
	return &Server{store: s, cfg: &Config{}}, s
}

// TestBatchPatchTasks 回归：批量设置（action=patch）只覆盖显式提交的字段，
// 0 值语义与单任务编辑一致；渠道走规范化（过滤非法值），缺 fields 返回 400。
func TestBatchPatchTasks(t *testing.T) {
	srv, s := newBatchPatchServer(t)
	post := func(body string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		srv.handleTasks(rr, httptest.NewRequest("POST", "/api/v1/tasks/batch", bytes.NewReader([]byte(body))))
		return rr
	}
	get := func(id string) *common.Task {
		s.Lock()
		defer s.Unlock()
		return s.Data.Tasks[id]
	}

	// 缺 fields → 400
	if rr := post(`{"action":"patch","ids":["t1","t2"]}`); rr.Code != 400 {
		t.Fatalf("patch 缺 fields 应返回 400，实际 %d", rr.Code)
	}

	// 批量设置：间隔 / 延迟 / 渠道（含非法值 bogus 应被过滤），未提交的 loss/ssl/fail/ok 不变
	rr := post(`{"action":"patch","ids":["t1","t2"],"fields":{"interval":600,"latency":3000,"set_channels":true,"channels":["wecom","bogus"]}}`)
	if rr.Code != 200 {
		t.Fatalf("批量设置应返回 200，实际 %d：%s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Affected int `json:"affected"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Affected != 2 {
		t.Fatalf("应影响 2 个任务，实际 %d", resp.Affected)
	}
	for _, id := range []string{"t1", "t2"} {
		tk := get(id)
		if tk.IntervalSec != 600 {
			t.Fatalf("%s 间隔应批量更新为 600，实际 %d", id, tk.IntervalSec)
		}
		if tk.LatencyMs != 3000 {
			t.Fatalf("%s 延迟阈值应为 3000，实际 %d", id, tk.LatencyMs)
		}
		if len(tk.AlertChannels) != 1 || tk.AlertChannels[0] != "wecom" {
			t.Fatalf("%s 渠道应规范化为 [wecom]，实际 %v", id, tk.AlertChannels)
		}
	}
	if tk := get("t1"); tk.LossThreshold != 100 || tk.SSLWarnDays != 30 || tk.FailThreshold != 3 || tk.SuccessThreshold != 2 {
		t.Fatalf("未提交字段不应被修改：loss=%d ssl=%d fail=%d ok=%d",
			tk.LossThreshold, tk.SSLWarnDays, tk.FailThreshold, tk.SuccessThreshold)
	}

	// 0 值语义：interval=0 → 全局默认 10；fail/ok=0 → 全局默认（5 / 2）；loss/ssl 负数 → 0
	if rr := post(`{"action":"patch","ids":["t1"],"fields":{"interval":0,"fail":0,"ok":0,"loss":-1,"ssl":-1}}`); rr.Code != 200 {
		t.Fatalf("0 值批量设置应返回 200，实际 %d", rr.Code)
	}
	tk := get("t1")
	if tk.IntervalSec != 10 || tk.FailThreshold != 5 || tk.SuccessThreshold != 2 || tk.LossThreshold != 0 || tk.SSLWarnDays != 0 {
		t.Fatalf("0 值语义不正确：interval=%d fail=%d ok=%d loss=%d ssl=%d",
			tk.IntervalSec, tk.FailThreshold, tk.SuccessThreshold, tk.LossThreshold, tk.SSLWarnDays)
	}

	// 渠道清空（不推送）：set_channels=true 且 channels 为空 → AlertChannels 为空切片
	if rr := post(`{"action":"patch","ids":["t1"],"fields":{"set_channels":true,"channels":[]}}`); rr.Code != 200 {
		t.Fatalf("清空渠道应返回 200，实际 %d", rr.Code)
	}
	if got := get("t1").AlertChannels; len(got) != 0 {
		t.Fatalf("渠道应被清空（不推送），实际 %v", got)
	}
}

// TestBatchPatchUI 回归：任务页工具栏提供「批量设置」入口与弹窗，前端具备提交逻辑。
func TestBatchPatchUI(t *testing.T) {
	dir := filepath.Join("..", "..", "cmd", "master", "web")
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("缺少前端文件 %s: %v", name, err)
		}
		return string(b)
	}
	html := read("tasks.html")
	for _, marker := range []string{
		`onclick="openBatchSet()"`, `id="batchSetMask"`,
		`id="bsInterval"`, `id="bsLatency"`, `id="bsLoss"`, `id="bsSSL"`, `id="bsFail"`, `id="bsOk"`,
		`id="bsSetChannels"`, `id="bsChannels"`, `id="bsCount"`,
	} {
		if !strings.Contains(html, marker) {
			t.Fatalf("tasks.html 缺少批量设置标记 %s", marker)
		}
	}
	js := read("app.js")
	for _, marker := range []string{
		`function openBatchSet`, `function saveBatchSet`, `function bsChannelsToggle`,
		`action:'patch'`, `set_channels`,
	} {
		if !strings.Contains(js, marker) {
			t.Fatalf("app.js 缺少批量设置逻辑 %s", marker)
		}
	}
	if !strings.Contains(read("common.css"), "#batchSetMask .modal{width:760px") {
		t.Fatal("common.css 缺少批量设置弹窗样式")
	}
}
