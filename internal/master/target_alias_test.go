package master

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"x-watch/internal/common"
)

// TestSaveTaskNormalizesTargetAlias 目标别名去首尾空格、截断 32 字符，只影响大屏显示。
func TestSaveTaskNormalizesTargetAlias(t *testing.T) {
	d := defaultData()
	s := &Server{store: &Store{Data: d}}
	tk := &common.Task{
		Name: "DNS 拨测", Type: "ping", Target: "www.qq.com",
		Sources: []string{"ag1"}, IntervalSec: 60,
		TargetAlias: "  腾讯 DNS  ",
	}
	if err := s.saveTask(tk); err != nil {
		t.Fatalf("saveTask 失败: %v", err)
	}
	if tk.TargetAlias != "腾讯 DNS" {
		t.Fatalf("别名应去首尾空格，得到 %q", tk.TargetAlias)
	}

	tk2 := &common.Task{Name: "长别名", Type: "ping", Target: "www.qq.com",
		Sources: []string{"ag1"}, IntervalSec: 60, TargetAlias: strings.Repeat("别", 40)}
	if err := s.saveTask(tk2); err != nil {
		t.Fatalf("saveTask 失败: %v", err)
	}
	if n := len([]rune(tk2.TargetAlias)); n != 32 {
		t.Fatalf("别名应截断到 32 字符，实际 %d", n)
	}
}

// TestTargetAliasMarkers 任务弹窗别名字段与前端回显/提交必须存在，6 个页面一致；自定义目标仅一个。
func TestTargetAliasMarkers(t *testing.T) {
	rd := func(name string) string {
		b, err := os.ReadFile(filepath.Join("..", "..", "cmd", "master", "web", name))
		if err != nil {
			t.Fatalf("读取 %s 失败: %v", name, err)
		}
		return string(b)
	}
	for _, page := range []string{"overview.html", "agents.html", "tasks.html", "incidents.html", "alerts.html", "settings.html"} {
		s := rd(page)
		if !strings.Contains(s, `id="tfCustomTargets"`) {
			t.Errorf("%s 任务弹窗缺少自定义目标列表容器 tfCustomTargets", page)
		}
		if strings.Contains(s, `＋ 添加目标`) {
			t.Errorf("%s 自定义目标仍保留添加目标按钮，应只支持一个目标", page)
		}
	}
	js := rd("app.js")
	for _, m := range []string{
		`function customTargetRowHtml`, `function collectCustomTargets`, `function addCustomTarget`,
		`function syncCustomAlias`, `if(!alias) alias=host;`,
		`target_alias: tg.alias||''`,
		`renderCustomTargets(t&&t.target&&!t.target.startsWith('node:')?[{host:t.target,alias:t.target_alias||''}]:[])`,
	} {
		if !strings.Contains(js, m) {
			t.Errorf("app.js 缺少单目标别名逻辑 %s", m)
		}
	}
}
