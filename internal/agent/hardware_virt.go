package agent

// 虚拟化类型识别：厂商 / 型号 / BIOS 等标识字符串 → 运行环境标签。
// 与平台无关，单独成文件以便在任意平台跑单元测试。
//
// 排序原则：云厂商优先于通用虚拟化厂商。阿里云 / 腾讯云等 ECS 的 DMI 里通常
// 只有自家品牌（如 sys_vendor=Alibaba Cloud、product_name=Alibaba Cloud ECS），
// 不带 KVM/QEMU 字样，若不单独识别就会被误判成物理机。

import "strings"

// detectVirtKind 依据一组标识字符串（厂商、型号、BIOS 厂商等）判断运行环境。
// 返回 physical / kvm / vmware / hyperv / xen / qemu / virtualbox / parallels /
// alibaba / tencent / huawei / volcengine / baidu / jdcloud / ucloud / qingcloud /
// ctyun / cmcloud / unicom / oracle / ibm / aws / gcp / openstack / vm。
func detectVirtKind(parts ...string) string {
	all := strings.ToLower(strings.Join(parts, " "))
	if strings.TrimSpace(all) == "" {
		return "physical"
	}
	switch {
	// ---------- 公有云（各家虚拟化底座多为 KVM/Xen，按云品牌展示更直观） ----------
	case strings.Contains(all, "alibaba"), strings.Contains(all, "aliyun"), strings.Contains(all, "ali cloud"):
		return "alibaba"
	case strings.Contains(all, "tencent cloud"), strings.Contains(all, "qcloud"), strings.Contains(all, "tencentcloud"):
		return "tencent"
	case strings.Contains(all, "huawei cloud"), strings.Contains(all, "hwcloud"):
		return "huawei"
	case strings.Contains(all, "volcengine"), strings.Contains(all, "volces"), strings.Contains(all, "bytedance"):
		return "volcengine" // 火山引擎（字节跳动）
	case strings.Contains(all, "baidu"), strings.Contains(all, "bce cloud"):
		return "baidu"
	case strings.Contains(all, "jdcloud"), strings.Contains(all, "jd cloud"), strings.Contains(all, "jd.com"):
		return "jdcloud"
	case strings.Contains(all, "ucloud"):
		return "ucloud"
	case strings.Contains(all, "qingcloud"), strings.Contains(all, "qing cloud"):
		return "qingcloud"
	case strings.Contains(all, "ctyun"), strings.Contains(all, "ctcloud"), strings.Contains(all, "chinatelecom"),
		strings.Contains(all, "esurfing"):
		return "ctyun" // 天翼云
	case strings.Contains(all, "chinamobile"), strings.Contains(all, "cmcloud"), strings.Contains(all, "hecloud"):
		return "cmcloud" // 移动云
	case strings.Contains(all, "chinaunicom"), strings.Contains(all, "unicom cloud"):
		return "unicom" // 联通云
	case strings.Contains(all, "oraclecloud"), strings.Contains(all, "oracle cloud"), strings.Contains(all, "oracle vm"):
		return "oracle"
	case strings.Contains(all, "ibm cloud"), strings.Contains(all, "softlayer"):
		return "ibm"
	case strings.Contains(all, "amazon ec2"), strings.Contains(all, "amazon.com"), strings.Contains(all, "aws ec2"):
		return "aws"
	case strings.Contains(all, "google compute engine"), strings.Contains(all, "google cloud"):
		return "gcp"
	case strings.Contains(all, "openstack"):
		return "openstack"
	// ---------- 本地虚拟化平台 ----------
	case strings.Contains(all, "vmware"), strings.Contains(all, "esxi"):
		return "vmware"
	case strings.Contains(all, "virtualbox"), strings.Contains(all, "innotek"):
		return "virtualbox"
	case strings.Contains(all, "parallels"):
		return "parallels"
	case strings.Contains(all, "xen"):
		return "xen"
	case strings.Contains(all, "kvm"), strings.Contains(all, "qemu"), strings.Contains(all, "bochs"),
		strings.Contains(all, "seabios"): // 未标注品牌的 KVM 云主机常见 BIOS 标识
		// KVM/QEMU 必须先于下面的「virtual machine」启发式判断：很多 KVM 宿主的
		// product_name 就叫 "KVM Virtual Machine"（QEMU/KVM 虚拟机），若 Hyper-V
		// 启发式先行会把它们误判成 Hyper-V。
		return "kvm"
	case strings.Contains(all, "hyper-v"), strings.Contains(all, "virtual machine"):
		// Hyper-V 客户机：product_name 固定为 Virtual Machine；Azure 的型号也是 Virtual Machine。
		return "hyperv"
	}
	return "physical"
}

// genericVirtVendor 判断厂商/型号是否为「未填写的通用值」，
// 这类机器上若检测到 Hypervisor 存在，说明大概率是虚拟化环境而非品牌物理机。
func genericVirtVendor(s string) bool {
	l := strings.ToLower(strings.TrimSpace(s))
	if l == "" {
		return true
	}
	for _, g := range []string{"system manufacturer", "system product", "to be filled", "o.e.m", "oem", "default string", "not specified", "unknown"} {
		if strings.Contains(l, g) {
			return true
		}
	}
	return false
}
