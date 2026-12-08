package master

import (
	"testing"

	"x-watch/internal/common"
)

// 丢包率入库夹取：个别旧版 Agent 可能上报越界值（如 110），入库时必须夹到 0~100，
// 否则前端图表会出现「丢包110%」这类不合理标注。
func TestAppendResultClampsLoss(t *testing.T) {
	d := &Data{Results: map[string][]common.ProbeResult{}}
	for _, in := range []float64{110, -5, 42, 100, 0} {
		d.AppendResult(common.ProbeResult{TaskID: "t1", AgentID: "a1", LossPct: in})
	}
	rs := d.Results["t1|a1"]
	if len(rs) != 5 {
		t.Fatalf("应保留 5 条结果，实际 %d", len(rs))
	}
	want := []float64{100, 0, 42, 100, 0}
	for i, w := range want {
		if rs[i].LossPct != w {
			t.Fatalf("第 %d 条 LossPct 应为 %v，实际 %v", i+1, w, rs[i].LossPct)
		}
	}
}
