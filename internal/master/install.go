package master

import (
	"crypto/subtle"
	"io/fs"
	"net"
	"net/http"
	"strings"

	"x-watch/internal/common"
)

// masterBaseURL 从请求推断主控对外地址（支持反代 X-Forwarded-Proto）。
func masterBaseURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	host := r.Host
	if host == "" {
		host = "127.0.0.1:18080"
	}
	if _, _, err := net.SplitHostPort(host); err != nil {
		if scheme == "https" {
			host += ":443"
		} else {
			host += ":18080"
		}
	}
	return scheme + "://" + host
}

// checkAgentToken 校验 Agent 接入凭证（短期 ticket / 请求头备用凭证 / 旧版 token 参数 / 会话 / Basic Auth 任一通过即可）。
// 备用设计：安装脚本同时携带 ticket（URL+头）与已加密令牌（头）。反向代理改写查询串、
// 或票据过期/主备凭证不同步时，仍能凭脚本里的加密令牌完成下载，避免节点装不上。
func (s *Server) checkAgentToken(r *http.Request) bool {
	s.store.Lock()
	want := s.store.Data.Settings.Token
	s.store.Unlock()
	if t := r.URL.Query().Get("ticket"); t != "" && common.VerifyTicket(want, "agent", t) {
		return true
	}
	if t := r.Header.Get("X-Install-Ticket"); t != "" && common.VerifyTicket(want, "agent", t) {
		return true
	}
	if enc := r.Header.Get("X-Install-Token"); enc != "" {
		if plain, ok := decryptSecret(enc); ok && subtle.ConstantTimeCompare([]byte(plain), []byte(want)) == 1 {
			return true
		}
	}
	if t := r.URL.Query().Get("token"); t != "" {
		if subtle.ConstantTimeCompare([]byte(t), []byte(want)) == 1 {
			return true
		}
	}
	return s.authCheck(r) // 管理员会话或 Basic Auth 亦可
}

