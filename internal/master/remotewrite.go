package master

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"x-watch/internal/common"
)

// 本文件实现 Prometheus / VictoriaMetrics 的 remote write v1 导出。
// 协议为「snappy 压缩的 protobuf WriteRequest」。为保持 X-Watch 单文件、零新增
// 外部依赖的发布形态，这里手写最小 protobuf 编码 + 合法 snappy block（literal-only），
// 不使用 golang/snappy、gogo/protobuf 等第三方库。

type rwLabel struct {
	name  string
	value string
}

// rwMetric 是一条待导出的时序样本。exportQueue 与协议编码共用该结构。
type rwMetric struct {
	name   string
	labels []rwLabel // 按 name 字典序排列
	value  float64
	ts     int64 // unix 毫秒
}

const (
	maxExportQueue    = 20000 // 导出队列上限，超出丢弃最旧样本，防止无限增长
	rwDefaultInterval = 30    // 默认导出间隔（秒）
)

// ---------- 最小 protobuf 编码 ----------

func rwVarint(dst []byte, v uint64) []byte {
	for v >= 0x80 {
		dst = append(dst, byte(v)|0x80)
		v >>= 7
	}
	return append(dst, byte(v))
}

func rwTag(field int, wire byte) byte { return byte(field)<<3 | wire }

func rwDelimited(dst []byte, field int, payload []byte) []byte {
	dst = append(dst, rwTag(field, 2))
	dst = rwVarint(dst, uint64(len(payload)))
	return append(dst, payload...)
}

func rwEncodeLabel(l rwLabel) []byte {
	var b []byte
	b = rwDelimited(b, 1, []byte(l.name))
	b = rwDelimited(b, 2, []byte(l.value))
	return b
}

func rwEncodeSample(m rwMetric) []byte {
	var b []byte
	b = append(b, rwTag(1, 1)) // value: wire type 1 (fixed64)
	var buf [8]byte
	binary.LittleEndian.PutUint64(buf[:], math.Float64bits(m.value))
	b = append(b, buf[:]...)
	b = append(b, rwTag(2, 0)) // timestamp: wire type 0 (varint), 毫秒
	b = rwVarint(b, uint64(m.ts))
	return b
}

// rwEncodeWriteRequest 把样本按 metric+labels 分组为 TimeSeries，编码 protobuf，
// 再做 snappy 包装，返回可直接 POST 的 body。
func rwEncodeWriteRequest(metrics []rwMetric) []byte {
	type series struct {
		name    string
		labels  []rwLabel
		samples []rwMetric
	}
	keyOf := func(m rwMetric) string {
		var b strings.Builder
		b.WriteString(m.name)
		b.WriteByte('\x00')
		for _, l := range m.labels {
			b.WriteString(l.name)
			b.WriteByte('=')
			b.WriteString(l.value)
			b.WriteByte('\x00')
		}
		return b.String()
	}
	groups := make(map[string]*series, len(metrics))
	order := make([]string, 0, len(metrics))
	for _, m := range metrics {
		k := keyOf(m)
		s, ok := groups[k]
		if !ok {
			s = &series{name: m.name, labels: m.labels}
			groups[k] = s
			order = append(order, k)
		}
		s.samples = append(s.samples, m)
	}
	var pb []byte
	for _, k := range order {
		s := groups[k]
		var tsBytes []byte
		// Prometheus/VM 依赖 __name__ 标签识别指标名，必须写入。
		// 按 label name 字典序排列：__name__（下划线 ASCII 95）排在所有普通标签之前。
		tsBytes = rwDelimited(tsBytes, 1, rwEncodeLabel(rwLabel{name: "__name__", value: s.name}))
		for _, l := range s.labels {
			tsBytes = rwDelimited(tsBytes, 1, rwEncodeLabel(l))
		}
		sort.SliceStable(s.samples, func(i, j int) bool { return s.samples[i].ts < s.samples[j].ts })
		for _, m := range s.samples {
			tsBytes = rwDelimited(tsBytes, 2, rwEncodeSample(m))
		}
		pb = rwDelimited(pb, 1, tsBytes)
	}
	return snappyBlock(pb)
}

