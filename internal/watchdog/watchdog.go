// Package watchdog 以「守护进程」方式托管一个子进程。
//
// 解决的问题：Windows 计划任务、ESXi SysV 脚本、容器 nohup 都只能「启动一次」，
// 进程崩溃 / 被 OOM 杀掉 / 异常退出后不会自己回来，节点会静默失联。
//
// 能力：
//   - 单实例：重复拉起时后启动的实例立即退出（命名互斥量 / 文件锁）
//   - 崩溃重启：子进程退出后按 1s → 30s 指数退避重启，稳定运行 60s 后重置退避
//   - 信号转发：收到 Ctrl+C / SIGTERM 时先结束子进程再退出，不留孤儿
//   - 自升级配合：子进程通过环境变量 X_WATCH_SUPERVISED=1 知道自己被守护，
//     升级时只需在本进程内换掉自己的镜像并退出，守护进程会自动拉起新版本
//   - 卸载识别：可执行文件已被删除 / 改名（-uninstall）时守护进程自行退出
//
// Author: xianrennet@qq.com
package watchdog

import (
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	// SupervisedEnv 由守护进程注入子进程，子进程据此判断「退出后会被自动拉起」。
	SupervisedEnv = "X_WATCH_SUPERVISED"
	// NewSuffix 自升级下载的新文件后缀（与 agent 升级逻辑保持一致）。
	NewSuffix = ".new"
	// OldSuffix 自升级时被换下的旧镜像后缀。
	OldSuffix = ".old"

	defaultMinBackoff  = time.Second
	defaultMaxBackoff  = 30 * time.Second
	defaultStableAfter = 60 * time.Second
	maxStartFailures   = 8
)

// Spec 描述被守护的进程。
type Spec struct {
	Name        string        // 逻辑名（单实例锁用），如 x-watch-agent
	Exe         string        // 被守护的可执行文件绝对路径
	Args        []string      // 传给子进程的参数（不能含 -watchdog，否则会递归）
	Dir         string        // 子进程工作目录
	MinBackoff  time.Duration // 首次重启等待，默认 1s
	MaxBackoff  time.Duration // 最大重启等待，默认 30s
	StableAfter time.Duration // 运行超过该时长视为「稳定」，退避归零，默认 60s
	Logf        func(format string, args ...any)
}

// Supervised 判断当前进程是否由守护进程拉起。
func Supervised() bool {
	return strings.TrimSpace(os.Getenv(SupervisedEnv)) == "1"
}

// StripArgs 去掉 -watchdog 及其 =true 形式，得到子进程应有的参数。
// 这样「注册服务」与「守护运行」可以共用同一条命令行：x-watch-agent -watchdog -master ...。
func StripArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for _, a := range args {
		v := strings.TrimLeft(a, "-")
		// 同时兼容 -watchdog / --watchdog / -watchdog=true（Go flag 的三种写法）。
		// 只丢弃 watchdog 本身，其余参数原样传递，保证子进程与手动运行完全等价。
		if v == "watchdog" || strings.HasPrefix(v, "watchdog=") {
			continue
		}
		out = append(out, a)
	}
	return out
}

// NextBackoff 计算下一次重启等待（翻倍，封顶 max）。
func NextBackoff(cur, max time.Duration) time.Duration {
	if cur <= 0 {
		cur = defaultMinBackoff
	}
	if max <= 0 {
		max = defaultMaxBackoff
	}
	next := cur * 2
	if next > max {
		return max
	}
	return next
}

func (s *Spec) normalize() {
	if s.MinBackoff <= 0 {
		s.MinBackoff = defaultMinBackoff
	}
	if s.MaxBackoff <= 0 {
		s.MaxBackoff = defaultMaxBackoff
	}
	if s.MaxBackoff < s.MinBackoff {
		s.MaxBackoff = s.MinBackoff
	}
	if s.StableAfter <= 0 {
		s.StableAfter = defaultStableAfter
	}
	if s.Logf == nil {
		s.Logf = func(format string, args ...any) {
			log.Printf("[watchdog] "+format, args...)
		}
	}
}

