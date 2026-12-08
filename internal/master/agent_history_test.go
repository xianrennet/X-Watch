package master

import (
	"compress/gzip"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"x-watch/internal/common"
)

// TestAgentHistoryPersistAndQuery 验证节点资源历史按整分钟归并、落库与等距抽样。
func TestAgentHistoryPersistAndQuery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x-watch.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("打开数据库失败: %v", err)
	}
	defer s.Close()

	base := time.Now().Truncate(time.Minute).Add(-10 * time.Minute)
	s.Lock()
	for i := 0; i < 10; i++ {
		ts := base.Add(time.Duration(i) * time.Minute)
		si := &common.SysInfo{
			CPUPercent:    float64(i) + 0.5,
			MemTotal:      1000,
			MemUsed:       200,
			NetRxRate:     1024,
			NetTxRate:     512,
			DiskReadRate:  2048,
			DiskWriteRate: 4096,
			CPUTemp:       float64(i) + 40,
			GPUTemp:       float64(i) + 50,
			BoardTemp:     float64(i) + 35,
			DiskTemp:      float64(i) + 30,
			NetIfRate:     []common.DevRate{{Name: "eth0", A: 1024, B: 2048}},
			DiskIORate:    []common.DevRate{{Name: "sda", A: 4096, B: 8192}},
		}
		s.Data.AppendAgentSample("n1", si, ts)
		// 同一分钟内重复心跳不应再产生新记录
		s.Data.AppendAgentSample("n1", &common.SysInfo{CPUPercent: 99}, ts.Add(15*time.Second))
	}
	s.Unlock()
	if err := s.flush(); err != nil {
		t.Fatalf("落盘失败: %v", err)
	}

	points, err := s.QueryAgentSamples("n1", 0, 0, 0)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if len(points) != 10 {
		t.Fatalf("采样数不符: got %d, want 10", len(points))
	}
	if points[0].CPU != 0.5 || points[0].Mem != 20 || points[0].DiskWrite != 4096 ||
		points[0].CPUTemp != 40 || points[0].GPUTemp != 50 ||
		points[0].BoardTemp != 35 || points[0].DiskTemp != 30 {
		t.Fatalf("首条采样内容不符: %+v", points[0])
	}
	if len(points[0].NetIfs) != 1 || points[0].NetIfs[0].Name != "eth0" || points[0].NetIfs[0].B != 2048 ||
		len(points[0].Disks) != 1 || points[0].Disks[0].Name != "sda" || points[0].Disks[0].A != 4096 {
		t.Fatalf("分设备采样内容不符: %+v", points[0])
	}
	if points[9].CPU != 9.5 {
		t.Fatalf("末条采样内容不符: %+v", points[9])
	}

	picked, err := s.QueryAgentSamples("n1", 0, 0, 3)
	if err != nil {
		t.Fatalf("抽样查询失败: %v", err)
	}
	if len(picked) != 3 || picked[0].CPU != 0.5 || picked[2].CPU != 9.5 {
		t.Fatalf("抽样结果不符: %+v", picked)
	}
}

// TestAgentHistoryRetention 验证节点历史与拨测数据使用同一保留时长。
func TestAgentHistoryRetention(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x-watch.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("打开数据库失败: %v", err)
	}
	defer s.Close()

	now := time.Now()
	s.Lock()
	s.Data.Settings.RetentionDays = 1
	s.Data.AppendAgentSample("n1", &common.SysInfo{CPUPercent: 10}, now.Add(-72*time.Hour))
	s.Data.AppendAgentSample("n1", &common.SysInfo{CPUPercent: 20}, now.Add(-1*time.Hour))
	s.Data.ApplyRetention()
	s.Unlock()
	if err := s.flush(); err != nil {
		t.Fatalf("落盘失败: %v", err)
	}

	points, err := s.QueryAgentSamples("n1", 0, 0, 0)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if len(points) != 1 || points[0].CPU != 20 {
		t.Fatalf("保留清理结果不符: %+v", points)
	}
}

