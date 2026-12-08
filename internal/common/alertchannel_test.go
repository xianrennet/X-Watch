package common

import (
	"reflect"
	"testing"
)

func TestNormalizeAlertChannels(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{"空输入", nil, []string{}},
		{"合法单项", []string{"wecom"}, []string{"wecom"}},
		{"全部合法保持顺序", []string{"email", "dingtalk", "wecom"}, []string{"email", "dingtalk", "wecom"}},
		{"过滤非法", []string{"wecom", "bogus", "feishu"}, []string{"wecom", "feishu"}},
		{"去重", []string{"wecom", "wecom", "email"}, []string{"wecom", "email"}},
		{"大小写敏感", []string{"WeCom"}, []string{}},
	}
	for _, c := range cases {
		got := NormalizeAlertChannels(c.in)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: NormalizeAlertChannels(%v)=%v, want %v", c.name, c.in, got, c.want)
		}
	}
}

func TestAlertChannelWanted(t *testing.T) {
	// 空列表 => 全部渠道（兼容旧行为）
	for _, id := range AlertChannelIDs {
		if !AlertChannelWanted(nil, id) {
			t.Errorf("空渠道列表应包含全部渠道，但 %s 被排除", id)
		}
		if !AlertChannelWanted([]string{}, id) {
			t.Errorf("空切片应包含全部渠道，但 %s 被排除", id)
		}
	}
	sel := []string{"wecom", "email"}
	if !AlertChannelWanted(sel, "wecom") || !AlertChannelWanted(sel, "email") {
		t.Error("所选渠道应被包含")
	}
	if AlertChannelWanted(sel, "dingtalk") {
		t.Error("未选渠道不应被包含")
	}
}

func TestTaskAlertChannels(t *testing.T) {
	// 任务未勾选渠道 => 一律不推送（与离线/测试告警的"空=全部"语义不同）
	got := TaskAlertChannels(nil)
	if !IsNoAlertChannel(got) {
		t.Errorf("未勾选应转为一律不推送标识，实际=%v", got)
	}
	if AlertChannelWanted(got, AlertChannelWecom) || AlertChannelWanted(got, AlertChannelEmail) {
		t.Error("一律不推送标识不应命中任何合法渠道")
	}
	// 勾选 => 原样返回
	sel := []string{"wecom", "email"}
	got = TaskAlertChannels(sel)
	if !reflect.DeepEqual(got, sel) {
		t.Errorf("勾选渠道应原样返回，实际=%v", got)
	}
	if IsNoAlertChannel(got) {
		t.Error("已勾选渠道不应被当成不推送")
	}
}

func TestAlertChannelLabel(t *testing.T) {
	for _, id := range AlertChannelIDs {
		if l := AlertChannelLabel(id); l == "" || l == id {
			t.Errorf("渠道 %s 应有中文标签，实际=%q", id, l)
		}
	}
	if l := AlertChannelLabel("unknown"); l != "unknown" {
		t.Errorf("未知渠道应回退原值，实际=%q", l)
	}
}
