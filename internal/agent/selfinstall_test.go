package agent

import "testing"

// TestAlpineCommunityURL 回归：Alpine 最小化安装的 /etc/apk/repositories 只有 main，
// mtr / lm-sensors 位于 community。必须能推导出 community 行，已启用时不重复追加。
func TestAlpineCommunityURL(t *testing.T) {
	cases := []struct {
		name  string
		repos string
		rel   string
		want  string
	}{
		{
			name:  "官方源 main 推导 community",
			repos: "https://dl-cdn.alpinelinux.org/alpine/v3.19/main\n",
			rel:   "3.19.1",
			want:  "https://dl-cdn.alpinelinux.org/alpine/v3.19/community",
		},
		{
			name:  "自定义镜像源保留 host",
			repos: "https://mirrors.aliyun.com/alpine/v3.20/main\n",
			rel:   "3.20.3",
			want:  "https://mirrors.aliyun.com/alpine/v3.20/community",
		},
		{
			name:  "已启用 community 不重复追加",
			repos: "https://dl-cdn.alpinelinux.org/alpine/v3.19/main\nhttps://dl-cdn.alpinelinux.org/alpine/v3.19/community\n",
			rel:   "3.19.1",
			want:  "",
		},
		{
			name:  "community 被注释视为未启用",
			repos: "https://dl-cdn.alpinelinux.org/alpine/v3.19/main\n#https://dl-cdn.alpinelinux.org/alpine/v3.19/community\n",
			rel:   "3.19.1",
			want:  "https://dl-cdn.alpinelinux.org/alpine/v3.19/community",
		},
		{
			name:  "无 main 行时回退官方 CDN",
			repos: "# see /etc/apk/repositories\n",
			rel:   "3.18.4",
			want:  "https://dl-cdn.alpinelinux.org/alpine/v3.18/community",
		},
	}
	for _, c := range cases {
		got := alpineCommunityURL(c.repos, c.rel)
		if got != c.want {
			t.Errorf("%s: alpineCommunityURL()=%q, want %q", c.name, got, c.want)
		}
	}
}
