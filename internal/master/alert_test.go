package master

import (
	"strings"
	"testing"
)

// 时间戳统一收在正文最后一行：模板里写在别处也会被挪到末尾。
func TestMoveAlertTimeToEnd(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"默认故障模板", defaultAlertTplIssue, "{系统名称} 告警\n{消息}\n{详情}\n时间：{时间}"},
		{"默认恢复模板", defaultAlertTplRecover, "{系统名称} 恢复\n{消息}\n{详情}\n时间：{时间}"},
		{"时间在第二行", "{系统名称} 告警\n时间：{时间}\n{消息}\n{详情}", "{系统名称} 告警\n{消息}\n{详情}\n时间：{时间}"},
		{"半角冒号加空格", "{系统名称} 告警\n时间: {时间}\n{消息}", "{系统名称} 告警\n{消息}\n时间：{时间}"},
		{"时间行已带缩进", "{系统名称} 告警\n   时间：{时间}   \n{消息}", "{系统名称} 告警\n{消息}\n时间：{时间}"},
		{"只有时间行", "时间：{时间}", "时间：{时间}"},
		{"用户没写时间", "{系统名称} 告警\n{消息}\n{详情}", "{系统名称} 告警\n{消息}\n{详情}"},
		{"正文里出现时间二字不误伤", "{系统名称} 告警\n{消息}\n处理时间：约 3 分钟", "{系统名称} 告警\n{消息}\n处理时间：约 3 分钟"},
	}
	for _, c := range cases {
		if got := moveAlertTimeToEnd(c.in); got != c.want {
			t.Errorf("%s: moveAlertTimeToEnd(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

// 装饰性符号（⚫🔴🟢 等）统一去掉，只留文字，且不破坏其余内容。
func TestStripAlertDecor(t *testing.T) {
	in := "⚫ 节点离线：web-01\n🔴 拨测异常：api.example.com\n✅ 通过\n📍 故障事件 inc1\n🟢 恢复\n无符号行"
	want := "节点离线：web-01\n拨测异常：api.example.com\n通过\n故障事件 inc1\n恢复\n无符号行"
	if got := stripAlertDecor(in); got != want {
		t.Fatalf("stripAlertDecor 结果不符：\n got %q\nwant %q", got, want)
	}
	// 空串与纯文本保持原样
	if got := stripAlertDecor(""); got != "" {
		t.Errorf("空串应返回空串，got %q", got)
	}
	// 方向箭头是有语义的分隔符，必须保留；% / （） 这类表意标点也保留
	got := stripAlertDecor("节点 node-bj-01 → 目标 example.com（http），丢包 100% / 时延 0ms")
	want2 := "节点 node-bj-01 → 目标 example.com（http），丢包 100% / 时延 0ms"
	if got != want2 {
		t.Errorf("符号清理结果不符：\n got %q\nwant %q", got, want2)
	}
	// 任务名里的箭头（互拨 A→B）同样必须保留，两个节点名不能黏在一起
	if got := stripAlertDecor("拨测恢复：**互拨 西安博洁联通→西安博洁电信**"); got != "拨测恢复：**互拨 西安博洁联通→西安博洁电信**" {
		t.Errorf("任务名箭头被误删：%q", got)
	}
	if got := stripAlertDecor("● ◆ ★ ✚"); got != "" {
		t.Errorf("图形符号未清空：%q", got)
	}
	// ASCII 符号（MTR 的 | + =）必须保留
	if got := stripAlertDecor("|-- 10.0.0.1  +-- 10.0.0.2"); got != "|-- 10.0.0.1  +-- 10.0.0.2" {
		t.Errorf("ASCII 符号被误删：%q", got)
	}
	// MTR 代码块靠行首缩进对齐，去符号不能顺手动缩进
	mtr := "```\n  1.|-- 10.0.0.1  0.0ms\n    2.|-- 10.0.0.2  1.2ms\n```"
	if got := stripAlertDecor(mtr); got != mtr {
		t.Errorf("代码块缩进被破坏：\n got %q\nwant %q", got, mtr)
	}
}

// {详情} 为空时，时间行前不应残留空行。
func TestRemoveBlankBeforeTime(t *testing.T) {
	in := "X-Watch 通知\n拨测恢复：api\n\n时间：2026-11-12 16:30:00"
	want := "X-Watch 通知\n拨测恢复：api\n时间：2026-11-12 16:30:00"
	if got := removeBlankBeforeTime(in); got != want {
		t.Fatalf("时间前空行未清理：%q", got)
	}
}

// 渲染完整链路：自定义模板中时间在第二行 + 正文含符号，最终输出应「无符号、时间在末行」。
func TestRenderAlertTextFormat(t *testing.T) {
	vars := map[string]string{
		"系统名称": "X-Watch",
		"时间":   "2026-11-12 16:30:00",
		"消息":   "🔴 拨测异常：北京→上海线路质量\n节点 node-bj-01 → 目标 example.com（http）连续 3 次失败",
		"详情":   "事件ID: inc1a2b3c",
	}
	tpl := moveAlertTimeToEnd("{系统名称} 告警\n时间：{时间}\n{消息}\n{详情}")
	text := cleanAlertText(stripAlertDecor(renderAlertTpl(tpl, vars)))

	if strings.Contains(text, "🔴") || strings.Contains(text, "⚫") {
		t.Fatalf("渲染结果仍含装饰符号：%q", text)
	}
	if !strings.Contains(text, "拨测异常：北京→上海线路质量") {
		t.Fatalf("任务名箭头未保留：%q", text)
	}
	if !strings.Contains(text, "节点 node-bj-01 → 目标 example.com") {
		t.Fatalf("正文箭头未保留：%q", text)
	}
	if !strings.HasSuffix(text, "时间：2026-11-12 16:30:00") {
		t.Fatalf("时间戳未落在最后一行：%q", text)
	}
	if lines := strings.Split(text, "\n"); lines[0] != "X-Watch 告警" {
		t.Fatalf("标题行异常：%q", lines[0])
	}

	// 详情为空（恢复类常见）：时间行前不能留空行
	rtext := removeBlankBeforeTime(cleanAlertText(stripAlertDecor(renderAlertTpl(
		moveAlertTimeToEnd(defaultAlertTplRecover),
		map[string]string{"系统名称": "X-Watch", "时间": "2026-11-12 16:30:00", "消息": "🟢 节点恢复", "详情": ""},
	))))
	if strings.Contains(rtext, "\n\n时间：") {
		t.Fatalf("时间行前残留空行：%q", rtext)
	}
	if !strings.HasSuffix(rtext, "\n时间：2026-11-12 16:30:00") {
		t.Fatalf("恢复文案时间戳未在末行：%q", rtext)
	}
}
