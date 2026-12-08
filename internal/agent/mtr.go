//go:build !windows

// Package agent MTR 采集（Linux）：用系统 mtr，无 mtr 时降级 traceroute。
package agent

import (
	"fmt"
	"os/exec"
	"strings"
)

// HasMTR 检测本节点是否具备路径采集能力。
func HasMTR() bool {
	p, err := exec.LookPath("mtr")
	return err == nil && p != ""
}

// RunMTR 执行 MTR（Linux: mtr -r -w -n -c 100），返回 mtr 报告文本。
func RunMTR(target, family string) (string, error) {
	return runMTR(target, family)
}

func runMTR(target, family string) (string, error) {
	fam := []string{}
	if flag := mtrFamilyFlag(target, family); flag != "" {
		fam = []string{flag} // 显式地址族 / IPv6 目标指定协议族
	}
	if p, err := exec.LookPath("mtr"); err == nil && p != "" {
		// -r 报告模式 -w 宽输出 -n 不解析域名 -c 100 探测 100 次 -i 0.2 加快节奏（约 20-30 秒）
		cmd := exec.Command("mtr", append(append([]string{}, fam...), "-r", "-w", "-n", "-c", "100", "-i", "0.2", target)...)
		out, err := cmd.CombinedOutput()
		text := strings.TrimSpace(decodeOutput(out))
		if err != nil && text == "" {
			// 旧版 mtr 可能不支持小间隔，退回常规参数
			cmd2 := exec.Command("mtr", append(append([]string{}, fam...), "-r", "-w", "-n", "-c", "10", target)...)
			out2, err2 := cmd2.CombinedOutput()
			text = strings.TrimSpace(decodeOutput(out2))
			if err2 != nil && text == "" {
				return "", fmt.Errorf("mtr 执行失败: %v", err)
			}
		}
		if text == "" {
			return "", fmt.Errorf("mtr 无输出")
		}
		return text, nil
	}
	// 无 mtr 时尝试 traceroute
	if _, err := exec.LookPath("traceroute"); err == nil {
		cmd := exec.Command("traceroute", append(append([]string{}, fam...), "-n", "-w", "2", "-q", "1", target)...)
		out, err := cmd.CombinedOutput()
		text := strings.TrimSpace(decodeOutput(out))
		if err == nil && text != "" {
			return "(traceroute 降级)\n" + text, nil
		}
	}
	return "", fmt.Errorf("本机未安装 mtr（请执行: apt install mtr-tiny / yum install mtr / apk add mtr）")
}
