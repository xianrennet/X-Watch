// Package agent MTR 工具自检：Linux 无 mtr 时自动尝试安装（需 root）。
package agent

import (
	"context"
	"log"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// alpineCommunityURL 从 repositories 内容与 alpine 版本推导需要追加的 community 行。
// 已启用（存在未注释的 community 行）返回空串；优先复用现有 main 行的镜像源，
// 否则回退到官方 CDN。抽成纯函数便于单测，不依赖真实 /etc 文件。
func alpineCommunityURL(reposContent, release string) string {
	lines := strings.Split(reposContent, "\n")
	for _, line := range lines {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		if strings.Contains(t, "/community") {
			return "" // 已启用
		}
	}
	for _, line := range lines {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		if i := strings.Index(t, "/main"); i >= 0 {
			return strings.TrimRight(t[:i], "/") + "/community"
		}
	}
	parts := strings.Split(strings.TrimSpace(release), ".")
	if len(parts) >= 2 {
		return "https://dl-cdn.alpinelinux.org/alpine/v" + parts[0] + "." + parts[1] + "/community"
	}
	return ""
}

// ensureAlpineCommunity 确保 Alpine 的 community 仓库已启用（mtr / lm-sensors 都在 community）。
// 最小化安装的 /etc/apk/repositories 默认只有 main，直接 apk add mtr 会报 "no such package"。
func ensureAlpineCommunity() {
	const repos = "/etc/apk/repositories"
	b, err := os.ReadFile(repos)
	if err != nil {
		return // 非 Alpine 或无权限，静默跳过
	}
	release, _ := os.ReadFile("/etc/alpine-release")
	community := alpineCommunityURL(string(b), string(release))
	if community == "" {
		return
	}
	f, err := os.OpenFile(repos, os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		return
	}
	_, _ = f.WriteString("\n" + community + "\n")
	_ = f.Close()
	log.Printf("[agent] Alpine: 已启用 community 仓库 (%s)", community)
}

// ensureMTR Linux 启动时若无 mtr 则自动安装；Windows 已内置 Go ICMP MTR，无需安装。
func ensureMTR() {
	if runtime.GOOS == "windows" {
		return // Windows 客户端已内置 ICMP MTR，无需额外安装
	}
	if _, err := exec.LookPath("mtr"); err == nil {
		return
	}
	if isESXi() {
		// ESXi 没有包管理器，无法安装 mtr；故障路径采集自动降级 traceroute（若可用）。
		log.Printf("[agent] ESXi 平台不支持安装 mtr，故障时将尝试使用 traceroute 采集路径")
		return
	}
	if isOpenWrt() {
		// OpenWrt 只有 opkg（无 apt/apk/yum/dnf），且需先刷新包索引。
		// 路由器 flash 与外网都有限，全部命令加 40 秒超时，失败静默降级。
		if _, err := exec.LookPath("opkg"); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
			_ = exec.CommandContext(ctx, "opkg", "update").Run()
			if ctx.Err() == nil {
				_ = exec.CommandContext(ctx, "opkg", "install", "mtr").Run()
			}
			cancel()
			if _, err := exec.LookPath("mtr"); err == nil {
				log.Printf("[agent] OpenWrt: mtr 自动安装成功 (opkg)")
				return
			}
		}
		log.Printf("[agent] OpenWrt 未安装 mtr，故障路径将降级 traceroute；可手动执行: opkg update && opkg install mtr")
		return
	}
	if os.Geteuid() != 0 {
		log.Printf("[agent] 未检测到 mtr 且当前非 root，跳过自动安装（故障时将降级 traceroute；请手动安装: apt install mtr-tiny / yum install mtr / Alpine: 启用 community 后 apk update && apk add mtr / opkg install mtr）")
		return
	}
	log.Printf("[agent] 未检测到 mtr，尝试自动安装...")
	installers := [][]string{
		{"apt-get", "install", "-y", "mtr-tiny"},
		{"yum", "install", "-y", "mtr"},
		{"dnf", "install", "-y", "mtr"},
		{"apk", "add", "mtr"},
	}
	for _, cmdArgs := range installers {
		if _, err := exec.LookPath(cmdArgs[0]); err != nil {
			continue
		}
		// Alpine: mtr 在 community 仓库，最小化安装默认只有 main。
		// 先启用 community 并刷新索引，否则 apk add mtr 会失败。
		if cmdArgs[0] == "apk" {
			ensureAlpineCommunity()
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			_ = exec.CommandContext(ctx, "apk", "update").Run()
			cancel()
		}
		// 单条安装命令也要有超时：dpkg/apk 锁被占或软件源不可达时会永久卡住，
		// 后台 goroutine 虽不阻塞心跳，但挂死进程会一直占着包管理器锁。
		ictx, icancel := context.WithTimeout(context.Background(), 90*time.Second)
		cmd := exec.CommandContext(ictx, cmdArgs[0], cmdArgs[1:]...)
		cmd.Stdout, cmd.Stderr, cmd.Stdin = nil, nil, nil
		if err := cmd.Run(); err == nil {
			if _, err := exec.LookPath("mtr"); err == nil {
				icancel()
				log.Printf("[agent] mtr 自动安装成功 (%s)", cmdArgs[0])
				return
			}
		}
		icancel()
	}
	log.Printf("[agent] mtr 自动安装失败，请手动安装")
}

// ensureLMSensors Linux 启动时若未安装 sensors 命令则尝试安装，补齐 sysfs 读不到的温度。
// 完全可选：失败或非 root 时静默跳过，sysfs 主路径仍可用。
func ensureLMSensors() {
	if runtime.GOOS == "windows" {
		return
	}
	if _, err := exec.LookPath("sensors"); err == nil {
		return
	}
	if isOpenWrt() {
		// 路由器没有 Super I/O / IPMI 传感器，温度走 sysfs thermal_zone 即可，
		// 不再尝试安装 lm-sensors（OpenWrt 通常也无该包）。
		return
	}
	if os.Geteuid() != 0 {
		return
	}
	installers := [][]string{
		{"apk", "add", "--no-cache", "lm-sensors"},
		{"apt-get", "install", "-y", "lm-sensors"},
		{"yum", "install", "-y", "lm_sensors"},
		{"dnf", "install", "-y", "lm_sensors"},
	}
	for _, cmdArgs := range installers {
		if _, err := exec.LookPath(cmdArgs[0]); err != nil {
			continue
		}
		// Alpine: lm-sensors 也在 community 仓库，同样需要先启用并刷新索引。
		if cmdArgs[0] == "apk" {
			ensureAlpineCommunity()
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			_ = exec.CommandContext(ctx, "apk", "update").Run()
			cancel()
		}
		// 同样加超时，避免后台安装 goroutine 卡死在包管理器锁上（详见 ensureMTR）。
		ictx, icancel := context.WithTimeout(context.Background(), 90*time.Second)
		cmd := exec.CommandContext(ictx, cmdArgs[0], cmdArgs[1:]...)
		cmd.Stdout, cmd.Stderr, cmd.Stdin = nil, nil, nil
		if err := cmd.Run(); err == nil {
			if _, err := exec.LookPath("sensors"); err == nil {
				icancel()
				log.Printf("[agent] lm-sensors 自动安装成功 (%s)", cmdArgs[0])
				return
			}
		}
		icancel()
	}
}

var _ = time.Second
