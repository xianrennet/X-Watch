//go:build !windows

package svc

import "testing"

// TestInitSystem 只校验返回值为已知类型之一（结果取决于运行主机，不做硬断言）。
func TestInitSystem(t *testing.T) {
	got := initSystem()
	if got != "systemd" && got != "openrc" && got != "esxi" && got != "openwrt" && got != "none" {
		t.Fatalf("initSystem() = %q, want systemd/openrc/esxi/openwrt/none", got)
	}
	t.Logf("detected init system: %s", got)
}

func TestPlatformOK(t *testing.T) {
	want := initSystem() != "none"
	if got := platformOK(); got != want {
		t.Fatalf("platformOK() = %v, want %v", got, want)
	}
}
