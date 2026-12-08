package agent

// 磁盘健康文本解析的单元测试。解析逻辑在 hardware_parse.go（与平台无关），
// 因此可在任意平台上运行，不依赖 sysfs 或外部命令。

import "testing"

const smartctlATA = `smartctl 7.4 2023-08-01 r5530 [x86_64-linux-6.1.0] (local build)
Copyright (C) 2002-23, Bruce Allen, Christian Franke, www.smartmontools.org

=== START OF INFORMATION SECTION ===
Model Family:     Samsung based SSDs
Device Model:     Samsung SSD 860 EVO 500GB
Serial Number:    S3Z1NB0K123456

=== START OF READ SMART DATA SECTION ===
SMART overall-health self-assessment test result: PASSED

SMART Attributes Data Structure revision number: 1
ID# ATTRIBUTE_NAME          FLAG     VALUE WORST THRESH TYPE      UPDATED  WHEN_FAILED RAW_VALUE
  5 Reallocated_Sector_Ct   0x0033   100   100   010    Pre-fail  Always       -       0
  9 Power_On_Hours          0x0032   099   099   000    Old_age   Always       -       12345
194 Temperature_Celsius     0x0022   067   049   000    Old_age   Always       -       33 (Min/Max 20/45)
231 SSD_Life_Left           0x0013   098   098   000    Pre-fail  Always       -       98
`

const smartctlNVMe = `smartctl 7.4 2023-08-01 r5530 [x86_64-linux-6.1.0] (local build)

=== START OF INFORMATION SECTION ===
Model Number:                       Samsung SSD 980 PRO 1TB

=== START OF SMART DATA SECTION ===
SMART overall-health self-assessment test result: PASSED

SMART/Health Information (NVMe Log 0x02)
Critical Warning:                   0x00
Temperature:                        38 Celsius
Available Spare:                    100%
Percentage Used:                    3%
Data Units Read:                    12,345,678 [6.32 TB]
Power On Hours:                     1,234
Power Cycles:                       56
`

// TestParseSmartctlHealthATA 验证从 ATA 属性表提取型号/健康/通电小时/温度/寿命。
func TestParseSmartctlHealthATA(t *testing.T) {
	dh := parseSmartctlHealth(smartctlATA)
	if dh.Model != "Samsung SSD 860 EVO 500GB" {
		t.Fatalf("型号解析错误：%q", dh.Model)
	}
	if dh.Health != "PASSED" {
		t.Fatalf("健康判定错误：%q", dh.Health)
	}
	if dh.Hours != 12345 {
		t.Fatalf("通电小时错误：%d", dh.Hours)
	}
	if dh.Temp != 33 {
		t.Fatalf("温度错误：%v", dh.Temp)
	}
	if dh.LifeLeft != 98 {
		t.Fatalf("剩余寿命错误：%d", dh.LifeLeft)
	}
}

// TestParseSmartctlHealthNVMe 验证 NVMe 智能日志：Power On Hours 带千位分隔符、
// Percentage Used 需换算成剩余寿命（100-used）。
func TestParseSmartctlHealthNVMe(t *testing.T) {
	dh := parseSmartctlHealth(smartctlNVMe)
	if dh.Model != "Samsung SSD 980 PRO 1TB" {
		t.Fatalf("型号解析错误：%q", dh.Model)
	}
	if dh.Health != "PASSED" {
		t.Fatalf("健康判定错误：%q", dh.Health)
	}
	if dh.Hours != 1234 {
		t.Fatalf("通电小时应忽略千位分隔符：%d", dh.Hours)
	}
	if dh.Temp != 38 {
		t.Fatalf("温度错误：%v", dh.Temp)
	}
	if dh.LifeLeft != 97 {
		t.Fatalf("剩余寿命应为 100-3=97：%d", dh.LifeLeft)
	}
}

// TestParseSmartctlHealthFailed 验证失败判定与空输入不会 panic。
func TestParseSmartctlHealthFailed(t *testing.T) {
	const out = "SMART overall-health self-assessment test result: FAILED!\nDevice Model: BAD DISK\n"
	dh := parseSmartctlHealth(out)
	if dh.Health != "FAILED" {
		t.Fatalf("应判定为 FAILED：%q", dh.Health)
	}
	if dh2 := parseSmartctlHealth(""); dh2.Health != "" {
		t.Fatalf("空输入不应产生健康判定：%q", dh2.Health)
	}
}

