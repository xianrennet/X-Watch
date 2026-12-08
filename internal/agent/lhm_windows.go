//go:build windows

// LibreHardwareMonitor / OpenHardwareMonitor 温度读取（HTTP 通道）。
//
// 背景：LHM 从 0.9 起已删除 WMI 提供程序，只保留自带的 HTTP 服务（默认 8085 端口）；
// 老版 LHM 与 OpenHardwareMonitor 则提供 root/LibreHardwareMonitor、
// root/OpenHardwareMonitor 命名空间的 Sensor 类。两条通道都需要，互不替代：
//   - WMI 通道：OHM 与老版 LHM（在 sysinfo_windows.go 的 PowerShell 脚本里）；
//   - HTTP 通道：新版 LHM（本文件），OHM 若开启 Web 服务也能用。
//
// 两者都要求监控软件以管理员身份运行，且不涉及任何内核驱动，不会触发杀软拦截。
package agent

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// lhmNode 是 data.json 的节点（硬件 / 类型分组 / 传感器共用同一结构）。
type lhmNode struct {
	ID       int       `json:"id"`
	Text     string    `json:"Text"`
	Value    string    `json:"Value"`
	RawValue *float64  `json:"RawValue"`
	Type     string    `json:"Type"`
	SensorID string    `json:"SensorId"`
	Children []lhmNode `json:"Children"`
}

// lhmTemps 各部件最高温度（°C，0 表示未取到）。
type lhmTemps struct {
	CPU, GPU, Board, Disk float64
}

// lhmDataURL 返回 data.json 地址，可用环境变量 X_WATCH_LHM_URL 覆盖（如改过端口）。
func lhmDataURL() string {
	if u := strings.TrimSpace(os.Getenv("X_WATCH_LHM_URL")); u != "" {
		return u
	}
	return "http://127.0.0.1:8085/data.json"
}

// fetchLHM 拉取并解析 data.json。
func fetchLHM() (lhmNode, error) {
	var root lhmNode
	cli := &http.Client{Timeout: 1500 * time.Millisecond}
	resp, err := cli.Get(lhmDataURL())
	if err != nil {
		return root, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return root, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(&root); err != nil {
		return root, fmt.Errorf("解析 data.json 失败: %w", err)
	}
	return root, nil
}

// readLHMHTTPTemps 读取各部件温度；接口不可用时全部返回 0。
func readLHMHTTPTemps() lhmTemps {
	root, err := fetchLHM()
	if err != nil {
		return lhmTemps{}
	}
	return parseLHMTemps(root)
}

// parseLHMTemps 遍历传感器树，按 SensorId / 名称路径归类取最大温度。
func parseLHMTemps(root lhmNode) lhmTemps {
	var t lhmTemps
	var walk func(n lhmNode, path string)
	walk = func(n lhmNode, path string) {
		p := path
		if n.Text != "" {
			p = path + "/" + strings.ToLower(n.Text)
		}
		if strings.EqualFold(n.Type, "Temperature") {
			if v, ok := lhmTempValue(n); ok {
				key := strings.ToLower(n.SensorID + " " + p)
				switch {
				case strings.Contains(key, "cpu"):
					t.CPU = maxTemp(t.CPU, v)
				case strings.Contains(key, "gpu"), strings.Contains(key, "nvidia"), strings.Contains(key, "radeon"):
					t.GPU = maxTemp(t.GPU, v)
				case strings.Contains(key, "hdd"), strings.Contains(key, "ssd"),
					strings.Contains(key, "disk"), strings.Contains(key, "nvme"), strings.Contains(key, "storage"):
					t.Disk = maxTemp(t.Disk, v)
				default:
					t.Board = maxTemp(t.Board, v)
				}
			}
		}
		for _, c := range n.Children {
			walk(c, p)
		}
	}
	walk(root, "")
	return t
}

// lhmTempLines 列出全部温度传感器的读数（-temps 诊断用）。
func lhmTempLines(root lhmNode) []string {
	var out []string
	var walk func(n lhmNode, path string)
	walk = func(n lhmNode, path string) {
		p := path
		if n.Text != "" {
			p = path + "/" + n.Text
		}
		if strings.EqualFold(n.Type, "Temperature") {
			if v, ok := lhmTempValue(n); ok {
				out = append(out, fmt.Sprintf("  %s | %s = %.1f °C", n.SensorID, strings.TrimPrefix(p, "/"), v))
			}
		}
		for _, c := range n.Children {
			walk(c, p)
		}
	}
	walk(root, "")
	return out
}

// lhmTempValue 取温度数值：优先 RawValue（无单位原始 float），否则解析 "20.0 °C" 文本。
// 部分区域设置会输出 "20,0 °C"，这里兼容逗号小数点。
func lhmTempValue(n lhmNode) (float64, bool) {
	v := 0.0
	if n.RawValue != nil {
		v = *n.RawValue
	} else {
		s := strings.TrimSpace(n.Value)
		s = strings.ReplaceAll(s, "°C", "")
		s = strings.ReplaceAll(s, "C", "")
		s = strings.ReplaceAll(s, ",", ".")
		s = strings.TrimSpace(s)
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return 0, false
		}
		v = f
	}
	if v <= 0 || v >= 150 {
		return 0, false
	}
	return v, true
}

func maxTemp(a, b float64) float64 {
	if b > a {
		return b
	}
	return a
}