// handleDownload 提供内嵌的各平台 Agent 二进制下载。
// 路径: /api/v1/download/agent/{linux|esxi|openwrt|windows}/{amd64|arm64|arm|mipsle|mips}?ticket=<安装凭证>
//
// esxi / openwrt 是 linux 静态二进制的别名，方便一键脚本按平台标识下载；
// arm(GOARM=5) / mipsle / mips(GOMIPS=softfloat) 是路由器（OpenWrt）常用 CPU 架构，
// 与 amd64 / arm64 一样都是 CGO_ENABLED=0 的纯静态二进制，musl 直接可跑。
func (s *Server) handleDownload(w http.ResponseWriter, r *http.Request) {
	if !s.checkAgentToken(r) {
		fail(w, 401, "安装凭证无效或已过期：请从主控重新复制安装命令（URL 需带 ?ticket=<安装凭证>）；若使用了反向代理请确认查询串未被剥离")
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/download/agent/")
	parts := strings.Split(rest, "/")
	if len(parts) != 2 {
		http.NotFound(w, r)
		return
	}
	osName, arch := parts[0], parts[1]
	if osName != "linux" && osName != "esxi" && osName != "openwrt" && osName != "windows" {
		http.NotFound(w, r)
		return
	}
	// 合法架构白名单：未知值回退 amd64，保持旧版脚本兼容性。
	switch arch {
	case "amd64", "arm64", "arm", "mipsle", "mips":
	default:
		arch = "amd64"
	}
	// ESXi 复用 linux 静态二进制：VMkernel 兼容 Linux 系统调用，静态 Go 程序可直接运行。
	fileOS := osName
	switch osName {
	case "esxi":
		fileOS = "linux"
		arch = "amd64" // ESXi 仅提供 x86_64 版本
	case "openwrt":
		fileOS = "linux" // OpenWrt 复用 linux 静态二进制，按 CPU 架构选择
	}
	name := "agent-" + fileOS + "-" + arch
	if osName == "windows" {
		name += ".exe"
	}
	b, err := fs.ReadFile(s.bin, name)
	if err != nil {
		fail(w, 404, "Agent 二进制未打包（请用 make build 完整构建）: "+name)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="x-watch-agent`+map[bool]string{true: ".exe", false: ""}[osName == "windows"]+`"`)
	_, _ = w.Write(b)
}

func (s *Server) handleInstallSh(w http.ResponseWriter, r *http.Request) {
	if !s.checkAgentToken(r) {
		fail(w, 401, "安装凭证无效或已过期：请从主控重新复制安装命令（URL 需带 ?ticket=<安装凭证>）；若使用了反向代理请确认查询串未被剥离")
		return
	}
	s.store.Lock()
	token := s.store.Data.Settings.Token
	s.store.Unlock()
	script := strings.ReplaceAll(installShTemplate, "__MASTER__", masterBaseURL(r))
	script = strings.ReplaceAll(script, "__TOKEN_ENC__", encryptSecret(token))
	script = strings.ReplaceAll(script, "__TICKET__", common.MakeTicket(token, "agent", common.TicketTTL))
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	_, _ = w.Write([]byte(script))
}

func (s *Server) handleInstallPs1(w http.ResponseWriter, r *http.Request) {
	if !s.checkAgentToken(r) {
		fail(w, 401, "安装凭证无效或已过期：请从主控重新复制安装命令（URL 需带 ?ticket=<安装凭证>）；若使用了反向代理请确认查询串未被剥离")
		return
	}
	s.store.Lock()
	token := s.store.Data.Settings.Token
	s.store.Unlock()
	script := strings.ReplaceAll(installPs1Template, "__MASTER__", masterBaseURL(r))
	script = strings.ReplaceAll(script, "__TOKEN_ENC__", encryptSecret(token))
	script = strings.ReplaceAll(script, "__TICKET__", common.MakeTicket(token, "agent", common.TicketTTL))
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(script))
}

const installShTemplate = `#!/bin/sh
# X-Watch Agent one-click install
# POSIX sh - works on Linux / Alpine / VMware ESXi / OpenWrt (busybox)
# NOTE: output is English-only on purpose - avoids mojibake on non-UTF-8 terminals.
# Usage: curl -fsSL __MASTER__/install.sh | sh -s -- [node-name]
set -e
MASTER="__MASTER__"
# 令牌密文与短期安装凭证：均不是明文令牌
TOKEN="__TOKEN_ENC__"
TICKET="__TICKET__"
NAME="${1:-$(hostname 2>/dev/null || uname -n)}"

ESXI=0
OPENWRT=0
if [ -f /etc/vmware-release ] || [ -f /etc/vmware/esx.conf ] || [ "$(uname -s 2>/dev/null)" = "VMkernel" ]; then
  ESXI=1
fi
if [ -f /etc/openwrt_release ]; then
  OPENWRT=1
fi
if [ -f /etc/rc.common ] && [ -x /sbin/procd ]; then
  OPENWRT=1
fi
if grep -qi openwrt /etc/os-release 2>/dev/null; then
  OPENWRT=1
fi

PLAT=Linux
if [ "$ESXI" = "1" ]; then PLAT=VMware-ESXi; fi
if [ "$OPENWRT" = "1" ]; then PLAT=OpenWrt; fi
echo "== X-Watch Agent Install =="
echo "   Master: $MASTER"
echo "   Node:   $NAME"
echo "   Platform: $PLAT"

# ---- CPU architecture ----
# On OpenWrt, "uname -m" is "mips" on BOTH little and big endian MIPS, so it
# cannot pick the right binary. Prefer DISTRIB_ARCH from /etc/openwrt_release,
# then opkg's architecture list, and only then fall back to uname -m.
ARCH=$(uname -m)
GA=""
DA=""
if [ -f /etc/openwrt_release ]; then
  DA=$(sed -n "s/^DISTRIB_ARCH=//p" /etc/openwrt_release 2>/dev/null | tr -d '\047\042')
  case "$DA" in
    x86_64*) GA=amd64 ;;
    aarch64*|arm64*|armv8*) GA=arm64 ;;
    arm_*|armv*) GA=arm ;;
    mipsel*|mipsle*) GA=mipsle ;;
    mips64*) echo "!! OpenWrt mips64 target ($DA): no prebuilt Agent. Use an amd64/arm64/arm/mipsel/mips model, or cross-compile the Agent for this target"; exit 1 ;;
    mips_*) GA=mips ;;
  esac
