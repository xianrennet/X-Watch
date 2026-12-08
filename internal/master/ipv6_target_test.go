package master

import (
	"strings"
	"testing"

	"x-watch/internal/common"
)

func TestResolveTargetForFamily(t *testing.T) {
	d := defaultData()
	d.Agents["dual"] = &common.Agent{
		ID: "dual", IP: "10.0.0.2", IP6: "2400:3200::2",
		PublicIP: "1.2.3.4", PublicIP6: "2400:3200::ffff",
	}
	d.Agents["v6only"] = &common.Agent{
		ID: "v6only", IP6: "fd00::2", PublicIP6: "2400:3200::3",
	}
	d.Settings.ReversePublic = false

	cases := []struct {
		target string
		family string
		want   string
	}{
		{"node:dual", common.IPVersionAuto, "10.0.0.2"},
		{"node:dual", common.IPVersionIPv4, "10.0.0.2"},
		{"node:dual", common.IPVersionIPv6, "2400:3200::2"},
		{"node:v6only", common.IPVersionAuto, "fd00::2"},
		{"node:v6only", common.IPVersionIPv6, "fd00::2"},
		{"node:v6only", common.IPVersionIPv4, ""},
	}
	for _, c := range cases {
		got, _, _ := d.ResolveTargetForFamily(c.target, "src", c.family)
		if got != c.want {
			t.Errorf("ResolveTargetForFamily(%q,%q)=%q want %q", c.target, c.family, got, c.want)
		}
	}
	// 开启回程公网探测后，私网 / ULA 节点改用同族公网出口；自测仍保留私网地址。
	d.Settings.ReversePublic = true
	if got, _, used := d.ResolveTargetForFamily("node:v6only", "src", common.IPVersionIPv6); got != "2400:3200::3" || !used {
		t.Errorf("IPv6 公网出口替换失败: got=%q used=%v", got, used)
	}
	if got, _, used := d.ResolveTargetForFamily("node:v6only", "v6only", common.IPVersionIPv6); got != "fd00::2" || used {
		t.Errorf("自测应保留私网地址: got=%q used=%v", got, used)
	}
}

func TestPickReverseAddrIPv6(t *testing.T) {
	d := defaultData()
	d.Settings.ReversePublic = true
	a := &common.Agent{ID: "v6", IP6: "fd00::2", PublicIP6: "2400:3200::3"}
	if got, used := pickReverseAddr(d, a, common.IPVersionIPv6); got != "2400:3200::3" || !used {
		t.Errorf("IPv6 任务回程应选 IPv6 公网出口: got=%q used=%v", got, used)
	}
	a = &common.Agent{ID: "v6", IP6: "2400:3200::2"}
	if got, used := pickReverseAddr(d, a, common.IPVersionIPv6); got != "2400:3200::2" || used {
		t.Errorf("全球 IPv6 地址不应替换: got=%q used=%v", got, used)
	}
	// 双栈节点：v6 任务必须取 IPv6，不能因有 IPv4 内网地址而回退到 v4（截图场景）。
	dual := &common.Agent{ID: "dual", IP: "172.16.18.192", PublicIP: "111.18.246.93", IP6: "2409:8a70::55d4"}
	if got, _ := pickReverseAddr(d, dual, common.IPVersionIPv6); got != "2409:8a70::55d4" {
		t.Errorf("v6 任务双栈节点回程应取 IPv6，避免 -6 解析 v4 失败: got=%q", got)
	}
	if got, _ := pickReverseAddr(d, dual, common.IPVersionIPv4); got != "111.18.246.93" {
		t.Errorf("v4 任务回程应取 IPv4 公网出口: got=%q", got)
	}
}

// 端到端：v6 互拨任务故障触发双向 MTR，回程指令的 target 必须是 IPv6 地址。
// 复现截图问题：源节点双栈（v4 内网 + v6），v6 任务回程不能误用 v4 公网出口，
// 否则 Agent 用 mtr -6 解析 v4 地址会报 "Address family for hostname not supported"。
func TestPushIncidentMTRIPv6ReverseTarget(t *testing.T) {
	d := defaultData()
	d.Settings.ReversePublic = true
	// 源节点（西安宽带移动场景）：v4 内网 + 公网出口 + IPv6
	src := &common.Agent{ID: "src", IP: "172.16.18.192", PublicIP: "111.18.246.93", IP6: "2409:8a70:2c11::55d4", HasMTR: true}
	tgt := &common.Agent{ID: "tgt", IP6: "2409:8a70:2c11:b5e0::b1", HasMTR: true}
	d.Agents["src"] = src
	d.Agents["tgt"] = tgt
	task := &common.Task{ID: "t1", Name: "互拨 西安宽带移动→宝鸡宽带移动 v6", Type: "ping",
		Target: "node:tgt", Sources: []string{"src"}, IPVersion: common.IPVersionIPv6}
	inc := &common.Incident{ID: "inc1", TaskID: "t1"}

	pushIncidentMTR(d, task, src, "2409:8a70:2c11:b5e0::b1", inc)

	// 去程：源 → 目标 v6
	fwd := d.Commands["src"]
	if len(fwd) != 1 || fwd[0].Direction != "forward" || fwd[0].IPVersion != common.IPVersionIPv6 {
		t.Fatalf("去程指令异常: %+v", fwd)
	}
	// 回程：目标 → 源，target 必须是 IPv6（不能是 111.18.246.93）
	rev := d.Commands["tgt"]
	if len(rev) != 1 {
		t.Fatalf("回程指令数量异常: %d", len(rev))
	}
	rc := rev[0]
	if rc.Direction != "reverse" || rc.IPVersion != common.IPVersionIPv6 {
		t.Errorf("回程指令方向/地址族异常: %+v", rc)
	}
	if !strings.Contains(rc.Target, ":") {
		t.Errorf("v6 互拨回程目标必须是 IPv6，实际=%q（截图问题：误用 v4 公网出口会 mtr -6 解析失败）", rc.Target)
	}
	if rc.Target != "2409:8a70:2c11::55d4" {
		t.Errorf("回程目标应为源节点 IPv6: got=%q", rc.Target)
	}
	if strings.Contains(inc.ReverseTarget, "111.18.246.93") {
		t.Errorf("回程展示不应出现 v4 地址: %q", inc.ReverseTarget)
	}
}
