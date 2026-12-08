// 主控节点入口：Web 管理界面 + Agent 协调 + 告警。
// 所有设置与监测数据保存在 SQLite（程序目录 data/x-watch.db）；
// 管理员账号与密码保存在程序目录 x-watch.yaml（密码密文）。
//
// Author: xianrennet@qq.com
package main

import (
	"embed"
	"flag"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"x-watch/internal/common"
	"x-watch/internal/master"
	"x-watch/internal/svc"
	"x-watch/internal/watchdog"
)

//go:embed web
//go:embed binaries
var assetsFS embed.FS

func main() {
	cfgPath := flag.String("config", "", "配置文件路径（默认：程序目录/x-watch.yaml）")
	addr := flag.String("addr", "", "监听地址（覆盖配置文件，如 :18080）")
	dataDir := flag.String("data", "", "数据目录（覆盖配置文件，默认：程序目录/data）")
	fixedToken := flag.String("token", "", "固定 Agent 接入令牌（覆盖数据库中的令牌，便于容器编排）")
	installSvc := flag.Bool("install-service", false, "注册为系统服务（Linux systemd / Windows 计划任务）并立即启动")
	watchdogMode := flag.Bool("watchdog", false, "以守护进程方式运行：拉起并监控主控，异常退出按退避自动重启（服务安装默认带此参数）")
	uninstall := flag.Bool("uninstall", false, "停止并卸载本机主控（删除服务与程序文件）")
	purge := flag.Bool("purge", false, "卸载时是否同时删除数据目录（含数据库），默认保留")
	showVer := flag.Bool("version", false, "打印版本号后退出")
	flag.Parse()

	if *showVer {
		log.Printf("X-Watch 主控 v%s", common.Version)
		return
	}

	progDir := master.ProgramDir()
	exe, _ := os.Executable()

	// 守护进程模式：主控崩溃 / 被系统回收后自动拉起（服务注册默认以本模式启动）。
	if *watchdogMode {
		if err := watchdog.Run(watchdog.Spec{
			Name: "x-watch-master",
			Exe:  exe,
			Args: watchdog.StripArgs(os.Args[1:]),
			Dir:  progDir,
		}); err != nil {
			log.Fatalf("守护进程退出: %v", err)
		}
		return
	}

	spec := svc.Spec{
		Name:     "x-watch-master",
		Display:  "X-Watch Master (monitor controller)",
		Exe:      exe,
		WinTask:  "XWatchMaster",
		Dir:      progDir,
		DataDir:  filepath.Join(progDir, "data"),
		Watchdog: true,
	}

	if *uninstall {
		if *purge {
			spec.Extra = []string{filepath.Join(progDir, "x-watch.yaml"), filepath.Join(progDir, "config.json"), filepath.Join(progDir, "master.log")}
		}
		log.Printf("正在卸载 X-Watch 主控（服务 + 程序文件）…")
		if err := svc.Uninstall(spec, *purge); err != nil {
			log.Fatalf("卸载失败: %v（Linux 需 root，Windows 需管理员权限）", err)
		}
		if !*purge {
			log.Printf("数据目录已保留：%s（彻底清除请加 -purge）", spec.DataDir)
		}
		log.Printf("X-Watch 主控已卸载")
		return
	}

	if *installSvc {
		args := []string{"-config", filepath.Join(progDir, "x-watch.yaml"), "-data", filepath.Join(progDir, "data")}
		if *addr != "" {
			args = append(args, "-addr", *addr)
		}
		if *fixedToken != "" {
			args = append(args, "-token", *fixedToken)
		}
		spec.Args = args
		if err := svc.Install(spec); err != nil {
			log.Fatalf("注册服务失败: %v（Linux 需 root，Windows 需管理员权限）", err)
		}
		log.Printf("已注册为系统服务并启动（Linux: systemctl status x-watch-master / Windows: 计划任务 XWatchMaster）")
		return
	}
	log.SetFlags(log.LstdFlags)
	log.Printf("X-Watch 主控 v%s", common.Version)
	log.Printf("程序目录: %s", progDir)

	cfg, err := master.LoadConfig(*cfgPath)
	if err != nil {
		log.Fatalf("加载配置失败: %v", err)
	}
	if *addr != "" {
		cfg.Listen = *addr
	}
	if *dataDir != "" {
		cfg.DataDir = *dataDir
	}

	store, err := master.Open(cfg.DBPath())
	if err != nil {
		log.Fatalf("打开数据库失败: %v", err)
	}
	defer func() { _ = store.Close() }()
	// 此后的 log.Printf 在保留原输出的同时写入「系统日志」，供 Web 页面查询。
	master.InstallLogCapture()

	if *fixedToken != "" {
		store.SetToken(*fixedToken)
	}
	if cfg.Token != "" {
		store.SetToken(cfg.Token)
	}

	web, _ := fs.Sub(assetsFS, "web")
	bins, _ := fs.Sub(assetsFS, "binaries")
	srv := master.New(store, web, bins, cfg)

	log.Printf("配置文件: %s", cfg.Path())
	log.Printf("数据库文件: %s", cfg.DBPath())
	listen := cfg.Listen
	if strings.HasPrefix(listen, ":") {
		listen = "[::]" + listen // 实际为双栈监听，日志给出可访问的 IPv6 形式
	}
	log.Printf("主控已启动: http://%s", listen)
	log.Printf("登录账号: %s（密码可在 Web「设置 → 管理员账号」修改）", cfg.User())
	log.Printf("Agent 接入令牌: %s（可在 Web 设置页修改）", master.RedactToken(store.Data.Settings.Token))

	// 优雅退出：收到 Ctrl+C / SIGTERM 时把内存数据落盘
	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
		<-sig
		log.Printf("正在退出，通知在线节点并保存数据…")
		// 先广播 Close 帧（1001 Going Away）：否则进程直接消失会让所有节点
		// 同时读到 1006 unexpected EOF 并一起重连，日志瞬间刷屏。
		srv.ShutdownWS()
		time.Sleep(150 * time.Millisecond) // 给 Close 帧冲刷时间
		_ = store.Close()
		os.Exit(0)
	}()

	if err := http.ListenAndServe(cfg.Listen, srv.Handler()); err != nil {
		log.Fatal(err)
	}
}
