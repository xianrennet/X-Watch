// Package timesync 提供主控与节点共用的 NTP 校时能力。
// 纯 Go SNTP 客户端，不依赖 chrony / ntpdate，设置系统时间需要 root/管理员权限。
package timesync

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// ServerDef 内置 NTP 服务器定义，Key 与前端下拉 value 对应。
type ServerDef struct {
	Key  string
	Name string
	Addr string
}

// Servers 内置 NTP 服务器列表。
var Servers = []ServerDef{
	{Key: "default", Name: "默认", Addr: "pool.ntp.org:123"},
	{Key: "ntsc", Name: "中国国家授时中心时间服务器", Addr: "ntp.ntsc.ac.cn:123"},
	{Key: "aliyun", Name: "阿里云NTP时间服务器", Addr: "ntp.aliyun.com:123"},
	{Key: "tencent", Name: "腾讯云NTP时间服务器", Addr: "time.cloud.tencent.com:123"},
	{Key: "baidu", Name: "百度NTP时间服务器", Addr: "time.baidu.com:123"},
	{Key: "intl", Name: "国际NTP时间服务器", Addr: "time.google.com:123"},
}

// Addr 返回所选服务器地址；custom 使用自定义地址并自动补 :123。
func Addr(server, custom string) (string, error) {
	if strings.TrimSpace(server) == "custom" {
		host := strings.TrimSpace(custom)
		if host == "" {
			return "", errors.New("自定义 NTP 服务器地址为空")
		}
		return NormalizeAddr(host), nil
	}
	for _, s := range Servers {
		if s.Key == server {
			return s.Addr, nil
		}
	}
	// 兼容直接填地址 / 未知 key 回退默认
	if strings.Contains(server, ".") || strings.Contains(server, ":") {
		return NormalizeAddr(server), nil
	}
	return Servers[0].Addr, nil
}

// NormalizeAddr 给没有端口的主机补 123 端口。
func NormalizeAddr(host string) string {
	if _, _, err := net.SplitHostPort(host); err == nil {
		return host
	}
	return net.JoinHostPort(strings.TrimSpace(host), "123")
}

// EpochOffset 1900-01-01 到 1970-01-01 的秒数。
const EpochOffset = 2208988800

// Time 把 Go 时间转成 NTP 时间戳（秒 + 小数）。
func Time(t time.Time) (uint32, uint32) {
	u := t.UTC().UnixNano()
	secs := uint32(u/1e9 + EpochOffset)
	frac := uint32((u % 1e9) * 4294967296 / 1e9)
	return secs, frac
}

// ToTime 把 NTP 时间戳转成 Go 时间。
func ToTime(secs, frac uint32) time.Time {
	if secs == 0 {
		return time.Time{}
	}
	ns := int64(frac) * 1e9 / 4294967296
	return time.Unix(int64(secs)-EpochOffset, ns).UTC()
}

// Query 用 SNTP 协议查询服务器时间。
// 返回（校准后的服务器时间、往返延迟、本地时钟偏差、错误）；offset>0 表示本机慢了。
func Query(addr string, timeout time.Duration) (time.Time, time.Duration, time.Duration, error) {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	conn, err := net.DialTimeout("udp", addr, timeout)
	if err != nil {
		return time.Time{}, 0, 0, fmt.Errorf("连接 NTP 服务器 %s 失败: %w", addr, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))

	req := make([]byte, 48)
	req[0] = 0x23 // LI=0, VN=4, Mode=3(client)
	t1 := time.Now()
	secs, frac := Time(t1)
	binary.BigEndian.PutUint32(req[40:44], secs)
	binary.BigEndian.PutUint32(req[44:48], frac)
	if _, err := conn.Write(req); err != nil {
		return time.Time{}, 0, 0, fmt.Errorf("发送 NTP 请求失败: %w", err)
	}
	resp := make([]byte, 48)
	n, err := conn.Read(resp)
	if err != nil {
		return time.Time{}, 0, 0, fmt.Errorf("读取 NTP 响应失败: %w", err)
	}
	if n < 48 {
		return time.Time{}, 0, 0, fmt.Errorf("NTP 响应过短 (%d 字节)", n)
	}
	if resp[0]&0x07 != 4 {
		return time.Time{}, 0, 0, fmt.Errorf("NTP 响应模式无效 (0x%02x)", resp[0])
	}
	t4 := time.Now()
	recv := ToTime(binary.BigEndian.Uint32(resp[32:36]), binary.BigEndian.Uint32(resp[36:40]))
	xmit := ToTime(binary.BigEndian.Uint32(resp[40:44]), binary.BigEndian.Uint32(resp[44:48]))
	if xmit.IsZero() {
		return time.Time{}, 0, 0, errors.New("NTP 响应 Transmit 时间戳为 0")
	}
	rtt := t4.Sub(t1)
	offset := recv.Sub(t1)/2 + xmit.Sub(t4)/2
	return xmit.Add(rtt / 2), rtt, offset, nil
}

