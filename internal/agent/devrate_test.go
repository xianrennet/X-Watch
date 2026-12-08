package agent

import (
	"testing"
	"time"
)

// TestDevRates 验证按设备速率计算、新设备与计数器重置的跳过逻辑。
func TestDevRates(t *testing.T) {
	now := time.Now()
	last := map[string]devCounter{
		"eth0": {A: 100, B: 200, At: now.Add(-2 * time.Second)},
		"sda":  {A: 1024, B: 2048, At: now.Add(-2 * time.Second)},
	}
	cur := map[string][2]uint64{
		"eth0": {300, 600},   // 每秒 100 / 200
		"sda":  {1024, 2048}, // 无增量，仍输出 0
		"eth1": {1, 1},       // 新设备，无上次快照，跳过
	}
	got := devRates(cur, last, now, 1)
	if len(got) != 2 || got[0].Name != "eth0" || got[0].A != 100 || got[0].B != 200 ||
		got[1].Name != "sda" || got[1].A != 0 {
		t.Fatalf("速率计算不符: %+v", got)
	}
	cur["eth0"] = [2]uint64{50, 50} // 计数器重置
	got = devRates(map[string][2]uint64{"eth0": cur["eth0"]}, last, now, 1)
	if len(got) != 0 {
		t.Fatalf("计数器重置应跳过: %+v", got)
	}
}