// TestAtoiSafe 验证千位分隔符与尾随单位的容错。
func TestAtoiSafe(t *testing.T) {
	cases := map[string]int{
		"1,234":              1234,
		"12345":              12345,
		"36 (Min/Max 20/45)": 36,
		"(0 0 0)":            0,
		"":                   0,
		"-5":                 0,
	}
	for in, want := range cases {
		if got := atoiSafe(in); got != want {
			t.Fatalf("atoiSafe(%q)=%d，期望 %d", in, got, want)
		}
	}
}

// TestFirstIntFloat 验证 "Key: value" 形式的取值。
func TestFirstIntFloat(t *testing.T) {
	if v := firstInt("Power On Hours:                     1,234"); v != 1234 {
		t.Fatalf("firstInt=%d", v)
	}
	if v := firstInt("Percentage Used:                    3%"); v != 3 {
		t.Fatalf("firstInt=%% 形式失败：%d", v)
	}
	if v := firstFloat("Temperature:                        38 Celsius"); v != 38 {
		t.Fatalf("firstFloat=%v", v)
	}
}

// TestParseDmidecodeMemory 回归：解析 dmidecode -t 17，跳过空槽，运行频率优先于标称频率。
func TestParseDmidecodeMemory(t *testing.T) {
	const out = `# dmidecode 3.4
Handle 0x0010, DMI type 17, 40 bytes
Memory Device
	Total Width: 64 bits
	Size: 32 GB
	Locator: DIMM 0
	Type: DDR5
	Speed: 4800 MT/s
	Configured Memory Speed: 4000 MT/s

Handle 0x0011, DMI type 17, 40 bytes
Memory Device
	Size: 16 GB
	Locator: DIMM 1
	Type: DDR4
	Speed: 3200 MT/s

Handle 0x0012, DMI type 17, 40 bytes
Memory Device
	Size: No Module Installed
	Locator: DIMM 2
	Type: Unknown
	Speed: Unknown
`
	mods := parseDmidecodeMemory(out)
	if len(mods) != 2 {
		t.Fatalf("解析到 %d 根内存，期望 2: %#v", len(mods), mods)
	}
	if mods[0].Size != 32<<30 || mods[0].Speed != 4000 || mods[0].Type != "DDR5" || mods[0].Slot != "DIMM 0" {
		t.Errorf("第 1 根解析异常: %#v", mods[0])
	}
	if mods[1].Size != 16<<30 || mods[1].Speed != 3200 || mods[1].Type != "DDR4" {
		t.Errorf("第 2 根解析异常: %#v", mods[1])
	}
}

// TestMemoryTypeName 覆盖常见 SMBIOS 内存类型编号。
func TestMemoryTypeName(t *testing.T) {
	for code, want := range map[uint32]string{24: "DDR3", 26: "DDR4", 34: "DDR5", 35: "LPDDR5", 0: ""} {
		if got := memoryTypeName(code); got != want {
			t.Errorf("memoryTypeName(%d)=%q，期望 %q", code, got, want)
		}
	}
}

// TestJoinModelParts 回归：品牌+型号拼接，过滤组装机/虚拟机占位串。
func TestJoinModelParts(t *testing.T) {
	cases := []struct {
		in   []string
		want string
	}{
		{[]string{"Dell Inc.", "PowerEdge R740"}, "Dell Inc. PowerEdge R740"},
		{[]string{"To Be Filled By O.E.M.", "B550M"}, "B550M"},
		{[]string{"System manufacturer", "System Product Name"}, ""},
		{[]string{"Default string", "", "None"}, ""},
		{[]string{"lenovo", "ThinkCentre M920x"}, "lenovo ThinkCentre M920x"},
	}
	for _, c := range cases {
		if got := joinModelParts(c.in...); got != c.want {
			t.Errorf("joinModelParts(%v)=%q，期望 %q", c.in, got, c.want)
		}
	}
}
