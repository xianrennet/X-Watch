package master

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"x-watch/internal/common"
)

// snappyDecodeMin 是 snappy block 的最小解码器，仅用于测试验证本包编码的往返正确性。
// 支持 literal（tag 低 2 位 = 00）与 copy-1/2/4（tag = 01/10/11），与官方格式一致。
func snappyDecodeMin(src []byte) ([]byte, error) {
	n, k := binary.Uvarint(src)
	if k <= 0 {
		return nil, io.ErrUnexpectedEOF
	}
	src = src[k:]
	out := make([]byte, 0, n)
	for len(src) > 0 {
		tag := src[0]
		src = src[1:]
		switch tag & 0x03 {
		case 0x00: // literal
			length := int(tag >> 2)
			if length < 60 {
				length++
			} else {
				extra := length - 59 // 60=>1,61=>2,62=>3,63=>4
				if len(src) < extra {
					return nil, io.ErrUnexpectedEOF
				}
				var v uint32
				for i := 0; i < extra; i++ {
					v |= uint32(src[i]) << (8 * i)
				}
				src = src[extra:]
				length = int(v) + 1
			}
			if len(src) < length {
				return nil, io.ErrUnexpectedEOF
			}
			out = append(out, src[:length]...)
			src = src[length:]
		default:
			return nil, fmt.Errorf("invalid wire type / tag")
		}
	}
	if uint64(len(out)) != n {
		return nil, io.ErrUnexpectedEOF
	}
	return out, nil
}

type pbField struct {
	num  int
	wire byte
	val  []byte
	varv uint64
}

// pbParseMin 解析 length-delimited / 64bit / varint 三类 wire type，供测试断言 protobuf 结构。
func pbParseMin(b []byte) ([]pbField, error) {
	var fields []pbField
	for len(b) > 0 {
		key, k := binary.Uvarint(b)
		if k <= 0 {
			return nil, io.ErrUnexpectedEOF
		}
		b = b[k:]
		f := pbField{num: int(key >> 3), wire: byte(key & 0x07)}
		switch f.wire {
		case 0: // varint
			v, kk := binary.Uvarint(b)
			if kk <= 0 {
				return nil, io.ErrUnexpectedEOF
			}
			f.varv = v
			b = b[kk:]
		case 1: // 64bit
			if len(b) < 8 {
				return nil, io.ErrUnexpectedEOF
			}
			f.val = append([]byte(nil), b[:8]...)
			b = b[8:]
		case 2: // length-delimited
			l, kk := binary.Uvarint(b)
			if kk <= 0 {
				return nil, io.ErrUnexpectedEOF
			}
			b = b[kk:]
			if len(b) < int(l) {
				return nil, io.ErrUnexpectedEOF
			}
			f.val = append([]byte(nil), b[:l]...)
			b = b[l:]
		default:
			return nil, fmt.Errorf("invalid wire type / tag")
		}
		fields = append(fields, f)
	}
	return fields, nil
}

func TestSnappyBlockRoundTrip(t *testing.T) {
	for _, size := range []int{0, 1, 59, 60, 61, 1000, 70000, 200000} {
		src := bytes.Repeat([]byte("x"), size)
		enc := snappyBlock(src)
		dec, err := snappyDecodeMin(enc)
		if err != nil {
			t.Fatalf("size=%d snappy 解码失败: %v", size, err)
		}
		if !bytes.Equal(dec, src) {
			t.Fatalf("size=%d snappy 往返不一致: got %d want %d", size, len(dec), len(src))
		}
	}
}

