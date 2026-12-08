package agent

// 磁盘健康（SMART）文本解析：与平台无关，Linux 直接解析 smartctl 输出，
// 单独成文件是为了让解析逻辑能在任意平台跑单元测试（不依赖 sysfs / 外部命令）。

import (
	"strconv"
	"strings"

	"x-watch/internal/common"
)

// parseSmartctlHealth 解析 smartctl -H -A -i 输出，提取型号、健康判定、通电小时、
// 温度与 SSD/NVMe 剩余寿命。ATA 属性行与 NVMe 智能日志两种格式都兼容。
func parseSmartctlHealth(out string) common.DiskHealth {
	dh := common.DiskHealth{}
	for _, line := range strings.Split(out, "\n") {
		l := strings.TrimSpace(line)
		low := strings.ToLower(l)
		switch {
		case strings.HasPrefix(l, "Device Model:"), strings.HasPrefix(l, "Model Number:"),
			strings.HasPrefix(l, "Product:"), strings.HasPrefix(l, "Model Family:"):
			// Model Family 是兜底：真实型号优先（Device Model > Model Number > Product > Model Family）
			if dh.Model == "" || strings.HasPrefix(l, "Device Model:") {
				if i := strings.Index(l, ":"); i > 0 {
					if v := strings.TrimSpace(l[i+1:]); v != "" {
						dh.Model = v
					}
				}
			}
		case strings.Contains(low, "overall-health self-assessment test result"):
			i := strings.Index(l, ":")
			if i < 0 {
				continue
			}
			v := strings.ToUpper(l[i+1:])
			switch {
			case strings.Contains(v, "PASSED"), strings.Contains(v, "OK"):
				dh.Health = "PASSED"
			case strings.Contains(v, "FAILED"):
				dh.Health = "FAILED"
			default:
				dh.Health = "UNKNOWN"
			}
		case strings.HasPrefix(l, "Power On Hours:"):
			dh.Hours = firstInt(l)
		case strings.HasPrefix(l, "Percentage Used:"):
			if v := firstInt(l); v >= 0 && v <= 100 {
				dh.LifeLeft = 100 - v
			}
		case strings.HasPrefix(l, "Temperature:"):
			if v := firstFloat(l); v > 0 && v < 100 {
				dh.Temp = v
			}
		}
	}
	// ATA 属性表：ID ATTRIBUTE_NAME FLAG VALUE WORST THRESH TYPE UPDATED WHEN_FAILED RAW_VALUE
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(strings.TrimSpace(line))
		if len(f) < 10 {
			continue
		}
		if _, err := strconv.Atoi(f[0]); err != nil {
			continue
		}
		name := strings.ToLower(f[1])
		raw := f[9]
		switch name {
		case "power_on_hours":
			if dh.Hours == 0 {
				dh.Hours = atoiSafe(raw)
			}
		case "ssd_life_left", "percent_lifetime_remain", "media_wearout_indicator":
			// 这三个属性的 RAW 值都是「剩余百分比」，100 = 全新
			if dh.LifeLeft == 0 {
				if v := atoiSafe(raw); v > 0 && v <= 100 {
					dh.LifeLeft = v
				}
			}
		case "temperature_celsius", "airflow_temperature_celsius":
			if dh.Temp == 0 {
				if v, err := strconv.ParseFloat(strings.Trim(raw, "°CcC"), 64); err == nil && v > 0 && v < 100 {
					dh.Temp = v
				}
			}
		}
	}
	return dh
}

// firstInt 取 "Key: 1,234" 形式行里冒号后的第一个整数（忽略千位分隔符）。
func firstInt(line string) int {
	i := strings.Index(line, ":")
	if i < 0 {
		return 0
	}
	return atoiSafe(line[i+1:])
}

// firstFloat 取冒号后的第一个浮点数。
func firstFloat(line string) float64 {
	i := strings.Index(line, ":")
	if i < 0 {
		return 0
	}
	for _, tok := range strings.Fields(line[i+1:]) {
		if v, err := strconv.ParseFloat(strings.Trim(tok, "%°CcC,"), 64); err == nil {
			return v
		}
	}
	return 0
}

