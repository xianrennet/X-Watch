//go:build windows

package agent

import (
	"math"
	"testing"
)

func TestClassifySensor(t *testing.T) {
	cases := []struct {
		parent, ident, name, want string
	}{
		{"/intelcpu/0", "/intelcpu/0/temperature/0", "CPU Package", "cpu"},
		{"/amdcpu/0", "/amdcpu/0/temperature/2", "Core (Tctl/Tdie)", "cpu"},
		{"/nvidiagpu/0", "/nvidiagpu/0/temperature/0", "GPU Core", "gpu"},
		{"/gpu-amd/0", "/gpu-amd/0/temperature/0", "GPU Core", "gpu"},
		{"/hdd/0", "/hdd/0/temperature/0", "Temperature", "disk"},
		{"/nvme/0", "/nvme/0/temperature/0", "Temperature", "disk"},
		{"/lpc/nct6798d", "/lpc/nct6798d/temperature/2", "Motherboard", "board"},
		{"/ram/1", "/ram/1/temperature/0", "DIMM 1", ""}, // 内存温度不能当成主板
	}
	for _, c := range cases {
		if got := classifySensor(c.parent, c.ident, c.name); got != c.want {
			t.Errorf("classifySensor(%q,%q,%q)=%q, want %q", c.parent, c.ident, c.name, got, c.want)
		}
	}
}

func TestTenthKelvinToC(t *testing.T) {
	cases := []struct {
		in   uint32
		want float64
	}{{3132, 40.05}, {2732, 0.05}, {3731, 99.95}}
	for _, c := range cases {
		if got := tenthKelvinToC(c.in); math.Abs(got-c.want) > 1e-6 {
			t.Errorf("tenthKelvinToC(%d)=%v, want %v", c.in, got, c.want)
		}
	}
}

// TestNativeWMITempsSmoke 真实执行一次原生 WMI 查询：只要求不 panic、数值在合理范围。
// 具体能不能读到取决于主板是否提供 ACPI 热区 / 是否装了 LHM-OHM，因此不做非零断言。
func TestNativeWMITempsSmoke(t *testing.T) {
	res := readNativeWMITemps()
	t.Logf("native wmi: cpu=%.1f gpu=%.1f board=%.1f disk=%.1f sources=%v",
		res.CPU, res.GPU, res.Board, res.Disk, res.Sources)
	for name, v := range map[string]float64{"cpu": res.CPU, "gpu": res.GPU, "board": res.Board, "disk": res.Disk} {
		if v < 0 || v >= 150 {
			t.Errorf("%s out of range: %v", name, v)
		}
	}
}

// TestNativeDiskIOCtlSmoke 原生硬盘温度（IOCTL_STORAGE_QUERY_PROPERTY）。
// 非管理员 / 虚拟盘时返回 0 属正常。
func TestNativeDiskIOCtlSmoke(t *testing.T) {
	v := nativeDiskTempValue()
	t.Logf("native disk ioctl temp: %.1f", v)
	if v < 0 || v >= 150 {
		t.Errorf("disk temp out of range: %v", v)
	}
}
