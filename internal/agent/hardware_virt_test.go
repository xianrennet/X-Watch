package agent

import "testing"

// TestDetectVirtKindCloud 回归：云厂商 DMI 只有自家品牌，必须能识别为虚拟机而非物理机。
func TestDetectVirtKindCloud(t *testing.T) {
	cases := []struct {
		name, want string
		parts      []string
	}{
		{"阿里云 ECS(Linux DMI)", "alibaba", []string{"Alibaba Cloud", "Alibaba Cloud ECS"}},
		{"阿里云 ECS(Windows WMI)", "alibaba", []string{"Alibaba Cloud", "ecs.g6.large"}},
		{"腾讯云 CVM", "tencent", []string{"Tencent Cloud", "CVM"}},
		{"华为云", "huawei", []string{"Huawei Cloud", "OpenStack Nova"}},
		{"火山引擎", "volcengine", []string{"Volcengine", "veLinux"}},
		{"火山引擎(字节)", "volcengine", []string{"Bytedance", "volcengine ECS"}},
		{"天翼云", "ctyun", []string{"CTyun", "CTyunOS"}},
		{"移动云", "cmcloud", []string{"ChinaMobile", "CMCloud"}},
		{"联通云", "unicom", []string{"ChinaUnicom", "Unicom Cloud"}},
		{"UCloud", "ucloud", []string{"UCloud", "UHost"}},
		{"京东云", "jdcloud", []string{"JDCloud", "JD Cloud"}},
		{"百度智能云", "baidu", []string{"Baidu", "Baidu Cloud"}},
		{"AWS EC2", "aws", []string{"Amazon EC2", "t3.micro"}},
		{"GCP", "gcp", []string{"Google", "Google Compute Engine"}},
		{"本地 KVM", "kvm", []string{"QEMU", "Standard PC (i440FX)"}},
		{"VMware", "vmware", []string{"VMware, Inc.", "VMware Virtual Platform"}},
		{"Hyper-V", "hyperv", []string{"Microsoft Corporation", "Virtual Machine"}},
		// 回归：KVM 宿主的 product_name 也叫 "KVM Virtual Machine"，
		// 必须先于 Hyper-V 的「virtual machine」启发式识别为 kvm。
		{"QEMU/KVM 虚拟机", "kvm", []string{"QEMU", "KVM Virtual Machine"}},
		{"KVM(含 qemu)", "kvm", []string{"QEMU", "Standard PC (Q35 + ICH9, 2009)"}},
		{"物理机 Dell", "physical", []string{"Dell Inc.", "PowerEdge R750"}},
		{"物理机 浪潮", "physical", []string{"Inspur", "NF5280M5"}},
		{"空值", "physical", []string{"", ""}},
	}
	for _, c := range cases {
		if got := detectVirtKind(c.parts...); got != c.want {
			t.Errorf("%s: detectVirtKind(%v)=%q，期望 %q", c.name, c.parts, got, c.want)
		}
	}
}

// TestParseMountInfo 回归：按 major:minor 映射挂载点，伪文件系统与 swap 被排除。
func TestParseMountInfo(t *testing.T) {
	const text = `22 1 253:0 / / rw,relatime - ext4 /dev/mapper/vg-root rw
23 22 253:1 / /boot rw,relatime - ext4 /dev/mapper/vg-boot rw
24 22 0:32 / /home rw,relatime - xfs /dev/sda4 rw
25 22 0:40 / /proc rw - proc proc rw
26 22 0:41 / /var/lib/docker/overlay2/x rw - overlay overlay rw
27 22 0:42 / /run/user/0 rw - tmpfs tmpfs rw
28 22 0:43 / /mnt/my\040disk rw - ext4 /dev/sdb1 rw
29 22 0:44 / /home rw,bind - ext4 /dev/sda4 rw
`
	got := parseMountInfo(text)
	want := map[string]string{
		"253:0": "/",
		"0:32":  "/home",
		"0:43":  "/mnt/my disk",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("parseMountInfo[%q]=%q，期望 %q", k, got[k], v)
		}
	}
	for _, k := range []string{"0:40", "0:41", "0:42"} {
		if v, ok := got[k]; ok {
			t.Errorf("伪文件系统 %s 不应出现，得到 %q", k, v)
		}
	}
	// /boot、/boot/efi 属于系统保留小分区，不参与磁盘展示
	if v, ok := got["253:1"]; ok {
		t.Errorf("/boot 不应出现，得到 %q", v)
	}

	// 设备名映射：dm-0 挂 /，sda4 的 bind mount 保留最短路径 /home
	dev := mergeDevMounts(map[string]string{"253:0": "dm-0", "253:1": "dm-1", "0:32": "sda4", "0:43": "sdb1"},
		got)
	if dev["dm-0"] != "/" || dev["sda4"] != "/home" || dev["sdb1"] != "/mnt/my disk" {
		t.Errorf("设备→挂载点映射异常: %#v", dev)
	}
	if _, ok := dev["dm-1"]; ok {
		t.Errorf("/boot 对应的 dm-1 不应出现: %#v", dev)
	}
}