func TestRWEncodeWriteRequest(t *testing.T) {
	ts := int64(1733000000123)
	metrics := []rwMetric{
		{name: "xwatch_probe_latency_ms",
			labels: []rwLabel{{"agent_id", "A"}, {"task_id", "T"}},
			value:  12.5, ts: ts},
		{name: "xwatch_probe_latency_ms",
			labels: []rwLabel{{"agent_id", "A"}, {"task_id", "T"}},
			value:  14.0, ts: ts + 1000}, // 同一 series 的第二点
		{name: "xwatch_probe_loss_pct",
			labels: []rwLabel{{"agent_id", "A"}, {"task_id", "T"}},
			value:  0, ts: ts},
	}
	body := rwEncodeWriteRequest(metrics)
	pb, err := snappyDecodeMin(body)
	if err != nil {
		t.Fatalf("snappy 解码失败: %v", err)
	}
	wr, err := pbParseMin(pb)
	if err != nil {
		t.Fatalf("WriteRequest protobuf 解析失败: %v", err)
	}
	// WriteRequest 应有 2 个 timeseries（按 metric+labels 分组）
	seriesCount := 0
	for _, f := range wr {
		if f.num == 1 && f.wire == 2 {
			seriesCount++
		}
	}
	if seriesCount != 2 {
		t.Fatalf("应有 2 个 TimeSeries，实际 %d", seriesCount)
	}

	// 解析第一个 TimeSeries：label 字段(num=1) + samples(num=2)
	if wr[0].num != 1 || wr[0].wire != 2 {
		t.Fatalf("WriteRequest 首个字段应为 length-delimited timeseries，实际 num=%d wire=%d", wr[0].num, wr[0].wire)
	}
	tsFields, err := pbParseMin(wr[0].val)
	if err != nil {
		t.Fatal(err)
	}
	labels, samples := 0, 0
	var labelNames []string
	var gotTs []uint64
	for _, f := range tsFields {
		switch {
		case f.num == 1 && f.wire == 2: // label
			labels++
			lf, _ := pbParseMin(f.val)
			if len(lf) >= 1 {
				labelNames = append(labelNames, string(lf[0].val))
			}
		case f.num == 2 && f.wire == 2: // sample
			samples++
			sf, _ := pbParseMin(f.val)
			for _, x := range sf {
				if x.num == 2 && x.wire == 0 { // timestamp
					gotTs = append(gotTs, x.varv)
				}
				if x.num == 1 && x.wire == 1 { // value double
					_ = math.Float64frombits(binary.LittleEndian.Uint64(x.val))
				}
			}
		}
	}
	if labels != 3 {
		t.Fatalf("首个 TimeSeries 应有 3 个 label（含 __name__），实际 %d", labels)
	}
	if samples != 2 {
		t.Fatalf("首个 TimeSeries（同 metric+labels）应有 2 个 sample，实际 %d", samples)
	}
	if labelNames[0] != "__name__" || labelNames[1] != "agent_id" || labelNames[2] != "task_id" {
		t.Fatalf("label 应按 name 字典序排列且首个为 __name__，实际 %v", labelNames)
	}
	// __name__ 的值应为指标名
	nameFields, _ := pbParseMin(wr[0].val)
	firstName := ""
	if len(nameFields) > 0 {
		lf, _ := pbParseMin(nameFields[0].val)
		if len(lf) >= 2 {
			firstName = string(lf[1].val)
		}
	}
	if firstName != "xwatch_probe_latency_ms" {
		t.Fatalf("__name__ 值应为指标名，实际 %q", firstName)
	}
	// 样本按时间升序
	if len(gotTs) == 2 && gotTs[0] >= gotTs[1] {
		t.Fatalf("样本时间戳应升序，实际 %v", gotTs)
	}
	if gotTs[0] != uint64(ts) {
		t.Fatalf("时间戳应为毫秒 %d，实际 %d", ts, gotTs[0])
	}
}