fi
if [ -z "$GA" ] && command -v opkg >/dev/null 2>&1; then
  OA=$(opkg print-architecture 2>/dev/null | awk '{print $2}' | tr '\n' ' ')
  case "$OA" in
    *x86_64*) GA=amd64 ;;
    *aarch64*|*arm64*) GA=arm64 ;;
    *arm_*) GA=arm ;;
    *mipsel_*|*mipsle_*) GA=mipsle ;;
    *mips_*) GA=mips ;;
  esac
fi
if [ -z "$GA" ]; then
  case "$ARCH" in
    x86_64|amd64) GA=amd64 ;;
    aarch64|arm64|armv8*) GA=arm64 ;;
    armv*|arm) GA=arm ;;
    mipsel|mipsle) GA=mipsle ;;
    mips) GA=mipsle; echo "   !! uname -m=mips (endian unknown), assuming mipsle; if the Agent fails to run, download the mips build manually" ;;
    *) echo "!! unsupported arch: $ARCH"; exit 1 ;;
  esac
fi
if [ "$ESXI" = "1" ]; then GA=amd64; fi
if [ -n "$DA" ]; then
  echo "   Arch: $GA ($ARCH / $DA)"
else
  echo "   Arch: $GA ($ARCH)"
fi

# ---- mtr (optional, for traceroute on failure) ----
if [ "$ESXI" = "1" ]; then
  echo "==> ESXi: skip mtr package install (no package manager; traceroute fallback used)"
elif [ "$OPENWRT" = "1" ]; then
  echo "==> Install mtr (opkg)"
  if command -v opkg >/dev/null 2>&1; then
    opkg update >/dev/null 2>&1 || echo "   !! opkg update failed (offline / no feed)"
    opkg install mtr >/dev/null 2>&1 || echo "   !! mtr install failed (flash full?), path capture will use traceroute"
  else
    echo "   !! opkg not found, please run: opkg update && opkg install mtr"
  fi
else
  echo "==> Install mtr (path capture on failure)"
  if command -v apt-get >/dev/null 2>&1; then
    apt-get update -qq >/dev/null 2>&1 || true
    apt-get install -y mtr-tiny >/dev/null 2>&1 || echo "   !! mtr install failed, path capture will be unavailable"
  elif command -v apk >/dev/null 2>&1; then
    # Alpine: mtr is in the community repo, disabled on minimal installs.
    # Enable it by deriving the URL from the configured main repo (keeps custom mirrors).
    echo "==> Install mtr (Alpine; community repo)"
    REPOS=/etc/apk/repositories
    CURLINE=""
    if ! grep -Eq '^[[:space:]]*[^#].*/community' "$REPOS" 2>/dev/null; then
      CURLINE=$(awk '!/^#/ && /\/main/ { sub(/\/main.*/, "/community"); print; exit }' "$REPOS" 2>/dev/null || true)
      if [ -z "$CURLINE" ]; then
        AVER=$(sed -n 's/^\([0-9][0-9]*\.[0-9][0-9]*\).*/\1/p' /etc/alpine-release 2>/dev/null || true)
        if [ -n "$AVER" ]; then
          CURLINE="https://dl-cdn.alpinelinux.org/alpine/v$AVER/community"
        fi
      fi
      if [ -n "$CURLINE" ]; then
        echo "$CURLINE" >> "$REPOS" 2>/dev/null && echo "   enabled community repo: $CURLINE" || echo "   !! cannot write $REPOS; enable community manually"
      else
        echo "   !! cannot determine community repo; enable it in $REPOS manually"
      fi
    fi
    apk update >/dev/null 2>&1 || echo "   !! apk update failed (offline?)"
    apk add --no-cache mtr >/dev/null 2>&1 || echo "   !! mtr install failed, path capture will be unavailable"
  elif command -v yum >/dev/null 2>&1; then
    yum install -y mtr >/dev/null 2>&1 || echo "   !! mtr install failed, path capture will be unavailable"
  elif command -v dnf >/dev/null 2>&1; then
    dnf install -y mtr >/dev/null 2>&1 || echo "   !! mtr install failed, path capture will be unavailable"
  else
    echo "   !! please install mtr manually"
  fi
fi

# ---- install paths ----
if [ "$ESXI" = "1" ]; then
  BASE=/opt/x-watch
  EXE="$BASE/x-watch-agent"
  IDFILE="$BASE/agent.id"
  OSTAG=esxi