// atoiSafe 解析可能带千位分隔符/尾随单位的正整数，失败返回 0。
func atoiSafe(s string) int {
	s = strings.ReplaceAll(strings.TrimSpace(s), ",", "")
	if strings.HasPrefix(s, "-") { // 负值在 SMART RAW 里无意义，视为无效
		return 0
	}
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		} else if b.Len() > 0 {
			break
		}
	}
	v, err := strconv.Atoi(b.String())
	if err != nil || v < 0 {
		return 0
	}
	return v
}

// ---------- 内存条与 CPU 拓扑（平台无关的解析部分） ----------

// parseDmidecodeMemory 解析 `dmidecode -t 17`（Memory Device）输出，
// 提取每根内存条的容量、类型、运行频率与插槽。空槽 "No Module Installed" 跳过。
func parseDmidecodeMemory(out string) []common.MemModule {
	var mods []common.MemModule
	var cur *common.MemModule
	flush := func() {
		if cur != nil && cur.Size > 0 {
			mods = append(mods, *cur)
		}
		cur = nil
	}
	for _, line := range strings.Split(out, "\n") {
		l := strings.TrimSpace(line)
		if strings.HasPrefix(l, "Memory Device") {
			flush()
			cur = &common.MemModule{}
			continue
		}
		if cur == nil || l == "" {
			continue
		}
		i := strings.Index(l, ":")
		if i < 0 {
			continue
		}
		key, val := l[:i], strings.TrimSpace(l[i+1:])
		switch key {
		case "Size":
			cur.Size = parseMemSize(val)
		case "Type":
			if !strings.EqualFold(val, "Unknown") && !strings.EqualFold(val, "Other") {
				cur.Type = strings.ToUpper(val)
			}
		case "Speed":
			if cur.Speed == 0 {
				cur.Speed = atoiSafe(val)
			}
		case "Configured Memory Speed":
			// 实际运行频率优先（降频运行时与标称频率不同）
			if v := atoiSafe(val); v > 0 {
				cur.Speed = v
			}
		case "Locator":
			cur.Slot = val
		}
	}
	flush()
	return mods
}

// parseMemSize 解析 DMI 的容量写法：16384 MB / 16 GB / 8192 MB / 512 kB。
// 无法识别（No Module Installed / Unknown / [Not Specified]）返回 0。
func parseMemSize(s string) uint64 {
	f := strings.Fields(s)
	if len(f) < 2 {
		return 0
	}
	n, err := strconv.ParseUint(strings.Trim(f[0], ","), 10, 64)
	if err != nil || n == 0 {
		return 0
	}
	switch strings.ToUpper(f[1]) {
	case "TB":
		return n << 40
	case "GB":
		return n << 30
	case "MB":
		return n << 20
	case "KB":
		return n << 10
	}
	return 0
}

// memoryTypeName 把 SMBIOS 内存类型编号（Win32_PhysicalMemory.SMBIOSMemoryType）转成名称。
func memoryTypeName(code uint32) string {
	switch code {
	case 20:
		return "DDR"
	case 21:
		return "DDR2"
	case 22:
		return "DDR2 FB-DIMM"
	case 24:
		return "DDR3"
	case 26:
		return "DDR4"
	case 27:
		return "LPDDR"
	case 28:
		return "LPDDR2"
	case 29:
		return "LPDDR3"
	case 30:
		return "LPDDR4"
	case 34:
		return "DDR5"
	case 35:
		return "LPDDR5"
	}
	return ""
}

// genericModelParts 判断 DMI/WMI 里的整机型号字段是否为组装机 / 虚拟机常见占位串。
// 这类值（「To Be Filled By O.E.M.」「System Product Name」等）没有识别价值，返回 true。
func genericModelPart(s string) bool {
	t := strings.ToLower(strings.TrimSpace(s))
	switch t {
	case "", "none", "n/a", "na", "unknown", "undefined", "oem", "default", "0", "-":
		return true
	}
	for _, kw := range []string{
		"to be filled", "system product name", "system manufacturer", "default string",
		"not specified", "not present", "no enclosure", "all series", "xxx", "base board",
		"notebook", "to be set by o.e.m.",
	} {
		if strings.Contains(t, kw) {
			return true
		}
	}
	return false
}

// joinModelParts 拼接厂商 + 型号，过滤占位串；结果为空时返回空串。
func joinModelParts(parts ...string) string {
	var keep []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" || genericModelPart(p) {
			continue
		}
		keep = append(keep, p)
	}
	return strings.Join(keep, " ")
}
