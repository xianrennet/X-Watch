//go:build windows

package agent

import (
	"encoding/json"
	"testing"
)

// TestParseLHMTemps 回归：LHM/OHM 的 data.json 传感器树归类。
// 关键点：SensorId 形如 /intelcpu/0、/nvidiagpu/0、/hdd/0，必须按包含匹配归类，
// 早期用 '/cpu' 字面量导致 CPU 温度全丢（还会被算进主板）。
func TestParseLHMTemps(t *testing.T) {
	const sample = `{"id":0,"Text":"Sensor","Children":[{"id":1,"Text":"HZ-SM-2016","Children":[
{"id":2,"Text":"Intel Xeon E5606","Children":[{"id":3,"Text":"Temperatures","Children":[
 {"id":4,"Text":"CPU Core #1","Type":"Temperature","SensorId":"/intelcpu/0/temperature/0","Value":"20.0 °C","RawValue":20.0},
 {"id":5,"Text":"CPU Core #2","Type":"Temperature","SensorId":"/intelcpu/0/temperature/1","Value":"25.0 °C","RawValue":25.0}]}]},
{"id":6,"Text":"NVIDIA GeForce GTX 1080","Children":[{"id":7,"Text":"Temperatures","Children":[
 {"id":8,"Text":"GPU Core","Type":"Temperature","SensorId":"/nvidiagpu/0/temperature/0","Value":"61.0 °C","RawValue":61.0}]}]},
{"id":9,"Text":"Samsung SSD 860","Children":[{"id":10,"Text":"Temperatures","Children":[
 {"id":11,"Text":"Temperature","Type":"Temperature","SensorId":"/hdd/0/temperature/0","Value":"38.0 °C","RawValue":38.0}]}]},
{"id":12,"Text":"Nuvoton NCT6797D","Children":[{"id":13,"Text":"Temperatures","Children":[
 {"id":14,"Text":"Motherboard","Type":"Temperature","SensorId":"/lpc/nct6797d/temperature/0","Value":"33.0 °C","RawValue":33.0}]}]}
]}]}`
	var root lhmNode
	if err := json.Unmarshal([]byte(sample), &root); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	got := parseLHMTemps(root)
	want := lhmTemps{CPU: 25, GPU: 61, Board: 33, Disk: 38}
	if got != want {
		t.Fatalf("parseLHMTemps = %+v, want %+v", got, want)
	}
}

// TestLHMTempValue 各种取值格式（RawValue / 文本单位 / 逗号小数点 / 越界值）。
func TestLHMTempValue(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	cases := []struct {
		name string
		node lhmNode
		want float64
		ok   bool
	}{
		{"RawValue", lhmNode{RawValue: f(41.5), Value: "41.5 °C"}, 41.5, true},
		{"文本带单位", lhmNode{Value: "38.0 °C"}, 38, true},
		{"逗号小数点", lhmNode{Value: "20,5 °C"}, 20.5, true},
		{"无值", lhmNode{Value: ""}, 0, false},
		{"零值无效", lhmNode{Value: "0.0 °C"}, 0, false},
		{"越界无效", lhmNode{Value: "151.0 °C"}, 0, false},
		{"负值无效", lhmNode{Value: "-5.0 °C"}, 0, false},
	}
	for _, c := range cases {
		got, ok := lhmTempValue(c.node)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("%s: got (%.1f,%v), want (%.1f,%v)", c.name, got, ok, c.want, c.ok)
		}
	}
}

// TestParseLHMTempsAMD AMD 平台：/amdcpu、/gpu-amd 也要正确归类。
func TestParseLHMTempsAMD(t *testing.T) {
	const sample = `{"id":0,"Text":"Sensor","Children":[
{"id":1,"Text":"AMD Ryzen 9 5900X","Children":[
 {"id":2,"Text":"Core (Tctl/Tdie)","Type":"Temperature","SensorId":"/amdcpu/0/temperature/2","Value":"48.0 °C","RawValue":48.0}]},
{"id":3,"Text":"AMD Radeon RX 6800","Children":[
 {"id":4,"Text":"GPU Core","Type":"Temperature","SensorId":"/gpu-amd/0/temperature/0","Value":"55.0 °C","RawValue":55.0}]}]}`
	var root lhmNode
	if err := json.Unmarshal([]byte(sample), &root); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	got := parseLHMTemps(root)
	if got.CPU != 48 || got.GPU != 55 || got.Board != 0 || got.Disk != 0 {
		t.Fatalf("AMD 归类错误: %+v", got)
	}
}
