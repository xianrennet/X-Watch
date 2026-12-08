package master

import (
	"strings"
	"testing"

	"x-watch/internal/common"
)

// 全渠道已启用且配置完整的设置基线。
func fullyConfiguredSettings() common.Settings {
	return common.Settings{
		AlertWecom: true, WebhookURL: "https://qyapi.weixin.qq.com/hook",
		AlertDingtalk: true, DingTalkURL: "https://oapi.dingtalk.com/hook",
		AlertFeishu: true, FeishuURL: "https://open.feishu.cn/hook",
		AlertCustom: true, CustomURL: "https://example.com/hook",
		AlertEmail: true, SMTPHost: "smtp.example.com", EmailTo: "a@example.com",
	}
}

func TestAlertChannelEnabledSelection(t *testing.T) {
	st := fullyConfiguredSettings()

	// 未指定渠道 => 所有已配置渠道都启用
	for _, id := range common.AlertChannelIDs {
		if !alertChannelEnabled(st, nil, id) {
			t.Errorf("空渠道列表应启用全部，%s 未启用", id)
		}
	}

	// 指定渠道 => 只启用所选
	sel := []string{common.AlertChannelWecom, common.AlertChannelEmail}
	if !alertChannelEnabled(st, sel, common.AlertChannelWecom) {
		t.Error("所选企业微信应启用")
	}
	if !alertChannelEnabled(st, sel, common.AlertChannelEmail) {
		t.Error("所选邮件应启用")
	}
	if alertChannelEnabled(st, sel, common.AlertChannelDingtalk) {
		t.Error("未选钉钉不应启用")
	}
	if alertChannelEnabled(st, sel, common.AlertChannelFeishu) {
		t.Error("未选飞书不应启用")
	}
}

func TestAlertChannelEnabledRequiresConfig(t *testing.T) {
	st := fullyConfiguredSettings()
	// 即使选中，若全局未启用或未配置地址，也不发送
	st.AlertWecom = false
	if alertChannelEnabled(st, []string{common.AlertChannelWecom}, common.AlertChannelWecom) {
		t.Error("全局未启用的渠道不应发送")
	}
	st.AlertWecom = true
	st.WebhookURL = ""
	if alertChannelEnabled(st, []string{common.AlertChannelWecom}, common.AlertChannelWecom) {
		t.Error("未配置地址的渠道不应发送")
	}
	// 邮件缺收件人
	if alertChannelEnabled(st, []string{common.AlertChannelEmail}, common.AlertChannelEmail) == false {
		t.Error("邮件配置完整时应启用")
	}
	st.EmailTo = ""
	if alertChannelEnabled(st, []string{common.AlertChannelEmail}, common.AlertChannelEmail) {
		t.Error("邮件缺收件人不应发送")
	}
}

// 任务未勾选渠道时，转换后的列表不应启用任何推送渠道（仅落告警记录）。
func TestTaskAlertChannelsNoSend(t *testing.T) {
	st := fullyConfiguredSettings()
	channels := common.TaskAlertChannels(nil)
	for _, id := range common.AlertChannelIDs {
		if alertChannelEnabled(st, channels, id) {
			t.Errorf("任务未勾选渠道时 %s 不应启用推送", id)
		}
	}
	// 离线/测试告警传入 nil 仍保持"空=全部已启用"的旧行为
	if !alertChannelEnabled(st, nil, common.AlertChannelWecom) {
		t.Error("离线/测试告警的空渠道列表仍应启用全部已配置渠道")
	}
	// 勾选指定渠道时，仅所选渠道启用
	sel := common.TaskAlertChannels([]string{common.AlertChannelEmail})
	if !alertChannelEnabled(st, sel, common.AlertChannelEmail) {
		t.Error("所选邮件渠道应启用")
	}
	if alertChannelEnabled(st, sel, common.AlertChannelWecom) {
		t.Error("未选企业微信不应启用")
	}
}

// 验证 saveTask 会规范化任务渠道（过滤非法、去重），保证落库数据干净。
func TestSaveTaskNormalizesAlertChannels(t *testing.T) {
	d := defaultData()
	s := &Server{store: &Store{Data: d}}
	tk := &common.Task{
		Name: "测试任务", Type: "ping", Target: "1.1.1.1",
		Sources: []string{"ag1"}, IntervalSec: 60,
		AlertChannels: []string{"wecom", "bogus", "wecom", "email"},
	}
	if err := s.saveTask(tk); err != nil {
		t.Fatalf("saveTask 失败: %v", err)
	}
	want := []string{"wecom", "email"}
	if len(tk.AlertChannels) != len(want) {
		t.Fatalf("渠道规范化后数量不符: got=%v want=%v", tk.AlertChannels, want)
	}
	for i := range want {
		if tk.AlertChannels[i] != want[i] {
			t.Errorf("渠道顺序/内容不符: got=%v want=%v", tk.AlertChannels, want)
		}
	}
}

// 企业微信密钥应覆盖 URL 中的 key；留空或掩码时保持原地址不变。
func TestWebhookWithSecret(t *testing.T) {
	base := "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=old-key"
	if got := webhookWithSecret(base, "new-key"); !strings.Contains(got, "key=new-key") || strings.Contains(got, "old-key") {
		t.Fatalf("企业微信密钥未覆盖旧 key: %s", got)
	}
	if got := webhookWithSecret(base, ""); got != base {
		t.Fatalf("密钥为空应保持原地址: %s", got)
	}
	if got := webhookWithSecret(base, "ab****yz"); got != base {
		t.Fatalf("掩码密钥不应写回地址: %s", got)
	}
}

// 飞书签名应稳定且时间戳参与计算。
func TestFeishuSign(t *testing.T) {
	s1 := feishuSign("secret", 1700000000)
	s2 := feishuSign("secret", 1700000000)
	s3 := feishuSign("secret", 1700000001)
	if s1 == "" || s1 != s2 {
		t.Fatal("飞书签名应稳定且非空")
	}
	if s1 == s3 {
		t.Fatal("飞书签名应随时间戳变化")
	}
}
