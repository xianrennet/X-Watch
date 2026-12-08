//go:build linux

package agent

import "testing"

func TestParseLMSensorsU(t *testing.T) {
	out := `coretemp-isa-0000:
  Adapter: ISA adapter
  Package id 0:  +52.0°C
  temp1_input: 52.000
  temp2_input: 49.500
  temp1_max: 80.000

amdgpu-pci-0700:
  temp1_input: 61.000

nct6798-isa-0290:
  temp1_input: 38.000
  temp2_input: 41.000

nvme-pci-0400:
  temp1_input: 45.000
`
	v := parseLMSensorsU(out)
	if v[0] != 52 { // CPU
		t.Errorf("CPU = %v, want 52", v[0])
	}
	if v[1] != 61 { // GPU
		t.Errorf("GPU = %v, want 61", v[1])
	}
	if v[2] != 41 { // 主板 nct6798 取最大
		t.Errorf("Board = %v, want 41", v[2])
	}
	if v[3] != 45 { // 硬盘
		t.Errorf("Disk = %v, want 45", v[3])
	}
}

func TestParseLMSensorsPlain(t *testing.T) {
	out := `coretemp-isa-0000
Adapter: ISA adapter
Package id 0:  +53.0°C  (high = +80.0°C, crit = +100.0°C)
Core 0:        +50.0°C  (high = +80.0°C, crit = +100.0°C)

amdgpu-pci-0700
Adapter: PCI adapter
edge:         +60.0°C  (crit = +100.0°C)

nct6798-isa-0290
Adapter: ISA adapter
SYSTIN:       +39.0°C  (high = +80.0°C)

nvme-pci-0400
Adapter: PCI adapter
Composite:    +44.0°C
`
	v := parseLMSensorsPlain(out)
	if v[0] != 53 || v[1] != 60 || v[2] != 39 || v[3] != 44 {
		t.Fatalf("plain parse = %v, want [53 60 39 44]", v)
	}
}

func TestLMChipClass(t *testing.T) {
	cases := map[string]int{
		"coretemp-isa-0000": 0,
		"k10temp-pci-00c3":  0,
		"amdgpu-pci-0700":   1,
		"nvidia-pci-0000":   1,
		"nct6798-isa-0290":  2,
		"it8792-isa-0a60":   2,
		"nvme-pci-0400":     3,
		"drivetemp-scsi-0":  3,
		"unknown-chip":      -1,
	}
	for chip, want := range cases {
		if got := lmChipClass(chip); got != want {
			t.Errorf("lmChipClass(%q) = %d, want %d", chip, got, want)
		}
	}
	// 短词边界：nct6798 不应被 xe 误判为 GPU
	if lmChipClass("nct6798-isa-0290") == 1 {
		t.Fatal("nct6798 不应被 xe 误判为 GPU")
	}
}

func TestTempOrFallback(t *testing.T) {
	if got := tempOrFallback(50, 40); got != 50 {
		t.Errorf("primary 优先: got %v", got)
	}
	if got := tempOrFallback(0, 40); got != 40 {
		t.Errorf("回退值: got %v", got)
	}
}

func TestParseSmartctlTemp(t *testing.T) {
	cases := []struct {
		in   string
		want float64
	}{
		// NVMe 智能日志
		{"Smart/Key_Value\nTemperature: 38 Celsius\nAvailable Spare: 100%", 38},
		{"temperature : 41 C\n", 41},
		// ATA 属性行：RAW 值在末列，可能带 Min/Max 后缀
		{"ID# ATTRIBUTE_NAME FLAG VALUE WORST THRESH TYPE UPDATED WHEN_FAILED RAW_VALUE\n194 Temperature_Celsius 0x0022 036 045 000 Old_age Always - 36 (0 12 0 0 0)", 36},
		{"190 Airflow_Temperature_Celsius 0x0022 060 053 045 Old_age Always - 41 (0 32 0 0 0)", 41},
		{"194 Temperature_Celsius 0x0000 000 000 000 Old_age Offline - 24", 24},
		{"Reallocated_Sector_Ct 0x0033 100 100 010 Pre-fail Always - 0\n", 0},
		{"", 0},
	}
	for _, c := range cases {
		if got := parseSmartctlTemp(c.in); got != c.want {
			t.Errorf("parseSmartctlTemp(%q)=%v, want %v", c.in, got, c.want)
		}
	}
}

func TestParseHddtempTemp(t *testing.T) {
	cases := []struct {
		in   string
		want float64
	}{
		{"/dev/sda: ST500DM002: 36°C", 36},
		{"/dev/sda: WDC WD10EZEX: 41 C", 41},
		{"36", 36},
		{"no temp", 0},
		{"", 0},
		{"200°C", 0},
	}
	for _, c := range cases {
		if got := parseHddtempTemp(c.in); got != c.want {
			t.Errorf("parseHddtempTemp(%q)=%v, want %v", c.in, got, c.want)
		}
	}
}
