# X-Watch API 调用说明

**版本：v1.0.0**

X-Watch 主控提供 Web 管理界面与 HTTP JSON API，默认地址 `http://<主控IP>:18080`。API 分为两类：**管理接口**（需登录会话）与 **Agent 通信接口**（令牌认证）。

## 一、通用约定

- 请求/响应体均为 JSON（除特别说明），响应统一为 JSON 对象或数组。
- 错误响应：`{"error": "错误说明"}`；成功多为 `{"ok":"1"}` 或直接返回数据对象。
- 管理接口通过登录 Cookie 鉴权：`Set-Cookie: xw_session=<token>; HttpOnly`。未登录访问受保护接口会被网关拦截并跳转 `/login`。
- 绕过登录可直接用登录接口获取 Cookie（见下）。

## 二、鉴权与登录

### 登录流程

```bash
# 1. 登录（POST，JSON）
curl -c cookies.txt -X POST http://127.0.0.1:18080/api/v1/login \
  -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"x-watch123"}'
# 成功：{"ok":"1"}，Cookie 写入 cookies.txt

# 2. 带 Cookie 调用管理接口
curl -b cookies.txt http://127.0.0.1:18080/api/v1/tasks
```

> 连续登录失败会触发图片验证码（`/api/v1/captcha` 取 `id` + `image`），登录时附加 `"captcha_id"`、`"captcha_code"`；再多则临时封禁、全站锁定。

| 接口 | 方法 | 鉴权 | 说明 |
|---|---|---|---|
| `/api/v1/login` | POST | 免登录 | 登录，参数 `username`/`password`/可选 `captcha_id`/`captcha_code` |
| `/api/v1/logout` | GET/POST | 免登录 | 退出登录 |
| `/api/v1/login-info` | GET | 免登录 | 返回 `{"default_pass": bool}`，是否初始密码 |
| `/api/v1/login-state` | GET | 免登录 | 当前 IP 的防护状态（验证码需求/封禁/锁定） |
| `/api/v1/captcha` | GET | 免登录 | 生成一次性图片验证码，返回 `{"id","image"}` |

## 三、管理接口清单

以下接口均需登录 Cookie（`-b cookies.txt`）。

### 3.1 总览与历史

| 接口 | 方法 | 说明 |
|---|---|---|
| `/api/v1/overview` | GET | 总览数据：节点状态、任务健康度、最新时延/丢包、告警统计 |
| `/api/v1/task-history` | GET | 任务历史趋势（按任务 ID / 时间范围查询） |
| `/api/v1/agent-history` | GET | 节点资源历史趋势 |
| `/api/v1/mesh` | GET | 节点互拨拓扑与结果 |
| `/api/v1/host` | GET | 主控本机系统信息与资源监控（12 小时，含带宽） |
| `/api/v1/geo` | GET | IP 归属地查询（服务端代理，本地库优先） |

### 3.2 任务管理

| 接口 | 方法 | 说明 |
|---|---|---|
| `/api/v1/tasks` | GET | 列出全部任务（按名称排序） |
| `/api/v1/tasks` | POST | 创建/更新任务（提交 `common.Task` JSON） |
| `/api/v1/tasks?id=x` | DELETE | 删除指定任务 |
| `/api/v1/tasks/batch` | POST | 批量操作：`{"action":"delete\|enable\|disable\|patch","ids":[...],"fields":{...}}` |
| `/api/v1/tasks/apply-defaults` | POST | 将全局默认阈值套用到任务 |
| `/api/v1/mtr/manual` | POST | 手动立即采集 MTR |

**任务对象 `common.Task` 关键字段：**

| 字段 | 类型 | 说明 |
|---|---|---|
| `id` | string | 任务 ID |
| `name` | string | 任务名称 |
| `type` | string | `ping` / `tcp` / `http` / `dns` |
| `sources` | []string | 执行拨测的节点 ID 列表 |
| `target` | string | 目标主机/IP；`node:<节点ID>` 表示节点互拨 |
| `ip_version` | string | `""`=自动 / `ipv4` / `ipv6` |
| `port` | int | TCP/HTTP 端口 |
| `path` | string | HTTP 路径 |
| `interval_sec` | int | 拨测间隔（秒） |
| `latency_ms` | int | 延迟阈值（0=不检测） |
| `loss_threshold` | int | 丢包阈值（0=用全局默认） |
| `ssl_warn_days` | int | SSL 剩余天数告警（0=不检测） |
| `expect_keyword` | string | HTTP 响应关键字校验 |
| `dns_server` | string | DNS 任务指定 DNS 服务器 |
| `fail_threshold` / `success_threshold` | int | 连续失败告警 / 成功恢复次数 |
| `enabled` | bool | 是否启用 |
| `alert_channels` | []string | 任务告警渠道（空=所有已启用渠道） |

