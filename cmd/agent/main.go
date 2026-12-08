// 监控节点 Agent 入口。
// Author: xianrennet@qq.com
package main

import (
	"flag"
	"log"
	"os"
	"path/filepath"
	"strconv"

	"x-watch/internal/agent"
	"x-watch/internal/common"
	"x-watch/internal/svc"
	"x-watch/internal/watchdog"
)

func selfExe() string {
	if p, err := os.Executable(); err == nil {
		if r, e2 := filepath.EvalSymlinks(p); e2 == nil {
			return r
		}
		return p
	}
	return "x-watch-agent"
}

func main() {
	master := flag.String("master", "", "主控地址，如 http://1.2.3.4:18080（必填）")
	token := flag.String("token", "", "接入令牌（明文或 ENC[...] 密文；主控设置页可查看，必填）")
	name := flag.String("name", "", "节点展示名（默认取主机名）")
	ip := flag.String("ip", "", "对外宣告的本机 IP（用于节点互拨；默认自动探测）")
	idfile := flag.String("idfile", "agent.id", "节点 ID 持久化文件路径（可被 x-watch-agent.yaml 覆盖）")
	poll := flag.Int("poll", 5, "心跳/上报间隔（秒，可被 x-watch-agent.yaml 覆盖）")
	useWS := flag.Bool("ws", true, "使用 WebSocket 主通道（断线自动回退 HTTP 心跳；-ws=false 关闭）")
	configPath := flag.String("config", agent.DefaultAgentConfigPath(), "Agent 配置文件路径（默认程序目录下 x-watch-agent.yaml）")
	installSvc := flag.Bool("install-service", false, "注册为系统服务（Linux systemd / Windows 计划任务）并立即启动")
	watchdogMode := flag.Bool("watchdog", false, "以守护进程方式运行：拉起并监控 Agent，异常退出按退避自动重启（服务安装默认带此参数）")
	uninstall := flag.Bool("uninstall", false, "停止并卸载本机 Agent（删除服务、程序与数据目录），可与 -purge=false 保留数据")
	purge := flag.Bool("purge", true, "卸载时是否删除数据目录（-uninstall 时生效，默认删除）")
	showVer := flag.Bool("version", false, "打印版本号后退出")
	tempsDiag := flag.Bool("temps", false, "打印温度采集诊断信息后退出（查看各来源原始读数）")
	flag.Parse()

	// 诊断命令不依赖配置与网络，先于配置加载处理，避免因配置问题无法自检。
	if *tempsDiag {
		agent.TempDiagnose(os.Stdout)
		return
	}

	// 配置文件提供缺省值，命令行显式参数优先。日志先初始化，后续全部 log.Printf 走 slog。
	fileCfg, err := agent.LoadFileConfig(*configPath)
	if err != nil {
		log.Fatalf("读取 Agent 配置失败 %s: %v", *configPath, err)
	}
	if err := agent.SetupLogging(fileCfg.Log); err != nil {
		log.Fatalf("初始化日志失败: %v", err)
	}
	set := map[string]bool{}
	flag.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if !set["master"] && *master == "" {
		*master = fileCfg.Master
	}
	if !set["token"] && *token == "" {
		*token = fileCfg.Token
	}
	if !set["name"] && *name == "" {
		*name = fileCfg.Name
	}
	if !set["ip"] && *ip == "" {
		*ip = fileCfg.AdvertiseIP
	}
	if !set["idfile"] && fileCfg.IDFile != "" {
		*idfile = fileCfg.IDFile
	}
	if !set["poll"] && fileCfg.PollSec > 0 {
		*poll = fileCfg.PollSec
	}
	if !set["ws"] && fileCfg.UseWS != nil {
		*useWS = *fileCfg.UseWS
	}

	if *showVer {
		log.Printf("X-Watch Agent v%s", common.Version)
		return
	}

	exe := selfExe()

	// 守护进程模式：拉起并监控子进程。服务注册时计划任务 / init 脚本直接以本模式启动，
	// 因此 Agent 崩溃、被 OOM 杀掉或升级退出后都能自动回到运行状态。
	// 子进程参数 = 去掉 -watchdog 后的原始命令行，与手动运行完全一致。
	if *watchdogMode {
		if err := watchdog.Run(watchdog.Spec{
			Name: "x-watch-agent",
			Exe:  exe,
			Args: watchdog.StripArgs(os.Args[1:]),
			Dir:  filepath.Dir(exe),
		}); err != nil {
			log.Fatalf("守护进程退出: %v", err)
		}
		return
	}

	idDir := filepath.Dir(*idfile)
	spec := svc.Spec{
		Name:     "x-watch-agent",
		Display:  "X-Watch Agent (monitor node)",
		Exe:      exe,
		WinTask:  "XWatchAgent",
		Dir:      filepath.Dir(exe),
		DataDir:  idDir,
		Watchdog: true,
		Extra: []string{
			*idfile,
			*configPath,
			filepath.Join(filepath.Dir(exe), "x-watch.yaml"),
			filepath.Join(filepath.Dir(exe), "config.json"),
			filepath.Join(filepath.Dir(exe), "agent.log"),
			filepath.Join(filepath.Dir(exe), "x-watch-agent.log"),
		},
	}

	// 卸载：无需 -master/-token
	if *uninstall {
		log.Printf("正在卸载 X-Watch Agent（服务 + 程序文件%s）…", map[bool]string{true: " + 数据目录", false: ""}[*purge])
		if err := svc.Uninstall(spec, *purge); err != nil {
			log.Fatalf("卸载失败: %v（Linux 需 root，Windows 需管理员权限）", err)
		}
		log.Printf("X-Watch Agent 已卸载")
		return
	}

	if *master == "" || *token == "" {
		log.Fatal("必须提供 -master 与 -token 参数（卸载请用 -uninstall）")
	}

	// 兼容两种传参：明文令牌（手动运行）与 ENC[...] 密文（一键安装/服务注册）。
	plainToken := *token
	if common.IsCipher(plainToken) {
		var ok bool
		plainToken, ok = common.DecryptSecret(plainToken)
		if !ok {
			log.Fatal("-token 密文无法解密，请从主控设置页重新复制安装命令")
		}
	}

	// 注册为服务：命令行只写密文，进程列表与配置文件中不出现明文令牌。
	if *installSvc {
		spec.Args = []string{"-master", *master, "-token", common.EncryptSecret(plainToken), "-idfile", *idfile, "-poll", strconv.Itoa(*poll), "-ws=" + strconv.FormatBool(*useWS)}
		if set["config"] {
			spec.Args = append(spec.Args, "-config", *configPath)
		}
		if *name != "" {
			spec.Args = append(spec.Args, "-name", *name)
		}
		if *ip != "" {
			spec.Args = append(spec.Args, "-ip", *ip)
		}
		if err := svc.Install(spec); err != nil {
			log.Fatalf("注册服务失败: %v（Linux 需 root，Windows 需管理员 PowerShell）", err)
		}
		log.Printf("已注册为系统服务并启动（Linux: systemctl status x-watch-agent / Windows: 计划任务 XWatchAgent）")
		return
	}

	cfg := agent.Config{
		MasterURL:   *master,
		Token:       plainToken,
		Name:        *name,
		AdvertiseIP: *ip,
		IDFile:      *idfile,
		ConfigPath:  *configPath,
		PollSec:     *poll,
		UseWS:       *useWS,
	}
	if err := agent.Run(cfg); err != nil {
		log.Fatal(err)
	}
}
