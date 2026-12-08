package watchdog

import (
	"reflect"
	"testing"
	"time"
)

func TestStripArgs(t *testing.T) {
	cases := []struct {
		in   []string
		want []string
	}{
		{nil, []string{}},
		{[]string{"-watchdog"}, []string{}},
		{[]string{"--watchdog", "-master", "http://1.2.3.4:18080"},
			[]string{"-master", "http://1.2.3.4:18080"}},
		{[]string{"-watchdog=true", "-token", "ENC[abc]"}, []string{"-token", "ENC[abc]"}},
		// 只删 watchdog 本身，含 watchdog 字样的其它参数必须原样保留
		{[]string{"-watchdog", "-name", "watchdog-node"}, []string{"-name", "watchdog-node"}},
		{[]string{"-master", "http://x"}, []string{"-master", "http://x"}},
	}
	for _, c := range cases {
		got := StripArgs(c.in)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("StripArgs(%v)=%v, want %v", c.in, got, c.want)
		}
	}
}

func TestNextBackoff(t *testing.T) {
	cases := []struct {
		cur, max, want time.Duration
	}{
		{0, 0, 2 * time.Second}, // 0 先纠正为默认 1s，再翻倍
		{time.Second, 30 * time.Second, 2 * time.Second},
		{16 * time.Second, 30 * time.Second, 30 * time.Second},
		{30 * time.Second, 30 * time.Second, 30 * time.Second},
		{time.Second, 0, 2 * time.Second},
	}
	for _, c := range cases {
		if got := NextBackoff(c.cur, c.max); got != c.want {
			t.Errorf("NextBackoff(%v,%v)=%v, want %v", c.cur, c.max, got, c.want)
		}
	}
}

func TestSupervisedEnv(t *testing.T) {
	t.Setenv(SupervisedEnv, "1")
	if !Supervised() {
		t.Fatal("Supervised() 应为 true")
	}
	t.Setenv(SupervisedEnv, "")
	if Supervised() {
		t.Fatal("空环境变量应为 false")
	}
}
