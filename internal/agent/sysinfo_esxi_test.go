//go:build linux

package agent

import "testing"

func TestParseESXiSensors(t *testing.T) {
	out := `Sensor  Name                 Reading  Unit       Status
1       CPU1 Temperature      41       degrees C  OK
2       CPU2 Temperature      39       degrees C  OK
3       System Board Temp     32       degrees C  OK
4       GPU1 Temp             55       degrees C  OK
5       SAS HDD Temp          36       degrees C  OK
6       System Fan #1         4800     RPM        OK`
	got := parseESXiSensors(out)
	if got[0] != 41 {
		t.Errorf("CPU temp = %v, want 41", got[0])
	}
	if got[1] != 55 {
		t.Errorf("GPU temp = %v, want 55", got[1])
	}
	if got[2] != 32 {
		t.Errorf("Board temp = %v, want 32", got[2])
	}
	if got[3] != 36 {
		t.Errorf("Disk temp = %v, want 36", got[3])
	}
}

func TestESXiHelpers(t *testing.T) {
	if v := esxiNum("1,234 Bytes"); v != 1234 {
		t.Errorf("esxiNum = %d, want 1234", v)
	}
	if v := parseSizeGB("1024.00 GB"); v != 1024*1024*1024*1024 {
		t.Errorf("parseSizeGB = %d", v)
	}
	if v := parseSizeGB("512.00 MB"); v != 512*1024*1024 {
		t.Errorf("parseSizeGB MB = %d", v)
	}
	vals := esxiFirstColumnValues(`Name  PCI  Driver  Link
vmnic0 0000:01:00.0 ixgbe Up
vmnic1 0000:01:00.1 ixgbe Down`, 4)
	if len(vals) != 2 || vals[0] != "vmnic0" || vals[1] != "vmnic1" {
		t.Errorf("esxiFirstColumnValues = %v", vals)
	}
}