elif [ "$OPENWRT" = "1" ]; then
  # OpenWrt: /etc and /usr/bin live on the writable overlay (survive reboot).
  # /var and /tmp are tmpfs - never put the binary or the node id there.
  BASE=/etc/x-watch
  EXE=/usr/bin/x-watch-agent
  IDFILE="$BASE/agent.id"
  OSTAG=openwrt
else
  BASE=/var/lib/x-watch
  EXE=/usr/local/bin/x-watch-agent
  IDFILE="$BASE/agent.id"
  OSTAG=linux
fi

echo "==> Download Agent ($OSTAG/$GA)"
URL="$MASTER/api/v1/download/agent/$OSTAG/$GA?ticket=$TICKET"
mkdir -p "$BASE" "$(dirname "$EXE")"
if [ -f "$IDFILE" ]; then
  echo "==> Existing install found, keeping node id: $(cat "$IDFILE")"
fi
# Repeated install = clean reinstall over the old one. Node id (agent.id) is never
# removed, so the master keeps seeing the same node.
# Download to a temp file first: writing directly onto a running binary fails with
# "Text file busy" on Linux; rename atomically replaces it instead.
TMP="$EXE.new.$$"
# ticket + 已加密令牌双凭证：抗反向代理剥离查询串 / 票据过期（见主控 X-Install-* 头）
if command -v curl >/dev/null 2>&1; then
  curl -fsSL -H "X-Install-Ticket: $TICKET" -H "X-Install-Token: $TOKEN" "$URL" -o "$TMP"
else
  wget -qO "$TMP" --header="X-Install-Ticket: $TICKET" --header="X-Install-Token: $TOKEN" "$URL"
fi
chmod +x "$TMP"
mv -f "$TMP" "$EXE"
echo "==> Write Agent config (master version authoritative on reinstall)"
CFG="$(dirname "$EXE")/x-watch-agent.yaml"
cat > "$CFG" <<EOF
# X-Watch Agent 配置（重装时以主控内嵌版本为准）
master: ""
token: ""
name: ""
advertise_ip: ""
idfile: "$IDFILE"
poll: 5
ws: true
log_level: "info"
log_file: ""
log_max_size: 100
log_max_backups: 3
log_max_age: 28
log_compress: true
EOF
ARGS="-master $MASTER -token $TOKEN -name '$NAME' -idfile $IDFILE"

echo "==> Register service"
if [ "$ESXI" = "1" ]; then
  # Stop the old instance before rewriting the init script, otherwise its "already
  # running" guard keeps the just-downloaded binary from ever being started.
  [ -x /etc/init.d/x-watch-agent ] && /etc/init.d/x-watch-agent stop >/dev/null 2>&1 || true
  cat > /etc/init.d/x-watch-agent <<EOF
#!/bin/sh
### BEGIN INIT INFO
# Provides:          x-watch-agent
# Required-Start:    \$network
# Default-Start:     3 5
# Default-Stop:      0 6
# Short-Description: X-Watch Agent
### END INIT INFO
EXE="$EXE"
PID=/var/run/x-watch-agent.pid
LOG=/var/log/x-watch-agent.log
running() { [ -f "\$PID" ] && kill -0 "\$(cat "\$PID")" 2>/dev/null; }
case "\$1" in
  start)
    if running; then echo "x-watch-agent already running"; exit 0; fi
    nohup "\$EXE" -watchdog -master "$MASTER" -token "$TOKEN" -name "$NAME" -idfile "$IDFILE" >"\$LOG" 2>&1 &
    echo \$! >"\$PID"
    echo "x-watch-agent started"
    ;;
  stop)
    if running; then kill "\$(cat "\$PID")" 2>/dev/null; fi
    rm -f "\$PID"
    echo "x-watch-agent stopped"
    ;;
  restart)
    "\$0" stop; sleep 1; "\$0" start
    ;;
  status)
    if running; then echo "x-watch-agent running"; else echo "x-watch-agent stopped"; exit 1; fi
    ;;
  *) echo "Usage: \$0 {start|stop|restart|status}"; exit 1 ;;
