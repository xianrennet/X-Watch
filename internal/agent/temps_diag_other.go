//go:build !windows

// 非 Windows 平台没有 WMI 温度链路，诊断入口仅作提示。
package agent

import (
	"fmt"
	"io"
)

// TempDiagnose 在非 Windows 平台只提示温度来源（Linux 读 hwmon / smartctl）。
func TempDiagnose(out io.Writer) {
	fmt.Fprintln(out, "== 温度来源 ==")
	fmt.Fprintln(out, "本平台温度由 hwmon（lm-sensors）与 smartctl/nvme-cli 直接读取，无需 WMI。")
	fmt.Fprintln(out, "若温度为空：Linux 请安装 lm-sensors（apt install lm-sensors）与 smartmontools；")
	fmt.Fprintln(out, "并确认 Agent 以 root 运行（读取传感器与 SMART 需要权限）。")
}