// snappyBlock 生成合法的 snappy block：开头是 varint(varsize)，随后若干 literal 块。
// 只输出 literal（不做 LZ 匹配）依然是完全合法、可被 Prometheus/VictoriaMetrics
// 标准 snappy 解码器识别的 snappy 数据；指标 payload 本身很小，代价可忽略。
func snappyBlock(src []byte) []byte {
	out := rwVarint(nil, uint64(len(src)))
	for len(src) > 0 {
		n := len(src)
		if n > 65536 {
			n = 65536
		}
		chunk := src[:n]
		l := n - 1
		switch {
		case l < 60:
			out = append(out, byte(l<<2))
		case l < 256:
			out = append(out, byte(60<<2), byte(l))
		case l < 65536:
			out = append(out, byte(61<<2), byte(l), byte(l>>8))
		default:
			out = append(out, byte(62<<2), byte(l), byte(l>>8), byte(l>>16), byte(l>>24))
		}
		out = append(out, chunk...)
		src = src[n:]
	}
	return out
}

// ---------- 导出状态（内存态，不持久化） ----------

type RemoteWriteState struct {
	LastAtMS int64  `json:"last_at_ms"`
	LastOK   bool   `json:"last_ok"`
	LastErr  string `json:"last_err"`
	Sent     int64  `json:"sent"`
	Queue    int    `json:"queue"`
	Dropped  int64  `json:"dropped"`
}

// ---------- 指标映射（需持有 store 锁，读取任务/节点名称） ----------

func (d *Data) queueProbeMetrics(r common.ProbeResult) {
	taskName := r.TaskID
	if t, ok := d.Tasks[r.TaskID]; ok && t.Name != "" {
		taskName = t.Name
	}
	labels := []rwLabel{
		{name: "agent_id", value: r.AgentID},
		{name: "agent_name", value: d.AgentName(r.AgentID)},
		{name: "task_id", value: r.TaskID},
		{name: "task_name", value: taskName},
		{name: "target", value: r.Target},
	}
	if ip := strings.TrimSpace(r.ResolvedIP); ip != "" {
		// 单个样本多个 IP 时仍作为单一标签值写出，Grafana 可按包含匹配
		labels = append(labels, rwLabel{name: "target_ip", value: ip})
	}
	ts := r.TS.UnixMilli()
	okVal := 0.0
	if r.OK {
		okVal = 1
	}
	d.appendExport(rwMetric{name: "xwatch_probe_latency_ms", labels: labels, value: r.AvgMs, ts: ts})
	d.appendExport(rwMetric{name: "xwatch_probe_loss_pct", labels: labels, value: r.LossPct, ts: ts})
	d.appendExport(rwMetric{name: "xwatch_probe_ok", labels: labels, value: okVal, ts: ts})
	if r.SSLLeftDays > 0 {
		d.appendExport(rwMetric{name: "xwatch_probe_ssl_days", labels: labels, value: float64(r.SSLLeftDays), ts: ts})
	}
}

func (d *Data) queueAgentSampleMetrics(agentID string, s common.AgentSample) {
	labels := []rwLabel{
		{name: "agent_id", value: agentID},
		{name: "agent_name", value: d.AgentName(agentID)},
	}
	add := func(name string, v float64) {
		d.appendExport(rwMetric{name: name, labels: labels, value: v, ts: s.TS})
	}
	add("xwatch_node_cpu_pct", s.CPU)
	add("xwatch_node_mem_pct", s.Mem)
	add("xwatch_node_net_rx_bps", s.NetRx)
	add("xwatch_node_net_tx_bps", s.NetTx)
	add("xwatch_node_disk_read_bps", s.DiskRead)
	add("xwatch_node_disk_write_bps", s.DiskWrite)
	add("xwatch_node_cputemp", s.CPUTemp)
	add("xwatch_node_gputemp", s.GPUTemp)
	add("xwatch_node_boardtemp", s.BoardTemp)
	add("xwatch_node_disktemp", s.DiskTemp)
}

func (d *Data) appendExport(m rwMetric) {
	if len(d.exportQueue) >= maxExportQueue {
		// 丢弃最旧的一批，避免队列无界增长；记录丢弃数供界面提示
		cut := maxExportQueue / 10
		d.exportQueue = d.exportQueue[cut:]
		d.exportState.Dropped += int64(cut)
	}
	d.exportQueue = append(d.exportQueue, m)
}

// ---------- 后台导出器 ----------

type remoteWriteExporter struct {
	store   *Store
	stop    chan struct{}
	lastTry time.Time
}

func (s *Server) startRemoteWrite() {
	e := &remoteWriteExporter{store: s.store, stop: make(chan struct{})}
	s.rwExporter = e
	go e.run()
}

func (e *remoteWriteExporter) run() {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-e.stop:
			return
		case <-t.C:
			e.tick()
		}
	}
}