esac
EOF
  chmod +x /etc/init.d/x-watch-agent
  if command -v chkconfig >/dev/null 2>&1; then
    chkconfig --add x-watch-agent >/dev/null 2>&1 || true
    chkconfig x-watch-agent on >/dev/null 2>&1 || true
  fi
  /etc/init.d/x-watch-agent start
  echo "   service: ESXi SysV (chkconfig)"
elif [ "$OPENWRT" = "1" ]; then
  # OpenWrt / procd: USE_PROCD=1 gives supervision + auto-respawn (like systemd
  # Restart=always). stdout/stderr go to logread - no log file written to flash.
  if [ -f /etc/init.d/x-watch-agent ]; then
    /etc/init.d/x-watch-agent stop >/dev/null 2>&1 || true
  fi
  cat > /etc/init.d/x-watch-agent <<EOF
#!/bin/sh /etc/rc.common
# X-Watch Agent (OpenWrt / procd)
START=99
STOP=10
USE_PROCD=1

start_service() {
  procd_open_instance
  procd_set_param command "$EXE" -master "$MASTER" -token "$TOKEN" -name "$NAME" -idfile "$IDFILE"
  procd_set_param respawn 3600 5 5
  procd_set_param stdout 1
  procd_set_param stderr 1
  procd_close_instance
}
EOF
  chmod +x /etc/init.d/x-watch-agent
  /etc/init.d/x-watch-agent enable >/dev/null 2>&1 || true
  /etc/init.d/x-watch-agent start >/dev/null 2>&1 || true
  echo "   service: OpenWrt procd (logread | grep x-watch)"
  echo "   paths:   $EXE / $IDFILE"
elif command -v systemctl >/dev/null 2>&1 && [ -d /etc/systemd/system ]; then
  cat > /etc/systemd/system/x-watch-agent.service <<EOF
[Unit]
Description=X-Watch Agent (monitor node)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=$EXE $ARGS
Restart=always
RestartSec=5
User=root

[Install]
WantedBy=multi-user.target
EOF
  systemctl daemon-reload
  systemctl enable x-watch-agent >/dev/null 2>&1 || true
  # enable --now alone does not restart an already-running unit: without an
  # explicit restart the old binary would keep serving after a reinstall.
  systemctl restart x-watch-agent >/dev/null 2>&1 || true
  echo "   service: systemd"
elif command -v rc-service >/dev/null 2>&1 && [ -d /etc/init.d ]; then
  # Alpine / OpenRC
  cat > /etc/init.d/x-watch-agent <<EOF
#!/sbin/openrc-run
name="X-Watch Agent"
description="X-Watch monitor node"
command="$EXE"
command_args="-watchdog $ARGS"
pidfile="/run/x-watch-agent.pid"
command_background="yes"
depend() {
  need net
}
EOF
  chmod +x /etc/init.d/x-watch-agent
  rc-update add x-watch-agent default >/dev/null 2>&1 || true
  rc-service x-watch-agent start >/dev/null 2>&1 || true
  echo "   service: OpenRC"
else
  # 无服务管理器（容器/精简系统）：nohup 后台运行
  pkill -f "$EXE" >/dev/null 2>&1 || true
  nohup "$EXE" -watchdog $ARGS >/var/log/x-watch-agent.log 2>&1 &
  echo "   service: none (started via nohup watchdog, log: /var/log/x-watch-agent.log)"
fi

echo "== Install finished. The node should appear on the master dashboard shortly =="
`

const installPs1Template = `# X-Watch Agent one-click install (Windows, run as Administrator)
# NOTE: output is English-only on purpose - some Windows consoles mis-decode UTF-8 (GBK codepage).
# Usage: irm http://<master>:18080/install.ps1 | iex
$ErrorActionPreference = "Stop"
$Master = "__MASTER__"
$Token  = "__TOKEN_ENC__"   # 令牌密文，不是明文
$Ticket = "__TICKET__"      # 短期安装凭证
$Name   = $env:COMPUTERNAME

Write-Host "== X-Watch Agent Install (Windows) =="
Write-Host "   Master: $Master   Node: $Name"

$BaseDir = "C:\x-watch"
New-Item -ItemType Directory -Force -Path $BaseDir | Out-Null