// TestAgentHistoryAPI 验证历史查询接口的响应结构。
func TestAgentHistoryAPI(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x-watch.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("打开数据库失败: %v", err)
	}
	defer s.Close()

	s.Lock()
	s.Data.Settings.RetentionDays = 7
	s.Data.AppendAgentSample("n1", &common.SysInfo{CPUPercent: 12.5, MemTotal: 100, MemUsed: 25}, time.Now().Truncate(time.Minute))
	s.Unlock()
	if err := s.flush(); err != nil {
		t.Fatalf("落盘失败: %v", err)
	}

	srv := &Server{store: s}
	rec := httptest.NewRecorder()
	srv.handleAgentHistory(rec, httptest.NewRequest("GET", "/api/v1/agent-history?agent_id=n1", nil))
	if rec.Code != 200 {
		t.Fatalf("HTTP 状态不符: %d %s", rec.Code, rec.Body.String())
	}
	var got struct {
		Samples      []common.AgentSample `json:"samples"`
		RetentionDay int                  `json:"retention_days"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("响应解析失败: %v", err)
	}
	if len(got.Samples) != 1 || got.Samples[0].CPU != 12.5 || got.RetentionDay != 7 {
		t.Fatalf("响应内容不符: %+v", got)
	}
}

// TestAgentHistoryPrunesVanishedIfs 回归：以最新样本为准裁剪历史分设备序列——
// Agent 升级剔除虚拟网卡后，旧样本遗留的「网卡-XXXXXXXX」不再返回，图例立即干净。
func TestAgentHistoryPrunesVanishedIfs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x-watch.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	base := time.Now().Truncate(time.Minute)
	s.Lock()
	// 旧样本：物理网卡 eth0 + 虚拟网卡 网卡-185AC693
	s.Data.AppendAgentSample("n1", &common.SysInfo{
		CPUPercent: 10,
		NetIfRate:  []common.DevRate{{Name: "eth0", A: 1, B: 2}, {Name: "网卡-185AC693", A: 0, B: 0}},
		DiskIORate: []common.DevRate{{Name: "sda", A: 3, B: 4}, {Name: "sdb", A: 5, B: 6}},
	}, base)
	// 最新样本：虚拟网卡与 sdb 已消失
	s.Data.AppendAgentSample("n1", &common.SysInfo{
		CPUPercent: 20,
		NetIfRate:  []common.DevRate{{Name: "eth0", A: 7, B: 8}},
		DiskIORate: []common.DevRate{{Name: "sda", A: 9, B: 10}},
	}, base.Add(time.Minute))
	s.Unlock()
	if err := s.flush(); err != nil {
		t.Fatal(err)
	}

	srv := &Server{store: s}
	rec := httptest.NewRecorder()
	srv.handleAgentHistory(rec, httptest.NewRequest("GET", "/api/v1/agent-history?agent_id=n1", nil))
	if rec.Code != 200 {
		t.Fatalf("HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var got struct {
		Samples []common.AgentSample `json:"samples"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Samples) != 2 {
		t.Fatalf("采样数不符: %d", len(got.Samples))
	}
	for _, p := range got.Samples {
		for _, v := range p.NetIfs {
			if v.Name == "网卡-185AC693" {
				t.Fatalf("虚拟网卡应从历史中裁剪: %+v", p.NetIfs)
			}
		}
		for _, v := range p.Disks {
			if v.Name == "sdb" {
				t.Fatalf("已消失的磁盘应从历史中裁剪: %+v", p.Disks)
			}
		}
	}
	if len(got.Samples[0].NetIfs) != 1 || got.Samples[0].NetIfs[0].Name != "eth0" {
		t.Fatalf("物理网卡 eth0 应保留: %+v", got.Samples[0].NetIfs)
	}
	if len(got.Samples[1].NetIfs) != 1 || got.Samples[1].NetIfs[0].A != 7 {
		t.Fatalf("最新样本内容不符: %+v", got.Samples[1].NetIfs)
	}
}

// TestAgentHistoryGzip 历史采样数据较大，支持 gzip 可显著缩短加载时间。
func TestAgentHistoryGzip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x-watch.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Lock()
	s.Data.AppendAgentSample("n1", &common.SysInfo{CPUPercent: 42}, time.Now().Truncate(time.Minute))
	s.Unlock()
	if err := s.flush(); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest("GET", "/api/v1/agent-history?agent_id=n1", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	(&Server{store: s}).handleAgentHistory(rec, req)
	if rec.Code != 200 || rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("未返回 gzip 响应: code=%d enc=%q", rec.Code, rec.Header().Get("Content-Encoding"))
	}
	gz, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	var got struct {
		Samples []common.AgentSample `json:"samples"`
	}
	if err := json.NewDecoder(gz).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if len(got.Samples) != 1 || got.Samples[0].CPU != 42 {
		t.Fatalf("gzip 响应内容不符: %+v", got)
	}
}
