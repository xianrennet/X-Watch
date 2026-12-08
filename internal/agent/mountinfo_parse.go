package agent

// /proc/self/mountinfo 解析：把 major:minor 换算成挂载点，供 Linux 磁盘图表使用。
// 逻辑与平台无关（仅字符串处理），单独成文件以便在任意平台跑单元测试。

import "strings"

// parseMountInfo 解析 /proc/self/mountinfo 文本，返回 major:minor → 挂载点。
// 同一设备被多次挂载（bind mount）时保留路径最短的挂载点。
func parseMountInfo(text string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		i := strings.Index(line, " - ")
		if i < 0 {
			continue
		}
		pre := strings.Fields(line[:i])
		post := strings.Fields(line[i+3:])
		if len(pre) < 5 || len(post) < 1 {
			continue
		}
		if pseudoFSType(post[0]) {
			continue
		}
		majmin, mp := pre[2], unescapeMountPath(pre[4])
		if mp == "" || isSystemMountPoint(mp) {
			continue
		}
		if old, ok := out[majmin]; ok && len(old) <= len(mp) {
			continue
		}
		out[majmin] = mp
	}
	return out
}

// isSystemMountPoint 判断是否为系统保留的小分区（/boot、/boot/efi、/efi 等）。
// 这类分区容量只有几百 MB、平时几乎没有读写，列在磁盘使用与 IO 里只会干扰阅读，
// 统一不展示；根分区永远保留。
func isSystemMountPoint(mp string) bool {
	p := strings.TrimSuffix(mp, "/")
	if p == "" || mp == "/" {
		return false
	}
	if p == "/efi" {
		return true
	}
	return p == "/boot" || strings.HasPrefix(p, "/boot/")
}

// mergeDevMounts 把 major:minor 挂载点映射换算成设备名映射。
func mergeDevMounts(devByMajMin, mounts map[string]string) map[string]string {
	out := map[string]string{}
	for majmin, mp := range mounts {
		if dev, ok := devByMajMin[majmin]; ok {
			out[dev] = mp
		}
	}
	return out
}

// pseudoFSType 判断是否为虚拟/伪文件系统（不占真实磁盘空间，不参与磁盘统计）。
func pseudoFSType(fs string) bool {
	fs = strings.ToLower(fs)
	if strings.HasPrefix(fs, "fuse") || strings.HasPrefix(fs, "nfs") || strings.HasPrefix(fs, "9p") ||
		strings.HasPrefix(fs, "cifs") || strings.HasPrefix(fs, "smb") {
		return true
	}
	switch fs {
	case "proc", "sysfs", "devtmpfs", "devpts", "tmpfs", "cgroup", "cgroup2", "securityfs",
		"pstore", "efivarfs", "bpf", "debugfs", "tracefs", "configfs", "fusectl", "mqueue",
		"hugetlbfs", "binfmt_misc", "autofs", "overlay", "squashfs", "iso9660", "ramfs",
		"nsfs", "rpc_pipefs", "selinuxfs", "swap", "zfs", "none", "rootfs", "aufs":
		return true
	}
	return false
}

// unescapeMountPath 还原 mountinfo 里 \040 这类八进制转义（空格最常出现在挂载点中）。
func unescapeMountPath(s string) string {
	if !strings.Contains(s, "\\") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) && isOctal(s[i+1]) && isOctal(s[i+2]) && isOctal(s[i+3]) {
			b.WriteByte((s[i+1]-'0')<<6 | (s[i+2]-'0')<<3 | (s[i+3] - '0'))
			i += 3
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isOctal(c byte) bool { return c >= '0' && c <= '7' }