# ---- 0) Repair mode: if an older install exists, stop and clean it up first ----
# The old agent process locks x-watch-agent.exe, so the download below would fail
# on every channel. Node identity (agent.id) is kept, so this is a true in-place repair.
$prev = Get-ScheduledTask -TaskName "XWatchAgent" -ErrorAction SilentlyContinue
if ($prev) {
  Write-Host "==> Existing install found, repairing (stop old agent, keep node id)"
  try { Stop-ScheduledTask -TaskName "XWatchAgent" -ErrorAction SilentlyContinue } catch {}
  try { Unregister-ScheduledTask -TaskName "XWatchAgent" -Confirm:$false -ErrorAction Stop } catch {
    schtasks /End /TN "XWatchAgent" 2>$null | Out-Null
    schtasks /Delete /TN "XWatchAgent" /F 2>$null | Out-Null
  }
}
Get-Process -Name "x-watch-agent*" -ErrorAction SilentlyContinue | Stop-Process -Force -ErrorAction SilentlyContinue
Start-Sleep -Milliseconds 800
if (Test-Path "$BaseDir\agent.id") {
  Write-Host "   Existing install found, keeping node id: $(Get-Content "$BaseDir\agent.id" -Raw)"
}

# ---- 1) Reachability probe: report DNS / TCP / HTTP failures separately instead of one generic WebClient error ----
$uri = [Uri]$Master
try {
  $addrs = [Net.Dns]::GetHostAddresses($uri.Host) | ForEach-Object { $_.IPAddressToString }
  Write-Host "   DNS ok: $($addrs -join ', ')"
} catch {
  throw "Cannot resolve host '$($uri.Host)'. Check DNS / hosts on this node. ($($_.Exception.Message))"
}
$port = $uri.Port
if ($port -le 0) { $port = 80 }
$tcp = New-Object Net.Sockets.TcpClient
try {
  $iar = $tcp.BeginConnect($uri.Host, $port, $null, $null)
  if (-not $iar.AsyncWaitHandle.WaitOne(5000)) { throw "connect timeout after 5s" }
  $tcp.EndConnect($iar)
  Write-Host "   TCP $($uri.Host):$port ok"
} catch {
  throw "Cannot connect to $($uri.Host):$port - firewall / security group / port not exposed? ($($_.Exception.Message))"
} finally { $tcp.Close() }

Write-Host "==> Download Agent (windows/amd64)"
$dlUrl   = "$Master/api/v1/download/agent/windows/amd64?ticket=$Ticket"
$outFile = "$BaseDir\x-watch-agent.exe"
$errors  = New-Object System.Collections.ArrayList

function Test-AgentFile {
  if (-not (Test-Path $outFile)) { return $false }
  $fi = Get-Item $outFile
  if ($fi.Length -lt 1048576) {
    [void]$errors.Add("file too small: $($fi.Length) bytes (got an error page instead of the agent)")
    Remove-Item $outFile -Force -ErrorAction SilentlyContinue
    return $false
  }
  $fs = [IO.File]::OpenRead($outFile)
  $b = New-Object byte[] 2
  $n = $fs.Read($b, 0, 2)
  $fs.Close()
  if ($n -lt 2 -or $b[0] -ne 0x4D -or $b[1] -ne 0x5A) {
    [void]$errors.Add("file is not a Windows executable (no MZ header)")
    Remove-Item $outFile -Force -ErrorAction SilentlyContinue
    return $false
  }
  return $true
}
function Get-InnerMessage($err) {
  $m = $err.Exception.Message
  if ($err.Exception.InnerException) { $m = "$m / $($err.Exception.InnerException.Message)" }
  return $m
}

# ---- 2) Download with fallbacks: curl.exe -> WebClient(proxy) -> WebClient(direct) -> BITS ----
if (Get-Command curl.exe -ErrorAction SilentlyContinue) {
  try {
    & curl.exe -fsSL --connect-timeout 10 --max-time 180 -H "X-Install-Ticket: $Ticket" -H "X-Install-Token: $Token" "$dlUrl" -o "$outFile"
    if ($LASTEXITCODE -ne 0) { throw "curl.exe exit code $LASTEXITCODE" }
    if (Test-AgentFile) { Write-Host "   downloaded via curl.exe" }
  } catch { [void]$errors.Add("curl.exe: $(Get-InnerMessage $_)"); Remove-Item $outFile -Force -ErrorAction SilentlyContinue }
}

