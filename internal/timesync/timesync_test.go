package timesync

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestTimeRoundtrip(t *testing.T) {
	tm := time.Date(2026, 11, 30, 16, 20, 15, 123000000, time.UTC)
	secs, frac := Time(tm)
	got := ToTime(secs, frac)
	if d := got.Sub(tm); d < -2*time.Millisecond || d > 2*time.Millisecond {
		t.Fatalf("NTP 时间往返误差过大: %v", d)
	}
}

// TestSyncRetry 回归：同步失败后再重试 2 次（总计 3 次），仍失败提示请手动检查；中途成功立即返回。
func TestSyncRetry(t *testing.T) {
	calls := 0
	ok, msg, _ := syncRetry(func(string, time.Duration) (bool, string, int64) {
		calls++
		if calls < 3 {
			return false, "读取 NTP 响应失败: i/o timeout", 0
		}
		return true, "同步成功", 12
	}, "ntp.example:123", time.Second, 3, 0)
	if !ok || calls != 3 || msg != "同步成功" {
		t.Fatalf("第 3 次成功应返回成功: ok=%v calls=%d msg=%q", ok, calls, msg)
	}

	calls = 0
	ok, msg, _ = syncRetry(func(string, time.Duration) (bool, string, int64) {
		calls++
		return false, errors.New("i/o timeout").Error(), 0
	}, "ntp.example:123", time.Second, 3, 0)
	if ok || calls != 3 {
		t.Fatalf("失败应共调用 3 次: ok=%v calls=%d", ok, calls)
	}
	if !strings.Contains(msg, "请手动检查") || !strings.Contains(msg, "已重试 2 次（共 3 次）") {
		t.Fatalf("失败提示缺少重试次数/手动检查: %q", msg)
	}
}

func TestAddr(t *testing.T) {
	cases := []struct{ server, custom, want string }{
		{"default", "", "pool.ntp.org:123"},
		{"aliyun", "", "ntp.aliyun.com:123"},
		{"custom", "ntp.example.com", "ntp.example.com:123"},
		{"custom", "10.0.0.1:456", "10.0.0.1:456"},
		{"bogus", "", "pool.ntp.org:123"},
	}
	for _, c := range cases {
		got, err := Addr(c.server, c.custom)
		if err != nil {
			t.Errorf("Addr(%q,%q) error: %v", c.server, c.custom, err)
			continue
		}
		if got != c.want {
			t.Errorf("Addr(%q,%q)=%q want %q", c.server, c.custom, got, c.want)
		}
	}
	if _, err := Addr("custom", ""); err == nil {
		t.Error("自定义地址为空应报错")
	}
}
