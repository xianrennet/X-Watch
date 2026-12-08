# X-Watch 分布式网络与主机监控系统

一个基于 Go + SQLite 的分布式**网络质量监控 + 节点主机监控**系统 [快速开始](#快速开始) • [截图](#截图) • [功能特性](#功能特性) • [文档](#文档)

## 简介

X-Watch 采用「主控 + 多节点」架构：主控负责调度拨测任务、汇聚结果、判定故障并告警，节点执行 ICMP / TCP / HTTP(S) / DNS 拨测并采集本机资源。Web 前端与各平台 Agent 全部内嵌于单个可执行文件，数据集中存储于 SQLite，拷贝目录即可部署迁移，无需任何第三方运行时依赖。

两大核心能力：

- **网络监控**：从任意节点对目标发起 Ping / TCP / HTTP(S) / DNS 拨测，实时掌握链路时延、丢包与可用性；故障自动告警并附带双向 MTR 路径诊断，快速定位问题所在跳。
- **节点主机监控**：持续采集每台节点的 CPU、内存、磁盘、温度、网卡流量与硬件信息，配合 6 张趋势图与离线地图大屏，随时掌握机器健康与资源状况。

## 功能特性

- **📊 多协议拨测**：ICMP Ping / TCP 端口 / HTTP(S) / DNS 解析，支持 IPv4 / IPv6 双栈与节点互拨（`node:<节点ID>`），HTTP 支持关键字校验与 SSL 证书到期告警。
- **🖥️ 主机资源监控**：CPU（频率 / 物理核心 / 线程）、内存（内存条明细）、磁盘分区与 IO、网卡流量、温度、GPU、电池、SMART 健康、运行环境与设备型号。
- **🚨 故障判定与告警**：连续失败 N 次告警 / 连续成功 N 次恢复，Ping 故障自动附带双向 MTR；支持企业微信 / 钉钉 / 飞书 / 邮件 / 自定义 Webhook。
- **🗺️ 离线态势大屏**：中国 / 全球地图一键切换，纯离线内置地图数据无需 key；节点光点按在线状态着色，拨测飞线按任务与真实解析 IP 绘制。
- **🔐 安全通信**：管理密码与接入令牌加密落盘，Agent 走 HMAC 挑战应答（令牌不进网络），节点主动连接无需入站端口，登录三级防护。
- **📦 轻量部署**：Go 静态编译单文件，覆盖 Windows / Linux（amd64 / arm64 / arm / MIPS）/ OpenWrt / ESXi；服务安装默认启用守护进程自动拉起。
- **💾 数据可迁移**：SQLite 单文件存储，保留时长可设；可选 Prometheus / VictoriaMetrics remote write 增量导出。
- **🕐 时间同步**：主控 NTP 自动校时，并联动下发校时指令到所有节点，避免时钟偏差导致误判。

详细功能说明请参考 [功能与页面说明](功能与页面说明.md)。

## 截图

**监控总览**

![监控总览](screenshots/02-overview.png)

**节点状态**

![节点状态](screenshots/03-agents.png)

**拨测任务**

![拨测任务](screenshots/04-tasks.png)

**网络态势大屏**

![网络态势大屏](screenshots/10-screen.png)

**监控设置**

![监控设置](screenshots/07-settings.png)

> 全部页面截图见 [screenshots/](screenshots/) 目录：登录页、监控总览、节点状态、拨测任务、故障事件、告警记录、系统设置、系统日志、关于系统与大屏展示。

## 快速开始

### 1. 部署主控

```bash
#  Linux（拷贝对应平台二进制后，注册为系统服务并启动）
chmod +x x-watch-master-linux-amd64
./x-watch-master-linux-amd64 -install-service

#  Windows：以管理员权限运行
#  x-watch-master-windows-amd64.exe -install-service
```

浏览器打开 `http://主控IP:18080`，初始账号 `admin` / `x-watch123`（**请登录后立即修改密码**）。

### 2. 接入节点

在 Web「节点状态」页复制一键安装命令，到目标机器执行：

```bash
sh install-agent.sh http://主控IP:18080 <接入令牌> 节点名称
```

一键脚本会自动下载对应架构的 Agent、注册开机自启（systemd / OpenRC / procd / ESXi / Windows 计划任务），节点随即在列表中上线。

### 3. 创建监控任务

在 Web「拨测任务」页新建任务，选择执行节点与拨测目标（可勾选节点互拨或填写自定义 IP / 域名），设置拨测间隔与告警阈值即可开始监控。故障会在「故障事件」留痕并推送到配置的告警渠道。

详细文档：[部署指南](部署指南.md)

## 文档

- [功能与页面说明](功能与页面说明.md)
- [部署指南](部署指南.md)
- [配置说明](配置说明.md)
- [API 调用说明](API调用说明.md)

## 环境要求

- 主控：Windows x64 / Linux（amd64、arm64、arm、MIPS），Go 静态编译，无运行时依赖。
- 节点：Windows x64 / Linux 各主流架构 / OpenWrt 路由器 / VMware ESXi。
- 浏览器：现代浏览器（Chrome / Edge / Firefox 等）。
- 存储：SQLite 单文件，随程序自动创建于 `data/` 目录。

## 发布包内容

```
X-Watch/
├── bin/                                 预编译二进制（主控 3 种 + Agent 6 种）
├── src/                                 完整源码（含测试与部署脚本）
├── SHA256SUMS.txt                       二进制校验清单
├── update.xml                           版本更新清单样例
├── x-watch.yaml.example                 主控配置文件示例
├── x-watch-agent.yaml                   Agent 配置文件示例
├── README.md                            本说明
├── 功能与页面说明.md / 部署指南.md / 配置说明.md / API调用说明.md
```

## 许可

Copyright (c) 2026 xianrennet@qq.com

本软件仅供个人非商业学习、研究使用。
禁止任何形式的商业使用，包括但不限于售卖、作为 SaaS 对外提供服务、集成到商业产品。

如需商业授权，请联系版权持有人。

允许个人自行修改源码，修改后的版本同样遵守本许可。

本软件按现状提供，不提供任何保证，作者不对使用造成的任何损失承担责任。
