package agent

import (
	"sort"
	"time"

	"x-watch/internal/common"
)

// devCounter 单个设备的累计计数器快照。
type devCounter struct {
	A, B uint64
	At   time.Time
}

// devRates 由本次/上次累计值计算每个设备的两项速率，scale 为计数单位字节数。
// 网络 A/B 为 下行/上行，磁盘 A/B 为 读取/写入。新设备或计数器重置时跳过。
func devRates(cur map[string][2]uint64, last map[string]devCounter, now time.Time, scale float64) []common.DevRate {
	out := make([]common.DevRate, 0, len(cur))
	for name, v := range cur {
		prev, ok := last[name]
		if !ok {
			continue
		}
		d := now.Sub(prev.At).Seconds()
		if d <= 0 || v[0] < prev.A || v[1] < prev.B {
			continue
		}
		out = append(out, common.DevRate{
			Name: name,
			A:    float64(v[0]-prev.A) * scale / d,
			B:    float64(v[1]-prev.B) * scale / d,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// saveDevCounters 保存本次各设备累计值，供下次计算速率。
func saveDevCounters(cur map[string][2]uint64, last map[string]devCounter, now time.Time) map[string]devCounter {
	next := make(map[string]devCounter, len(cur))
	for name, v := range cur {
		next[name] = devCounter{A: v[0], B: v[1], At: now}
	}
	return next
}