// SetSystemTime 设置本机系统时间，需要 root/管理员权限。
func SetSystemTime(t time.Time) error {
	switch runtime.GOOS {
	case "windows":
		cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command",
			fmt.Sprintf("Set-Date -Date '%s'", t.Local().Format("2006-01-02 15:04:05")))
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("设置系统时间失败（需管理员权限）: %v - %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	case "linux", "darwin":
		cmd := exec.Command("date", "-s", t.Local().Format("2006-01-02 15:04:05"))
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("设置系统时间失败（需 root 权限）: %v - %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	default:
		return fmt.Errorf("平台 %s 暂不支持自动设置系统时间", runtime.GOOS)
	}
}

// SetSystemTZ 设置系统时区（空=跟随系统不修改）。
func SetSystemTZ(tz string) error {
	tz = strings.TrimSpace(tz)
	if tz == "" {
		return nil
	}
	if runtime.GOOS == "windows" {
		return errors.New("Windows 暂不支持自动修改系统时区，请手动设置")
	}
	zonePath := "/usr/share/zoneinfo/" + tz
	if _, err := exec.LookPath("ln"); err != nil {
		return errors.New("未找到 ln 命令")
	}
	_ = exec.Command("rm", "-f", "/etc/localtime").Run()
	cmd := exec.Command("ln", "-sf", zonePath, "/etc/localtime")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("设置时区失败（需 root 权限）: %v - %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Sync 查询 NTP 并设置系统时间，返回是否成功、说明和本机时钟偏差（毫秒）。
func Sync(addr string, timeout time.Duration) (bool, string, int64) {
	serverTime, rtt, offset, err := Query(addr, timeout)
	if err != nil {
		return false, err.Error(), 0
	}
	offsetMs := int64(offset / time.Millisecond)
	if err := SetSystemTime(serverTime); err != nil {
		return false, err.Error(), offsetMs
	}
	return true, fmt.Sprintf("同步成功：偏移 %dms，往返 %dms", offsetMs, rtt.Milliseconds()), offsetMs
}

// SyncAttempts 校时总尝试次数：首次失败后再重试 2 次。
const SyncAttempts = 3

// syncRetryDelay 每次失败后的短暂停顿，避免同一瞬间连续打满网络超时。
const syncRetryDelay = 400 * time.Millisecond

type syncOnceFunc func(addr string, timeout time.Duration) (bool, string, int64)

// SyncWithRetry 执行校时，失败后共尝试 3 次；仍失败时在说明末尾提示请手动检查。
func SyncWithRetry(addr string, timeout time.Duration) (bool, string, int64) {
	return syncRetry(Sync, addr, timeout, SyncAttempts, syncRetryDelay)
}

func syncRetry(once syncOnceFunc, addr string, timeout time.Duration, attempts int, delay time.Duration) (bool, string, int64) {
	if attempts < 1 {
		attempts = 1
	}
	var lastMsg string
	var lastOffset int64
	for i := 1; i <= attempts; i++ {
		ok, msg, off := once(addr, timeout)
		if ok {
			return true, msg, off
		}
		lastMsg, lastOffset = msg, off
		if i < attempts && delay > 0 {
			time.Sleep(delay)
		}
	}
	return false, fmt.Sprintf("%s；已重试 %d 次（共 %d 次），请手动检查", lastMsg, attempts-1, attempts), lastOffset
}