func (e *remoteWriteExporter) tick() {
	e.store.Lock()
	cfg := e.store.Data.Settings
	e.store.Data.exportState.Queue = len(e.store.Data.exportQueue)
	e.store.Unlock()

	if !cfg.RemoteWriteEnabled || strings.TrimSpace(cfg.RemoteWriteURL) == "" {
		return
	}
	interval := cfg.RemoteWriteInterval
	if interval <= 0 {
		interval = rwDefaultInterval
	}
	if interval < 5 {
		interval = 5
	}
	if interval > 86400 {
		interval = 86400
	}
	if !e.lastTry.IsZero() && time.Since(e.lastTry) < time.Duration(interval)*time.Second {
		return
	}
	e.lastTry = time.Now()
	e.flush()
}

// flush 取出队列并推送。失败时把样本放回队首，等待下轮重试。
func (e *remoteWriteExporter) flush() {
	e.store.Lock()
	metrics := e.store.Data.exportQueue
	if len(metrics) == 0 {
		e.store.Unlock()
		return
	}
	e.store.Data.exportQueue = nil
	cfg := e.store.Data.Settings
	e.store.Unlock()

	body := rwEncodeWriteRequest(metrics)
	if err := e.post(cfg.RemoteWriteURL, cfg.RemoteWriteToken, body); err != nil {
		e.store.Lock()
		d := e.store.Data
		merged := make([]rwMetric, 0, len(metrics)+len(d.exportQueue))
		merged = append(merged, metrics...)
		merged = append(merged, d.exportQueue...)
		if len(merged) > maxExportQueue {
			cut := len(merged) - maxExportQueue
			merged = merged[cut:]
			d.exportState.Dropped += int64(cut)
		}
		d.exportQueue = merged
		d.exportState.LastOK = false
		d.exportState.LastErr = err.Error()
		d.exportState.LastAtMS = time.Now().UnixMilli()
		d.exportState.Queue = len(merged)
		e.store.Unlock()
		log.Printf("[remotewrite] 推送失败（保留 %d 条待重试）: %v", len(merged), err)
		return
	}

	e.store.Lock()
	d := e.store.Data
	d.exportState.LastOK = true
	d.exportState.LastErr = ""
	d.exportState.LastAtMS = time.Now().UnixMilli()
	d.exportState.Sent += int64(len(metrics))
	d.exportState.Queue = len(d.exportQueue)
	e.store.Unlock()
}

func (e *remoteWriteExporter) post(rawURL, token string, body []byte) error {
	url := strings.TrimSpace(rawURL)
	if url == "" {
		return fmt.Errorf("未配置导出地址")
	}
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-protobuf")
	req.Header.Set("Content-Encoding", "snappy")
	req.Header.Set("X-Prometheus-Remote-Write-Version", "0.1.0")
	if tok := strings.TrimSpace(token); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

// handleRemoteWrite 手动触发一次导出（设置页「立即推送测试」按钮）。
// 允许在无样本时发送一条带 xwatch_test 标记的探针样本，验证端点连通性。
func (s *Server) handleRemoteWrite(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fail(w, 405, "method not allowed")
		return
	}
	s.store.Lock()
	cfg := s.store.Data.Settings
	queueLen := len(s.store.Data.exportQueue)
	s.store.Unlock()
	if !cfg.RemoteWriteEnabled {
		fail(w, 400, "请先启用导出并保存设置")
		return
	}
	if strings.TrimSpace(cfg.RemoteWriteURL) == "" {
		fail(w, 400, "请先填写写入地址")
		return
	}
	// 队列为空时注入一条测试样本，确保能验证连通性（不会污染监控数据）
	if queueLen == 0 {
		s.store.Lock()
		s.store.Data.appendExport(rwMetric{
			name:   "xwatch_export_test",
			labels: []rwLabel{{name: "source", value: "x-watch"}},
			value:  1,
			ts:     time.Now().UnixMilli(),
		})
		s.store.Unlock()
	}
	if s.rwExporter == nil {
		fail(w, 500, "导出器未初始化")
		return
	}
	s.rwExporter.flush()
	s.store.Lock()
	st := s.store.Data.exportState
	s.store.Unlock()
	writeJSON(w, 200, map[string]any{
		"ok":      st.LastOK,
		"sent":    st.Sent,
		"queue":   st.Queue,
		"error":   st.LastErr,
		"last_at": st.LastAtMS,
	})
}