if (-not (Test-AgentFile)) {
  try {
    try { [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]'Tls12,Tls11,Tls' } catch {}
    $wc = New-Object Net.WebClient
    $wc.Headers.Add("X-Install-Ticket", [string]$Ticket)
    $wc.Headers.Add("X-Install-Token",  [string]$Token)
    $wc.DownloadFile($dlUrl, $outFile)
    $wc.Dispose()
    if (Test-AgentFile) { Write-Host "   downloaded via WebClient (system proxy)" }
  } catch { [void]$errors.Add("WebClient(proxy): $(Get-InnerMessage $_)"); Remove-Item $outFile -Force -ErrorAction SilentlyContinue }
}

if (-not (Test-AgentFile)) {
  try {
    $wc = New-Object Net.WebClient
    $wc.Proxy = $null   # some nodes have a broken system proxy; direct connection is the only way out
    $wc.Headers.Add("X-Install-Ticket", [string]$Ticket)
    $wc.Headers.Add("X-Install-Token",  [string]$Token)
    $wc.DownloadFile($dlUrl, $outFile)
    $wc.Dispose()
    if (Test-AgentFile) { Write-Host "   downloaded via WebClient (direct)" }
  } catch { [void]$errors.Add("WebClient(direct): $(Get-InnerMessage $_)"); Remove-Item $outFile -Force -ErrorAction SilentlyContinue }
}

if (-not (Test-AgentFile)) {
  try {
    Start-BitsTransfer -Source $dlUrl -Destination $outFile -TransferType Download -ErrorAction Stop
    if (Test-AgentFile) { Write-Host "   downloaded via BITS" }
  } catch { [void]$errors.Add("BITS: $(Get-InnerMessage $_)"); Remove-Item $outFile -Force -ErrorAction SilentlyContinue }
}

if (-not (Test-AgentFile)) {
  Write-Host "!! Agent download failed. Attempts:" -ForegroundColor Yellow
  foreach ($e in $errors) { Write-Host "   - $e" -ForegroundColor Yellow }
  throw "Agent download failed. Re-copy the install command from the master (URL with ?ticket=), verify this node can reach $Master on port $port, and check proxy / antivirus interception."
}
Write-Host "   downloaded $((Get-Item $outFile).Length) bytes"

Write-Host "==> Write Agent config (master version authoritative on reinstall)"
@(
'# X-Watch Agent config (reinstall always uses the master-bundled binary)'
'master: ""'
'token: ""'
'name: ""'
'advertise_ip: ""'
'idfile: "C:\x-watch\agent.id"'
'poll: 5'
'ws: true'
'log_level: "info"'
'log_file: ""'
'log_max_size: 100'
'log_max_backups: 3'
'log_max_age: 28'
'log_compress: true'
) | Set-Content -Path "$BaseDir\x-watch-agent.yaml" -Encoding UTF8
$exe    = "$BaseDir\x-watch-agent.exe"
$q      = [char]34
$argStr = "-watchdog -master $Master -token $Token -name $q$Name$q -idfile $BaseDir\agent.id"

Write-Host "==> Register scheduled task (auto start on boot, auto restart on crash)"
# -watchdog: the program itself supervises the worker process and restarts it in seconds
# -Settings: no execution time limit (default 72h kills it), restart 1 minute after failure, single instance
# NOTE: -Settings must be passed explicitly, otherwise none of these policies are persisted.
$act = New-ScheduledTaskAction -Execute $exe -Argument $argStr -WorkingDirectory $BaseDir
$trg = New-ScheduledTaskTrigger -AtStartup
try {
  $set = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -StartWhenAvailable -MultipleInstances IgnoreNew -ExecutionTimeLimit ([TimeSpan]::Zero) -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1)
} catch {
  $set = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -StartWhenAvailable -MultipleInstances IgnoreNew
}
Register-ScheduledTask -TaskName "XWatchAgent" -Action $act -Trigger $trg -Settings $set -User "SYSTEM" -RunLevel Highest -Force | Out-Null
Start-ScheduledTask -TaskName "XWatchAgent"

Write-Host "== Install finished. The node should appear on the master dashboard shortly =="
`