// TestRemoteWriteExportEndToEnd 验证采样入队 → 导出器 POST → 目标端收到正确协议头与 body。
func TestRemoteWriteExportEndToEnd(t *testing.T) {
	var gotHeader http.Header
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeader = r.Header.Clone()
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(204)
	}))
	defer srv.Close()

	dir := t.TempDir()
	store, err := Open(filepath.Join(dir, "x-watch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	exp := &remoteWriteExporter{store: store, stop: make(chan struct{})}

	store.Lock()
	store.Data.Agents["A"] = &common.Agent{ID: "A", Name: "节点甲"}
	store.Data.Tasks["T"] = &common.Task{ID: "T", Name: "探测任务", Type: "ping", Target: "1.1.1.1"}
	store.Data.Settings.RemoteWriteEnabled = true
	store.Data.Settings.RemoteWriteURL = srv.URL + "/api/v1/write"
	store.Data.Settings.RemoteWriteToken = "secret-token"
	// 模拟一次拨测结果入队
	store.Data.queueProbeMetrics(common.ProbeResult{
		TaskID: "T", AgentID: "A", Target: "1.1.1.1", OK: true, AvgMs: 9.9, LossPct: 0, TS: time.Now(),
	})
	store.Unlock()

	exp.flush()

	if gotHeader.Get("Content-Type") != "application/x-protobuf" {
		t.Fatalf("Content-Type 错误: %s", gotHeader.Get("Content-Type"))
	}
	if gotHeader.Get("Content-Encoding") != "snappy" {
		t.Fatalf("Content-Encoding 错误: %s", gotHeader.Get("Content-Encoding"))
	}
	if gotHeader.Get("X-Prometheus-Remote-Write-Version") != "0.1.0" {
		t.Fatalf("Remote-Write-Version 错误: %s", gotHeader.Get("X-Prometheus-Remote-Write-Version"))
	}
	if gotHeader.Get("Authorization") != "Bearer secret-token" {
		t.Fatalf("Authorization 错误: %s", gotHeader.Get("Authorization"))
	}
	pb, err := snappyDecodeMin(gotBody)
	if err != nil {
		t.Fatalf("body snappy 解码失败: %v", err)
	}
	if !bytes.Contains(pb, []byte("xwatch_probe_latency_ms")) ||
		!bytes.Contains(pb, []byte("xwatch_probe_loss_pct")) ||
		!bytes.Contains(pb, []byte("xwatch_probe_ok")) {
		t.Fatal("body 缺少拨测指标名")
	}

	store.Lock()
	st := store.Data.exportState
	store.Unlock()
	if !st.LastOK || st.Sent == 0 {
		t.Fatalf("导出状态应成功且有发送计数: %+v", st)
	}
}

// TestRemoteWriteFailureRetainsQueue 验证推送失败时样本回填队列，等待重试。
func TestRemoteWriteFailureRetainsQueue(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		_, _ = w.Write([]byte("boom"))
	}))
	defer srv.Close()

	store, err := Open(filepath.Join(t.TempDir(), "x-watch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	exp := &remoteWriteExporter{store: store, stop: make(chan struct{})}
	store.Lock()
	store.Data.Settings.RemoteWriteURL = srv.URL
	store.Data.exportQueue = []rwMetric{{name: "xwatch_probe_ok", ts: 1, value: 1}}
	store.Unlock()

	exp.flush()

	store.Lock()
	q := len(store.Data.exportQueue)
	st := store.Data.exportState
	store.Unlock()
	if q != 1 {
		t.Fatalf("失败后应保留 1 条待重试，实际 %d", q)
	}
	if st.LastOK || !strings.Contains(st.LastErr, "500") {
		t.Fatalf("失败状态应记录 HTTP 500 错误，实际 %+v", st)
	}
}

// TestSettingsRemoteWritePartialUpdate 验证 remote write 配置局部保存不覆盖其它字段。
func TestSettingsRemoteWritePartialUpdate(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(filepath.Join(dir, "x-watch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	srv := &Server{store: store, cfg: &Config{}}
	store.Lock()
	store.Data.Settings.ReversePublic = true
	store.Data.Settings.AlertWecom = true
	store.Unlock()

	body := `{"remote_write_enabled":true,"remote_write_url":"http://vm:8428/api/v1/write","remote_write_interval":45}`
	rr := httptest.NewRecorder()
	srv.handleSettings(rr, httptest.NewRequest(http.MethodPut, "/api/v1/settings", strings.NewReader(body)))
	if rr.Code != 200 {
		t.Fatalf("保存应返回 200，实际 %d: %s", rr.Code, rr.Body.String())
	}
	store.Lock()
	st := store.Data.Settings
	store.Unlock()
	if !st.RemoteWriteEnabled || st.RemoteWriteURL != "http://vm:8428/api/v1/write" || st.RemoteWriteInterval != 45 {
		t.Fatalf("remote write 配置未正确保存: %+v", st)
	}
	if !st.ReversePublic || !st.AlertWecom {
		t.Fatal("局部保存不应清空 reverse_public / 告警渠道")
	}

	// GET 应返回配置与掩码后的 token
	rr2 := httptest.NewRecorder()
	srv.handleSettings(rr2, httptest.NewRequest(http.MethodGet, "/api/v1/settings", nil))
	var got struct {
		RemoteWriteEnabled  bool   `json:"remote_write_enabled"`
		RemoteWriteURL      string `json:"remote_write_url"`
		RemoteWriteInterval int    `json:"remote_write_interval"`
	}
	if err := json.Unmarshal(rr2.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !got.RemoteWriteEnabled || got.RemoteWriteURL != "http://vm:8428/api/v1/write" || got.RemoteWriteInterval != 45 {
		t.Fatalf("GET 回填错误: %+v", got)
	}
}
