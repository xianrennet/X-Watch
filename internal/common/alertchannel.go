package common

// 告警渠道标识。任务级与离线告警共用同一套标识，前端任务弹窗 / 设置页按此值勾选。
const (
	AlertChannelWecom    = "wecom"    // 企业微信机器人
	AlertChannelDingtalk = "dingtalk" // 钉钉机器人
	AlertChannelFeishu   = "feishu"   // 飞书机器人
	AlertChannelCustom   = "custom"   // 自定义 Webhook
	AlertChannelEmail    = "email"    // 邮件
)

// AlertChannelIDs 全部合法渠道标识（顺序与前端展示一致）。
var AlertChannelIDs = []string{
	AlertChannelWecom, AlertChannelDingtalk, AlertChannelFeishu, AlertChannelCustom, AlertChannelEmail,
}

// AlertChannelLabel 渠道标识对应的中文名。
func AlertChannelLabel(id string) string {
	switch id {
	case AlertChannelWecom:
		return "企业微信"
	case AlertChannelDingtalk:
		return "钉钉"
	case AlertChannelFeishu:
		return "飞书"
	case AlertChannelCustom:
		return "自定义"
	case AlertChannelEmail:
		return "邮件"
	}
	return id
}

// NormalizeAlertChannels 过滤非法渠道标识并去重，保留传入顺序。
// 返回空切片表示"未指定渠道"，此时告警推送到所有已启用渠道（兼容旧行为）。
func NormalizeAlertChannels(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, id := range in {
		if !isKnownAlertChannel(id) || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

func isKnownAlertChannel(id string) bool {
	for _, known := range AlertChannelIDs {
		if id == known {
			return true
		}
	}
	return false
}

// AlertChannelWanted 判断渠道 id 是否应选：channels 为空表示全部已启用渠道（兼容旧行为）。
func AlertChannelWanted(channels []string, id string) bool {
	if len(channels) == 0 {
		return true
	}
	for _, c := range channels {
		if c == id {
			return true
		}
	}
	return false
}

// AlertChannelNone 是"不推送到任何渠道"的内部标识。
// 任务级告警在任务未勾选渠道时用它替代空列表，确保只落告警记录、不外发通知。
// 该值不参与 NormalizeAlertChannels（会被过滤），仅在运行时传给推送逻辑。
const AlertChannelNone = "__none__"

// TaskAlertChannels 返回任务告警应使用的渠道列表：
// 勾选了渠道则原样返回（推送到所选渠道）；未勾选则返回 AlertChannelNone（不推送任何渠道）。
// 注意：这与离线告警/测试告警的"空=全部已启用"语义不同——任务告警必须显式勾选才会外发。
func TaskAlertChannels(channels []string) []string {
	if len(channels) == 0 {
		return []string{AlertChannelNone}
	}
	return channels
}

// IsNoAlertChannel 判断渠道列表是否为"不推送任何渠道"标识。
func IsNoAlertChannel(channels []string) bool {
	return len(channels) == 1 && channels[0] == AlertChannelNone
}