批量 `patch` 的 `fields` 支持：`interval`、`latency`、`loss`、`ssl`、`fail`、`ok`、`set_channels`、`channels`。

### 3.3 节点管理

| 接口 | 方法 | 说明 |
|---|---|---|
| `/api/v1/agent/reverse` | POST | 节点反向接入管理 |
| `/api/v1/agent/rename` | POST | 重命名节点 |
| `/api/v1/agent/note` | POST | 设置节点备注 |
| `/api/v1/agent/delete` | POST | 删除节点 |
| `/api/v1/agent/removed` | GET/POST | 查看/清除已卸载节点记录 |
| `/api/v1/agent/upgrade` | POST | 远程升级节点 Agent（主控下发指令） |
| `/api/v1/agent/reset-id` | POST | 重置节点 ID（需 v1.0.0 及以上 Agent） |
| `/api/v1/agent/timesync` | POST | 手动下发校时指令：`{"id":"节点ID"}` 或 `{"ids":[...]}`，节点下次心跳与 NTP 服务器同步系统时钟并回执结果 |

### 3.4 故障与告警

| 接口 | 方法 | 说明 |
|---|---|---|
| `/api/v1/incidents` | GET | 故障事件列表（含 MTR 诊断） |
| `/api/v1/alerts` | GET | 告警记录列表 |
| `/api/v1/logs` | GET/DELETE | 系统日志查询 / 清空 |
| `/api/v1/logs/export` | GET | 系统日志 CSV 导出 |

### 3.5 设置与运维

| 接口 | 方法 | 说明 |
|---|---|---|
| `/api/v1/settings` | GET | 读取设置（敏感字段掩码；含 `token_enc` 密文、`install_ticket` 安装凭据） |
| `/api/v1/settings` | PUT | 保存设置（仅提交字段生效，局部更新不覆盖其它字段） |
| `/api/v1/settings/token` | POST | 管理员确认后单独取明文令牌 |
| `/api/v1/settings/test` | POST | 测试所有已启用告警渠道（无请求体，按当前配置群发测试消息） |
| `/api/v1/settings/offline-channels` | POST | 节点离线告警渠道配置 |
| `/api/v1/timesync` | GET/POST | 系统时间同步：GET 状态 / POST 立即同步 |
| `/api/v1/remotewrite` | POST | 立即推送一次 remote write（连通性测试） |
| `/api/v1/update` | GET/POST | 版本更新检测：GET 缓存结果 / POST 立即检查 |
| `/api/v1/admin/password` | POST | 修改管理员密码：`{"old","new","confirm"}` |

### 3.6 IP 归属地库管理

| 接口 | 方法 | 说明 |
|---|---|---|
| `/api/v1/geo/ip2region` | GET/PUT | 本地 xdb 库状态 / 路径配置 |
| `/api/v1/geo/ip2region/check` | GET | 路径存在性校验（只读） |
| `/api/v1/geo/ip2region/upload` | POST | 上传 xdb 文件 |
| `/api/v1/geo/ip2region/test` | POST | 单 IP 查询测试 |
| `/api/v1/geo/ip2region/fetch` | POST | 在线获取官方 xdb |

### 3.7 安装与下载

| 接口 | 方法 | 说明 |
|---|---|---|
| `/install.sh` | GET | Linux Agent 一键安装脚本 |
| `/install.ps1` | GET | Windows Agent 安装脚本 |
| `/api/v1/download/agent/<os>/<arch>` | GET | 下载对应平台 Agent 二进制；需 `?ticket=<安装凭证>` 或 `?token=<令牌>` 或管理员会话 |

其中 `<os>` 为 `linux` / `esxi` / `openwrt` / `windows`，`<arch>` 为 `amd64` / `arm64` / `arm` / `mipsle` / `mips`（未知架构回退 amd64）。安装凭证 `ticket` 由 `/api/v1/settings` 返回的 `install_ticket` 字段提供，有有效期。

## 四、Agent 通信协议

Agent 主动连接主控，**无需入站端口**；WebSocket 为主通道，HTTP 轮询为兜底，断线自动切换。

### 4.1 HTTP 心跳（兜底）

```
POST /api/v1/agent/poll
Content-Type: application/json
```

请求体 `common.PollReq` 关键字段：

| 字段 | 说明 |
|---|---|
| `agent_id` | 节点 ID |
| `name` / `os` / `arch` / `version` | 节点标识与版本 |
| `sys_info` | 系统资源信息（CPU/内存/磁盘/温度/网卡等） |
| `results` | 本轮拨测结果 `[]ProbeResult` |
| `time_sync_reports` | 校时回执 |
| `client_ts` | 报文时间戳（毫秒，主控据此仲裁节点时钟） |
| `transport` | 传输通道标识 |
| `proof` / `proof_ts` / `proof_nonce` | HMAC 防重放凭证（令牌不进网络） |

