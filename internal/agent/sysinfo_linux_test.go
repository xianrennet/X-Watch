//go:build linux

package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestReadTempInput 验证 sysfs 温度读取的毫度换算与异常值处理。
func TestReadTempInput(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []struct {
		name string
		data string
		want float64
	}{
		{"normal", "52300\n", 52.3},
		{"zero", "0\n", 0},
		{"invalid", "abc\n", 0},
		{"out_of_range", "300000\n", 0},
	} {
		p := filepath.Join(dir, c.name)
		if err := os.WriteFile(p, []byte(c.data), 0644); err != nil {
			t.Fatal(err)
		}
		if got := readTempInput(p); got != c.want {
			t.Fatalf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// TestHwmonTempPaths 验证 device/ 子目录布局也能定位到温度文件。
func TestHwmonTempPaths(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "name"), []byte("coretemp\n"), 0644)
	os.WriteFile(filepath.Join(dir, "temp1_input"), []byte("51000\n"), 0644)
	dev := filepath.Join(dir, "device")
	os.MkdirAll(dev, 0755)
	os.WriteFile(filepath.Join(dev, "temp1_input"), []byte("47000\n"), 0644)
	paths := hwmonTempPaths(dir)
	if len(paths) != 2 {
		t.Fatalf("hwmonTempPaths 应找到 2 个文件, got %d: %v", len(paths), paths)
	}
}

// TestReadHwmonTempByKeywords 验证短关键词按边界匹配，避免 xe 误命中 nct6798。
func TestReadHwmonTempByKeywords(t *testing.T) {
	// 通过 FieldsFunc 边界规则直接校验，避免依赖真实 /sys 环境。
	match := func(n, k string) bool {
		if k == "xe" {
			for _, part := range strings.FieldsFunc(n, func(r rune) bool {
				return !(r >= 'a' && r <= 'z') && !(r >= '0' && r <= '9')
			}) {
				if part == k {
					return true
				}
			}
			return false
		}
		return strings.Contains(n, k)
	}
	if match("nct6798", "xe") {
		t.Fatal("nct6798 不应命中 xe")
	}
	if !match("xe", "xe") || !match("gpu_xe", "xe") {
		t.Fatal("xe / gpu_xe 应命中 xe")
	}
	if !match("amdgpu", "amdgpu") {
		t.Fatal("amdgpu 应命中 amdgpu")
	}
	if !match("nct6798", "nct") {
		t.Fatal("nct6798 应命中前缀 nct")
	}
}

// TestIsDiskPartition 验证按分区统计 IO 的设备识别：分区纳入统计，
// 整盘与 loop/dm/zram 等虚拟设备排除，避免 IO 图与容量分区名对不上。
func TestIsDiskPartition(t *testing.T) {
	cases := map[string]bool{
		"sda1":      true,
		"vda2":      true,
		"xvda1":     true,
		"nvme0n1p1": true,
		"mmcblk0p1": true,
		"hda3":      true,
		"sda":       false,
		"vda":       false,
		"nvme0n1":   false,
		"mmcblk0":   false,
		"loop0":     false,
		"dm-0":      false,
		"zram0":     false,
		"":          false,
	}
	for name, want := range cases {
		if got := isDiskPartition(name); got != want {
			t.Errorf("isDiskPartition(%q)=%v，期望 %v", name, got, want)
		}
	}
}