// Run 启动并守护子进程，直到子进程所在程序被卸载或本进程收到退出信号。
func Run(s Spec) error {
	s.normalize()

	release, ok, err := acquire(s.Name, s.Dir)
	if err != nil {
		return fmt.Errorf("创建单实例锁失败: %w", err)
	}
	if !ok {
		s.Logf("已有一个守护进程在运行，本实例直接退出")
		return nil
	}
	defer release()

	// 上次自升级可能留下 .old 镜像 / 半截 .new，启动时顺手清理。
	CleanupStale(s.Exe)

	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigs)

	startedAt := time.Now()
	s.Logf("守护进程启动：exe=%s pid=%d", s.Exe, os.Getpid())

	backoff := s.MinBackoff
	startFails := 0

	for {
		if _, statErr := os.Stat(s.Exe); statErr != nil {
			s.Logf("可执行文件不存在（已卸载或改名），守护进程退出：%s", s.Exe)
			return nil
		}

		start := time.Now()
		cmd := exec.Command(s.Exe, s.Args...)
		cmd.Dir = s.Dir
		// 只读继承当前环境，额外注入「被守护」标记，子进程升级后无需自己拉起新版本。
		cmd.Env = append(os.Environ(), SupervisedEnv+"=1")
		// 子进程输出沿用守护进程的 stdout/stderr：前台运行时能直接看到，
		// 后台（计划任务 / nohup 重定向）时与改造前行为一致。
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr

		if err := cmd.Start(); err != nil {
			startFails++
			s.Logf("启动子进程失败（第 %d 次）: %v", startFails, err)
			if startFails >= maxStartFailures {
				return fmt.Errorf("连续 %d 次无法启动 %s，守护进程退出: %w", startFails, s.Exe, err)
			}
			if !sleepOrStop(sigs, backoff) {
				s.Logf("收到退出信号，守护进程退出")
				return nil
			}
			backoff = NextBackoff(backoff, s.MaxBackoff)
			continue
		}

		startFails = 0
		childPID := cmd.Process.Pid
		s.Logf("子进程已启动 pid=%d", childPID)

		waitCh := make(chan error, 1)
		go func() { waitCh <- cmd.Wait() }()

		select {
		case werr := <-waitCh:
			ran := time.Since(start)
			s.Logf("子进程退出 pid=%d code=%d 运行时长=%s", childPID, exitCode(werr), ran.Round(time.Second))

			if _, statErr := os.Stat(s.Exe); statErr != nil {
				s.Logf("可执行文件已被移除（卸载完成），守护进程退出")
				return nil
			}
			// 升级刚换过镜像：立即重启，不做退避等待。
			upgraded := replacedAfter(s.Exe, startedAt)
			if upgraded {
				s.Logf("检测到镜像已更新，立即拉起新版本")
				backoff = s.MinBackoff
			} else if ran >= s.StableAfter {
				backoff = s.MinBackoff
			}
			if !sleepOrStop(sigs, backoff) {
				s.Logf("收到退出信号，守护进程退出")
				return nil
			}
			if !upgraded {
				backoff = NextBackoff(backoff, s.MaxBackoff)
			}

		case sig := <-sigs:
			s.Logf("收到信号 %v，结束子进程后退出", sig)
			_ = terminate(cmd.Process)
			select {
			case <-waitCh:
			case <-time.After(5 * time.Second):
				s.Logf("子进程未在 5s 内退出，强制结束")
				_ = cmd.Process.Kill()
			}
			return nil
		}
	}
}

// sleepOrStop 等待 d；期间收到退出信号则返回 false。
func sleepOrStop(sigs <-chan os.Signal, d time.Duration) bool {
	if d <= 0 {
		d = time.Millisecond
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-sigs:
		return false
	}
}

// exitCode 提取子进程退出码（被信号杀死等异常情况返回 -1）。
func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

// replacedAfter 判断 exe 是否在守护进程启动之后被替换过。
//
// 只按「修改时间是否在 30s 内」判断会把刚编译/刚安装的程序误判成升级（永远不退避）；
// 用守护进程自身的启动时刻作基准，才能真正区分「升级换镜像后退出」与「崩溃」。
// 留 2s 容差，避免文件系统时间精度导致的误判。
func replacedAfter(exe string, startedAt time.Time) bool {
	st, err := os.Stat(exe)
	if err != nil {
		return false
	}
	return st.ModTime().After(startedAt.Add(-2 * time.Second))
}

// ExePath 返回当前进程可执行文件路径（解析符号链接），失败时返回 fallback。
func ExePath(fallback string) string {
	p, err := os.Executable()
	if err != nil {
		return fallback
	}
	if r, e2 := filepath.EvalSymlinks(p); e2 == nil {
		return r
	}
	return p
}