响应 `common.PollResp` 关键字段：`server_ts`（服务端时间戳）、`commands`（下发指令，如 `run_mtr`）、`assignments`（任务分配）、`ntp_addr`（校时地址）等。

鉴权失败返回 `401`（令牌不匹配或时钟偏差超窗口，Agent 会自动重新校准后重试）。

### 4.2 WebSocket 主通道

```
GET /api/v1/agent/ws    （Upgrade: websocket）
```

消息为 JSON，统一结构 `{"type": "...", "id": "...", "ack": "...", "data": {...}}`：

| type | 方向 | 说明 |
|---|---|---|
| `hello` | Agent → 主控 | 握手（携带心跳信息与 HMAC 凭证） |
| `hello_resp` | 主控 → Agent | 握手确认 |
| `poll` | Agent → 主控 | 心跳/结果上报 |
| `push_cmd` | 主控 → Agent | 下发指令（Agent 回 `ack`） |
| `error` | 主控 → Agent | 鉴权/业务错误（Agent 收到后回退 HTTP） |

- 连接建立后 75 秒读超时续期；握手成功后清除初始超时。
- 单写协程 + pending 缓冲，ACK 去重。
- 断线指数退避重连；重连踢旧连接；WS 不可用时立即回退 HTTP 心跳。

### 4.3 公开时间接口

```
GET /api/v1/time    → {"server_ts": <毫秒时间戳>}
```

免登录，供 Agent 重启后校准心跳凭证时钟（不修改系统时间）。

## 五、remote write 指标

启用 remote write 后，主控按间隔把拨测结果增量导出到 Prometheus / VictoriaMetrics（标准 protobuf + snappy）：

**拨测类** `xwatch_probe_*`
| 指标 | 含义 |
|---|---|
| `xwatch_probe_latency_ms` | 平均时延（ms） |
| `xwatch_probe_loss_pct` | 丢包率（%） |
| `xwatch_probe_ok` | 拨测是否成功（0/1） |
| `xwatch_probe_ssl_days` | SSL 证书剩余天数（HTTPS 任务） |

**节点资源类** `xwatch_node_*`
| 指标 | 含义 |
|---|---|
| `xwatch_node_cpu_pct` | CPU 使用率 |
| `xwatch_node_mem_pct` | 内存使用率 |
| `xwatch_node_net_rx_bps` / `xwatch_node_net_tx_bps` | 网卡收/发速率（B/s） |
| `xwatch_node_disk_read_bps` / `xwatch_node_disk_write_bps` | 磁盘读/写速率（B/s） |
| `xwatch_node_cputemp` / `xwatch_node_gputemp` / `xwatch_node_boardtemp` / `xwatch_node_disktemp` | 温度（°C） |

样本携带任务/节点/目标等标签（含 `__name__` 指标名标签），可按 label 在 Prometheus / Grafana 中多维查询。

## 六、调用示例

```bash
BASE=http://127.0.0.1:18080

# 登录并保存 Cookie
curl -c cj.txt -s -X POST $BASE/api/v1/login \
  -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"x-watch123"}'

# 列出任务
curl -b cj.txt -s $BASE/api/v1/tasks

# 创建一个 Ping 任务（IPv4，10 秒间隔）
curl -b cj.txt -s -X POST $BASE/api/v1/tasks \
  -H 'Content-Type: application/json' \
  -d '{"name":"百度v4","type":"ping","sources":["ag_xxx"],"target":"www.baidu.com",
       "ip_version":"ipv4","interval_sec":10,"enabled":true}'

# 批量禁用任务
curl -b cj.txt -s -X POST $BASE/api/v1/tasks/batch \
  -H 'Content-Type: application/json' \
  -d '{"action":"disable","ids":["任务ID"]}'

# 立即检查更新
curl -b cj.txt -s -X POST $BASE/api/v1/update

# 测试告警渠道（无请求体，群发测试消息到所有已启用渠道）
curl -b cj.txt -s -X POST $BASE/api/v1/settings/test

# 立即同步系统时间
curl -b cj.txt -s -X POST $BASE/api/v1/timesync

# 测试 remote write 连通性
curl -b cj.txt -s -X POST $BASE/api/v1/remotewrite

# 下载 Linux amd64 Agent（凭安装凭证 ticket，或改用 ?token= 令牌 / 管理会话）
curl -sO "$BASE/api/v1/download/agent/linux/amd64?ticket=<install_ticket>"
```

> 说明：`/api/v1/settings/test` 等接口的请求体字段以实际页面提交为准；业务设置的完整字段见 [配置说明](配置说明.md#五web设置页业务设置存于-sqlite)。
