// Package common 定义主控与监控节点之间的通信协议结构。
package common

import "time"

// Version 统一版本号（主控与 Agent 保持一致，发布时同步更新）。
const Version = "1.0.0"

// TimeSyncStatus 最近一次系统时间同步记录（持久化，界面展示用）。
type TimeSyncStatus struct {
	LastAtMS int64  `json:"last_at_ms,omitempty"` // Unix 毫秒，0=从未同步
	LastOK   bool   `json:"last_ok,omitempty"`
	LastMsg  string `json:"last_msg,omitempty"`
	OffsetMs int64  `json:"offset_ms,omitempty"`
}

// Settings 主控全局设置（持久化到 SQLite）。
// 注意：管理员账号与密码保存在程序目录的 x-watch.yaml 中，不进入数据库。
type Settings struct {
	Token           string `json:"token"`            // Agent 接入令牌
	WebhookURL      string `json:"webhook_url"`      // 企业微信群机器人 Webhook 地址
	SystemName      string `json:"system_name"`      // 系统名称，用于告警标题
	SystemSubtitle  string `json:"system_subtitle"`  // 已废弃：副标题功能已移除，保留字段仅为兼容旧配置
	ReversePublic   bool   `json:"reverse_public"`   // 回程 MTR 对内网节点使用公网地址
	RetentionDays   int    `json:"retention_days"`   // 监测数据保留时长（天，1-180）
	LossThreshold   int    `json:"loss_threshold"`   // 全局丢包率阈值（%，默认100=全丢包才判故障，0=不判定）
	PingCount       int    `json:"ping_count"`       // 全局 Ping 快连包数（默认 10，1-100）
	DefaultInterval int    `json:"default_interval"` // 默认拨测间隔（秒，任务未指定时使用）
	DefaultLatency  int    `json:"default_latency"`  // 默认延迟告警阈值（ms，任务未指定时使用，0=不检测）
	DefaultSSLDays  int    `json:"default_ssl_days"` // 默认 SSL 证书剩余告警天数（任务未指定时使用）
	DefaultFail     int    `json:"default_fail"`     // 默认连续失败 N 次触发告警
	DefaultOK       int    `json:"default_ok"`       // 默认连续成功 N 次判定恢复

	// 系统时间同步（NTP）：主控定期用 NTP 校准本机系统时钟，避免时钟漂移影响监控时间轴。
	TimeSyncEnabled  bool   `json:"time_sync_enabled"`  // 启用自动同步
	TimeSyncServer   string `json:"time_sync_server"`   // NTP 服务器 key：default/ntsc/aliyun/tencent/baidu/intl/custom
	TimeSyncCustom   string `json:"time_sync_custom"`   // 自定义 NTP 地址（server=custom 时生效）
	TimeSyncInterval int    `json:"time_sync_interval"` // 同步间隔（分钟，1-1440，默认 60）
	TimeSyncTZ       string `json:"time_sync_tz"`       // 时区（空=跟随系统不修改，如 Asia/Shanghai）

	// 节点时间同步：主控同步时向节点下发校时指令，并按偏差自动补发；最近同步记录持久化。
	AgentTimeSyncEnabled bool           `json:"agent_time_sync_enabled"`
	TimeSyncStatus       TimeSyncStatus `json:"time_sync_status,omitempty"`

	IP2RegionPathV4 string `json:"ip2region_path_v4"` // IPv4 本地 xdb 库路径（空=未启用；全离线，不回退线上）
	IP2RegionPathV6 string `json:"ip2region_path_v6"` // IPv6 本地 xdb 库路径（空=未启用；全离线，不回退线上）
	IP2RegionPath   string `json:"ip2region_path"`    // 旧版单库字段，仅供启动时自动迁移到上面两个字段

	// 告警渠道（可多选启用）
	AlertWecom     bool   `json:"alert_wecom"`     // 企业微信机器人
	AlertDingtalk  bool   `json:"alert_dingtalk"`  // 钉钉机器人
	AlertFeishu    bool   `json:"alert_feishu"`    // 飞书机器人
	AlertEmail     bool   `json:"alert_email"`     // 邮件
	WecomSecret    string `json:"wecom_secret"`    // 企业微信 Webhook 密钥（可选，可替代 URL 中的 key）
	DingTalkURL    string `json:"dingtalk_url"`    // 钉钉机器人 Webhook
	DingTalkSecret string `json:"dingtalk_secret"` // 钉钉加签密钥（可选）
	FeishuURL      string `json:"feishu_url"`      // 飞书机器人 Webhook
	FeishuSecret   string `json:"feishu_secret"`   // 飞书加签密钥（可选）
	AlertCustom    bool   `json:"alert_custom"`    // 自定义 Webhook
	CustomURL      string `json:"custom_url"`      // 自定义 Webhook 地址（POST JSON {"text":...}）
	SMTPHost       string `json:"smtp_host"`       // SMTP 服务器
	SMTPPort       int    `json:"smtp_port"`       // SMTP 端口（465=SSL，587/25=STARTTLS）
	SMTPUser       string `json:"smtp_user"`
	SMTPPass       string `json:"smtp_pass"`
	EmailFrom      string `json:"email_from"` // 发件人（一般同 SMTPUser）
	EmailTo        string `json:"email_to"`   // 收件人，逗号分隔

	// 邮件传输安全（可选）：留空按端口自动（465=隐式 TLS，其余=STARTTLS）
	EmailTLS        string `json:"email_tls"`         // implicit | starttls | 空=按端口自动
	EmailSkipVerify bool   `json:"email_skip_verify"` // 跳过 TLS 证书校验（自签名证书场景）

	// 告警通知模板（留空使用内置默认格式；支持占位符见 alert.go）
	AlertTplIssue          string `json:"alert_tpl_issue"`           // 故障 / 异常类告警正文模板
	AlertTplRecover        string `json:"alert_tpl_recover"`         // 恢复类通知正文模板
	AlertSubjectTpl        string `json:"alert_subject_tpl"`         // 故障告警邮件标题模板
	AlertRecoverSubjectTpl string `json:"alert_recover_subject_tpl"` // 恢复通知邮件标题模板

	// 节点离线告警推送渠道（可多选，值为 AlertChannel* 常量；空=所有已启用渠道）
	OfflineAlertChannels []string `json:"offline_alert_channels,omitempty"`

	// Prometheus / VictoriaMetrics remote write 导出（可选，默认关闭）
	RemoteWriteEnabled  bool   `json:"remote_write_enabled"`  // 启用导出
	RemoteWriteURL      string `json:"remote_write_url"`      // 完整写入端点，如 http://vm:8428/api/v1/write
	RemoteWriteToken    string `json:"remote_write_token"`    // 可选 Bearer Token
	RemoteWriteInterval int    `json:"remote_write_interval"` // 导出间隔（秒，5-86400，默认 30）
}

// SysInfo 节点机器信息（Agent 定期采集，随心跳上报，用于节点详情卡片）。
type SysInfo struct {
	OSName        string      `json:"os_name"`                   // 操作系统名称（如 Debian 12 / Windows Server 2016 Standard）
	OSVersion     string      `json:"os_version,omitempty"`      // 系统版本详情（版本代号 / Build / 版本类型 / 位数）
	Kernel        string      `json:"kernel,omitempty"`          // 内核版本（Linux）/ 系统版本号（Windows）
	Arch          string      `json:"arch"`                      // 硬件架构
	CPUModel      string      `json:"cpu_model,omitempty"`       // CPU 型号
	CPUCores      int         `json:"cpu_cores,omitempty"`       // 逻辑核心数
	PhysCores     int         `json:"phys_cores,omitempty"`      // 物理核心数（0=不支持）
	CPUPercent    float64     `json:"cpu_percent,omitempty"`     // CPU 使用率（%，两次采样间隔内）
	MemTotal      uint64      `json:"mem_total,omitempty"`       // 物理内存总量（字节）
	MemUsed       uint64      `json:"mem_used,omitempty"`        // 已用内存（字节）
	MemModules    []MemModule `json:"mem_modules,omitempty"`     // 物理内存条明细（根数 / 单根容量 / 频率 / 类型）
	SwapTotal     uint64      `json:"swap_total,omitempty"`      // Swap 总量（字节）
	SwapUsed      uint64      `json:"swap_used,omitempty"`       // Swap 已用（字节）
	DiskTotal     uint64      `json:"disk_total,omitempty"`      // 所有分区总量（字节）
	DiskFree      uint64      `json:"disk_free,omitempty"`       // 所有分区剩余（字节）
	DiskCount     int         `json:"disk_count,omitempty"`      // 磁盘分区数量
	DiskVols      []DiskVol   `json:"disk_vols,omitempty"`       // 各分区容量与使用率
	DiskReadRate  float64     `json:"disk_read_rate,omitempty"`  // 磁盘读取速率（B/s）
	DiskWriteRate float64     `json:"disk_write_rate,omitempty"` // 磁盘写入速率（B/s）
	CPUTemp       float64     `json:"cpu_temp,omitempty"`        // CPU 温度（°C，0=硬件不支持）
	GPUTemp       float64     `json:"gpu_temp,omitempty"`        // GPU 最高温度（°C，0=硬件不支持）
	BoardTemp     float64     `json:"board_temp,omitempty"`      // 主板/系统温度（°C，0=硬件不支持）
	DiskTemp      float64     `json:"disk_temp,omitempty"`       // 硬盘最高温度（°C，0=硬件不支持）
	UptimeSec     uint64      `json:"uptime_sec,omitempty"`      // 开机运行时长（秒）
	Procs         int         `json:"procs,omitempty"`           // 进程数（-1 或 0 表示不支持）
	Load          string      `json:"load,omitempty"`            // 负载 "1min / 5min / 15min"
	// 网络（所有物理网卡汇总，不含 loopback）
	NetRx      uint64    `json:"net_rx,omitempty"`       // 累计接收字节
	NetTx      uint64    `json:"net_tx,omitempty"`       // 累计发送字节
	NetRxRate  float64   `json:"net_rx_rate,omitempty"`  // 实时接收速率（B/s，汇总）
	NetTxRate  float64   `json:"net_tx_rate,omitempty"`  // 实时发送速率（B/s，汇总）
	NetIfRate  []DevRate `json:"net_if_rate,omitempty"`  // 按网卡的实时收发速率（B/s）
	DiskIORate []DevRate `json:"disk_io_rate,omitempty"` // 按硬盘的实时读写速率（B/s）
	// 硬件扩展指标（对标 Beszel 的系统监控项；均为尽力采集，读不到就不上报）
	CPUFreqMHz    float64      `json:"cpu_freq_mhz,omitempty"`     // CPU 当前平均频率（MHz）
	CPUMaxFreqMHz float64      `json:"cpu_max_freq_mhz,omitempty"` // CPU 最大频率（MHz）
	Fans          []FanSpeed   `json:"fans,omitempty"`             // 风扇转速（Linux hwmon）
	GPUModel      string       `json:"gpu_model,omitempty"`        // GPU 型号
	GPUUsage      float64      `json:"gpu_usage,omitempty"`        // GPU 使用率（%）
	GPUMemUsed    uint64       `json:"gpu_mem_used,omitempty"`     // 显存已用（字节）
	GPUMemTotal   uint64       `json:"gpu_mem_total,omitempty"`    // 显存总量（字节）
	GPUPower      float64      `json:"gpu_power,omitempty"`        // GPU 功耗（W）
	BatteryPct    int          `json:"battery_pct,omitempty"`      // 电池电量（%，-1=无电池；BatteryState 为空同样表示无电池）
	BatteryState  string       `json:"battery_state,omitempty"`    // 电池状态：charging / discharging / full / idle
	Virt          string       `json:"virt,omitempty"`             // 虚拟化类型：physical / kvm / vmware / hyperv / docker ...
	HWModel       string       `json:"hw_model,omitempty"`         // 整机型号（DMI / WMI，如 Dell PowerEdge R740）
	BootTime      int64        `json:"boot_time,omitempty"`        // 系统启动时间（unix 秒）
	DiskHealth    []DiskHealth `json:"disk_health,omitempty"`      // 磁盘 SMART 健康摘要
	// TCP 连接统计
	TCPEst    int `json:"tcp_est,omitempty"`    // ESTABLISHED
	TCPListen int `json:"tcp_listen,omitempty"` // LISTEN
	TCPTw     int `json:"tcp_tw,omitempty"`     // TIME_WAIT
	TCPCw     int `json:"tcp_cw,omitempty"`     // CLOSE_WAIT
}

// AgentSample 节点资源历史采样（主控按整分钟归并，随监控数据保留时长一起清理）。
// 速率字段单位统一为 B/s，前端再换算成 MB/s 展示。
// DevRate 单个设备的两项速率（B/s）：网络为 下行/上行，磁盘为 读取/写入。
type DevRate struct {
	Name string  `json:"n"`
	A    float64 `json:"a"`
	B    float64 `json:"b"`
}

// DiskVol 单个磁盘分区的容量与使用率（按分区展示使用量与 IO 的基础数据）。
type DiskVol struct {
	Name    string  `json:"n"` // 分区名：sda1 / nvme0n1p1 / C:
	Used    uint64  `json:"u"` // 已用字节
	Total   uint64  `json:"t"` // 总量字节
	Percent float64 `json:"p"` // 使用率 %
}

// FanSpeed 单个风扇通道的转速。
type FanSpeed struct {
	Name string `json:"n"` // 通道名：fan1 / cpu_fan（同名时带芯片前缀）
	RPM  int    `json:"r"` // 转速（RPM）
}

// MemModule 单根物理内存条（Linux dmidecode / Windows Win32_PhysicalMemory）。
// 读不到（无权限、虚拟机不暴露 SMBIOS 内存信息）时整组为空，前端自动隐藏。
type MemModule struct {
	Size  uint64 `json:"s,omitempty"`  // 单根容量（字节）
	Speed int    `json:"sp,omitempty"` // 运行频率（MHz/MT/s）
	Type  string `json:"t,omitempty"`  // 内存类型：DDR4 / DDR5 / LPDDR5 ...
	Slot  string `json:"n,omitempty"`  // 插槽标识：DIMM 0 / ChannelA-DIMM0
}

// DiskHealth 磁盘 SMART 健康摘要（仅上报读到的字段，其余留零值）。
// 数据来源：Linux smartctl，Windows PowerShell 存储可靠性计数器。
type DiskHealth struct {
	Name     string  `json:"n"`            // 设备名：sda / nvme0n1 / PhysicalDrive0
	Model    string  `json:"m,omitempty"`  // 型号
	Health   string  `json:"h,omitempty"`  // 健康判定：PASSED / FAILED / UNKNOWN
	Hours    int     `json:"hr,omitempty"` // 通电时间（小时）
	Temp     float64 `json:"t,omitempty"`  // 温度（°C）
	LifeLeft int     `json:"l,omitempty"`  // SSD/NVMe 剩余寿命（%，0=未知）
}

type AgentSample struct {
	AgentID   string    `json:"agent_id,omitempty"`
	TS        int64     `json:"ts"`           // unix 毫秒（整分钟）
	CPU       float64   `json:"cpu"`          // CPU 使用率 %
	Mem       float64   `json:"mem"`          // 内存使用率 %
	NetRx     float64   `json:"rx"`           // 下行速率 B/s
	NetTx     float64   `json:"tx"`           // 上行速率 B/s
	DiskRead  float64   `json:"dr"`           // 磁盘读取速率 B/s
	DiskWrite float64   `json:"dw"`           // 磁盘写入速率 B/s
	CPUTemp   float64   `json:"ct"`           // CPU 温度 °C（0=不支持）
	GPUTemp   float64   `json:"gt"`           // GPU 最高温度 °C（0=不支持）
	BoardTemp float64   `json:"bt"`           // 主板/系统温度 °C（0=不支持）
	DiskTemp  float64   `json:"dt"`           // 硬盘最高温度 °C（0=不支持）
	NetIfs    []DevRate `json:"ni,omitempty"` // 按网卡 [rx,tx] B/s
	Disks     []DevRate `json:"di,omitempty"` // 按分区 [read,write] B/s
	DiskUsage []DiskVol `json:"du,omitempty"` // 按分区使用率 %
}

// Agent 监控节点。
type Agent struct {
	ID         string `json:"id"`
	Name       string `json:"name"`                  // 展示名：优先 CustomName，其次 -name，最后主机名
	CustomName string `json:"custom_name,omitempty"` // 界面重命名的名称（优先级最高）
	Note       string `json:"note,omitempty"`        // 界面添加的备注描述（心跳不会覆盖）
	Group      string `json:"group,omitempty"`       // 界面设置的分组（心跳不会覆盖；空=未分组）
	Hostname   string `json:"hostname"`
	Addr       string `json:"addr"`                 // 主控看到的连接来源地址
	IP         string `json:"ip"`                   // 用于节点间互拨的地址（优先取 advertise_ip）
	PublicIP   string `json:"public_ip"`            // 主控观测到的公网出口地址（回程探测用）
	IP6        string `json:"ip6,omitempty"`        // 本机 IPv6 地址（有则用于 IPv6 互拨）
	PublicIP6  string `json:"public_ip6,omitempty"` // IPv6 公网出口（NAT66 后的出口，回程探测用）
	// 内网回程探测：nil=跟随全局开关，true/false=节点级覆盖
	ReversePublic *bool     `json:"reverse_public,omitempty"`
	Version       string    `json:"version"`
	OS            string    `json:"os"`
	Transport     string    `json:"transport,omitempty"` // 当前通信通道：ws（主）/ http（兜底）/ 空（旧版）
	FirstSeen     time.Time `json:"first_seen"`
	LastSeen      time.Time `json:"last_seen"`
	Online        bool      `json:"online"`
	HasMTR        bool      `json:"has_mtr"`           // 节点是否具备 mtr/pathping 能力
	SysInfo       *SysInfo  `json:"sysinfo,omitempty"` // 机器信息快照（最近一次心跳）

	// 时钟仲裁状态：主控由报文时间戳计算，节点校时回执覆盖。
	ClockOffsetMs   int64     `json:"clock_offset_ms,omitempty"` // 正值=节点慢
	TimeSyncLastAt  string    `json:"time_sync_last_at,omitempty"`
	TimeSyncLastOK  bool      `json:"time_sync_last_ok,omitempty"`
	TimeSyncLastMsg string    `json:"time_sync_last_msg,omitempty"`
	TimeSyncLastCmd time.Time `json:"-"` // 上次下发校时指令时间（内存态，防重复下发）
}

// Task 拨测任务（主控下发）。
type Task struct {
	ID               string    `json:"id"`
	Name             string    `json:"name"`
	Group            string    `json:"group,omitempty"`        // 界面设置的分组（空=未分组）
	Type             string    `json:"type"`                   // ping | tcp | http | dns
	Sources          []string  `json:"sources"`                // 执行拨测的节点 ID 列表
	Target           string    `json:"target"`                 // "node:<agentID>" 表示节点互拨，或任意主机/IP
	TargetAlias      string    `json:"target_alias,omitempty"` // 目标别名：仅大屏飞线终点节点名称显示，其它界面仍用 target
	IPVersion        string    `json:"ip_version,omitempty"`   // 地址族：空=自动 | ipv4 | ipv6（域名也强制走对应记录）
	Port             int       `json:"port"`                   // tcp/http 端口
	Path             string    `json:"path"`                   // http 路径
	IntervalSec      int       `json:"interval_sec"`
	FailThreshold    int       `json:"fail_threshold"`    // 连续失败 N 次触发告警
	SuccessThreshold int       `json:"success_threshold"` // 连续成功 N 次判定恢复
	Enabled          bool      `json:"enabled"`
	CreatedAt        time.Time `json:"created_at"`

	// 增强检测
	ExpectKeyword string `json:"expect_keyword,omitempty"` // http：响应须包含的关键字（可选）
	DNSServer     string `json:"dns_server,omitempty"`     // dns：指定 DNS 服务器（可选，如 223.5.5.5）
	SSLWarnDays   int    `json:"ssl_warn_days,omitempty"`  // https：证书剩余天数低于阈值告警（0=不检测）
	LatencyMs     int    `json:"latency_ms,omitempty"`     // 延迟阈值：平均时延超过 N ms 记异常（0=不检测）
	LossThreshold int    `json:"loss_threshold,omitempty"` // 丢包率阈值：丢包超过 N% 判定异常并抓取 MTR（0=用全局默认）

	// 引用节点已删除的异常标记（删除节点时写入，前端据此显示"节点异常"状态）。
	// 存的是被删节点的展示名快照，避免节点删除后无法再解析出名称。
	IssueNodeDeleted []string `json:"issue_node_deleted,omitempty"`
	// 被删节点的 ID 快照（与 IssueNodeDeleted 一一对应）。overview 据此在该节点对应的
	// 时延胶囊上标记「节点已删除」。独立于全局 d.Removed（会被重置 ID/Fresh 重接入清除），
	// 确保删除标记长期稳定；节点仍在 Sources 里占位。
	DeletedNodeIDs []string `json:"deleted_node_ids,omitempty"`

	// 任务告警推送渠道（可多选，值为 AlertChannel* 常量；空=所有已启用渠道）
	AlertChannels []string `json:"alert_channels,omitempty"`
}

// TaskAssignment 下发给具体节点的任务（含已解析目标地址）。
type TaskAssignment struct {
	Task
	ResolvedTarget string `json:"resolved_target"`
	PingCount      int    `json:"ping_count,omitempty"` // 下发的 Ping 快连包数（0=旧主控，Agent 回退默认 10）
}

// ProbeResult 单次拨测结果。
type ProbeResult struct {
	TaskID      string    `json:"task_id"`
	AgentID     string    `json:"agent_id"`
	Target      string    `json:"target"`
	OK          bool      `json:"ok"`
	LossPct     float64   `json:"loss_pct"`
	AvgMs       float64   `json:"avg_ms"`
	Detail      string    `json:"detail"`
	ConsecFails int       `json:"consec_fails"`            // Agent 侧连续失败计数
	ConsecOK    int       `json:"consec_ok"`               // Agent 侧连续成功计数
	SSLLeftDays int       `json:"ssl_left_days,omitempty"` // https：证书剩余天数
	Extra       string    `json:"extra,omitempty"`         // 附加信息（DNS 解析结果 / 证书信息等）
	ResolvedIP  string    `json:"resolved_ip,omitempty"`   // 本次探测该节点实际连接 / 解析到的目标 IP（CDN 下各节点不同），多个用逗号分隔
	PingCount   int       `json:"ping_count,omitempty"`    // 本次 ping 实际使用的快连包数（仅 ping 任务）
	TS          time.Time `json:"ts"`
}

// Command 主控下发给 Agent 的指令。
type Command struct {
	ID         string `json:"id"`
	Type       string `json:"type"` // run_mtr
	IncidentID string `json:"incident_id"`
	TaskID     string `json:"task_id"`
	Target     string `json:"target"`
	Direction  string `json:"direction"`            // forward(去程) | reverse(回程)
	IPVersion  string `json:"ip_version,omitempty"` // MTR 地址族：ipv4 / ipv6 / 空=自动
	NTPAddr    string `json:"ntp_addr,omitempty"`   // 节点校时：主控下发或按偏差自动补发的 NTP 地址
}

// MTRResult MTR 采集结果。
type MTRResult struct {
	IncidentID string    `json:"incident_id"`
	TaskID     string    `json:"task_id"`
	AgentID    string    `json:"agent_id"`
	Direction  string    `json:"direction"`
	From       string    `json:"from"`
	To         string    `json:"to"`
	OK         bool      `json:"ok"`
	Raw        string    `json:"raw"`
	TS         time.Time `json:"ts"`
}

// Incident 一次故障事件（含双向 MTR 采集进度）。
type Incident struct {
	ID            string     `json:"id"`
	TaskID        string     `json:"task_id"`
	AgentID       string     `json:"agent_id"`
	StartedAt     time.Time  `json:"started_at"`
	ResolvedAt    *time.Time `json:"resolved_at,omitempty"`
	Forward       *MTRResult `json:"forward,omitempty"`
	Reverse       *MTRResult `json:"reverse,omitempty"`
	ReverseTarget string     `json:"reverse_target,omitempty"` // 回程探测使用的目标地址（含公网回退说明）
	Alerted       bool       `json:"alerted"`
	MTRSent       bool       `json:"mtr_sent"`

	// 故障发生当时的名称/地址快照。节点更名或删除后，故障事件页仍显示当时的名称（不随更名变化）。
	// 历史事件这些字段为空，展示时回退到实时解析。
	AgentNameSnap  string `json:"agent_name_snap,omitempty"`
	TaskNameSnap   string `json:"task_name_snap,omitempty"`
	TargetNameSnap string `json:"target_name_snap,omitempty"`
	TargetIPSnap   string `json:"target_ip_snap,omitempty"`
	AgentIPSnap    string `json:"agent_ip_snap,omitempty"`
}

// Alert 告警记录。
type Alert struct {
	ID        string    `json:"id"`
	Time      time.Time `json:"time"`
	Type      string    `json:"type"` // fail | recover | info
	TaskName  string    `json:"task_name"`
	AgentName string    `json:"agent_name"`
	Message   string    `json:"message"`
	Detail    string    `json:"detail"`
	Delivered bool      `json:"delivered"` // 是否成功推送到 webhook
}

// PollReq Agent 定期上报/拉取请求（心跳 + 结果上报 + 拉取任务与指令）。
type PollReq struct {
	AgentID     string        `json:"agent_id"`
	PrevID      string        `json:"prev_id,omitempty"` // 节点刚重置 ID 时携带的旧 ID：主控据此把旧条目/任务引用/历史数据迁移到新 ID
	Token       string        `json:"token,omitempty"`   // 旧版 Agent 明文令牌，新版不再发送
	Name        string        `json:"name"`
	Hostname    string        `json:"hostname"`
	Version     string        `json:"version"`
	Transport   string        `json:"transport,omitempty"` // ws | http（空=旧版 Agent）
	OS          string        `json:"os"`
	AdvertiseIP string        `json:"advertise_ip"`
	LocalIP     string        `json:"local_ip"`              // 本机真实网卡 IP（实际发出流量接口的地址）
	PublicIP    string        `json:"public_ip"`             // Agent 自行探测的公网出口 IP
	LocalIPv6   string        `json:"local_ipv6,omitempty"`  // 本机 IPv6 地址（有则上报）
	PublicIPv6  string        `json:"public_ipv6,omitempty"` // IPv6 公网出口（NAT66 后才有意义）
	HasMTR      bool          `json:"has_mtr"`
	Fresh       bool          `json:"fresh,omitempty"`   // 本次是全新安装（本机没有历史 id 文件）
	SysInfo     *SysInfo      `json:"sysinfo,omitempty"` // 机器信息快照
	Results     []ProbeResult `json:"results"`
	MTRs        []MTRResult   `json:"mtrs"`

	// 报文时间戳与节点校时回执：ClientTS 为 Agent 逻辑时钟（已按主控校准），
	// 用于心跳凭证与结果时间轴对齐；SystemTS 为未经校准的真实系统时钟，
	// 专供判断节点真实系统时钟偏差（逻辑校准会把真实偏差掩盖成 0，导致校时指令永不触发）。
	// 旧版 Agent 不带 SystemTS 时回退到 ClientTS，保持兼容。
	ClientTS        int64            `json:"client_ts,omitempty"`
	SystemTS        int64            `json:"system_ts,omitempty"`
	TimeSyncReports []TimeSyncReport `json:"time_sync_reports,omitempty"`

	// 新版 Agent 的一次性 HMAC 凭证：令牌本身不上网，三个字段共同构成鉴权信息。
	Proof      string `json:"proof,omitempty"`
	ProofTS    int64  `json:"proof_ts,omitempty"`
	ProofNonce string `json:"proof_nonce,omitempty"`
}

// PollResp 主控响应。
type PollResp struct {
	Tasks    []TaskAssignment `json:"tasks"`
	Commands []Command        `json:"commands"`
	ServerTS int64            `json:"server_ts"` // 主控 Unix 毫秒，供节点校验/仲裁时钟
}

// TimeSyncReport 节点执行校时后的回执，随下一次心跳上报。
type TimeSyncReport struct {
	At       int64  `json:"at"` // Agent 本机 Unix 毫秒
	OK       bool   `json:"ok"`
	Msg      string `json:"msg,omitempty"`
	OffsetMs int64  `json:"offset_ms,omitempty"`
}

// Overview Web 界面总览数据。
type Overview struct {
	Agents     []Agent        `json:"agents"`
	Tasks      []TaskView     `json:"tasks"`
	Alerts     []Alert        `json:"alerts"`
	Setting    SettingsMasked `json:"settings"`
	Removed    int            `json:"removed"`     // 已卸载删除的节点记录数（用于提示清除）
	ServerTime int64          `json:"server_time"` // 主控当前时间(Unix毫秒)：前端时间基准，避免浏览器时钟不准导致心跳条/图表错位
}

// SettingsMasked 返回给前端的设置（令牌/密码不打到前端明文）。
type SettingsMasked struct {
	Token           string `json:"token"`          // 仅管理员会话可见，用于设置页回填
	TokenEnc        string `json:"token_enc"`      // 令牌密文，用于生成安装命令（不暴露明文）
	InstallTicket   string `json:"install_ticket"` // 短期安装/下载凭证
	WebhookURL      string `json:"webhook_url"`
	SystemName      string `json:"system_name"`
	SystemSubtitle  string `json:"system_subtitle"`  // 已废弃：副标题功能已移除，保留字段仅为兼容旧配置
	AdminUser       string `json:"admin_user"`       // 管理员用户名（来自 x-watch.yaml）
	DefaultPass     bool   `json:"default_pass"`     // 是否仍为初始密码（提示用户修改）
	ConfigPath      string `json:"config_path"`      // 配置文件路径（账号密码在此修改）
	AdminInConfig   bool   `json:"admin_in_config"`  // 账号密码由配置文件管理（界面只读）
	MasterVersion   string `json:"master_version"`   // 主控/Agent 当前版本号
	ReversePublic   bool   `json:"reverse_public"`   // 回程 MTR 对内网节点使用公网地址
	RetentionDays   int    `json:"retention_days"`   // 监测数据保留时长（天，1-180）
	LossThreshold   int    `json:"loss_threshold"`   // 全局丢包率阈值（%，默认100=全丢包才判故障，0=不判定）
	PingCount       int    `json:"ping_count"`       // 全局 Ping 快连包数（默认 10，1-100）
	DefaultInterval int    `json:"default_interval"` // 默认拨测间隔（秒，任务未指定时使用）
	DefaultLatency  int    `json:"default_latency"`  // 默认延迟告警阈值（ms）
	DefaultSSLDays  int    `json:"default_ssl_days"` // 默认 SSL 证书剩余告警天数
	DefaultFail     int    `json:"default_fail"`     // 默认连续失败次数
	DefaultOK       int    `json:"default_ok"`       // 默认连续成功次数

	// 系统时间同步（NTP）
	TimeSyncEnabled      bool   `json:"time_sync_enabled"`
	TimeSyncServer       string `json:"time_sync_server"`
	TimeSyncCustom       string `json:"time_sync_custom"`
	TimeSyncInterval     int    `json:"time_sync_interval"`
	TimeSyncTZ           string `json:"time_sync_tz"`
	AgentTimeSyncEnabled bool   `json:"agent_time_sync_enabled"` // 是否允许主控同步时联动下发节点校时
	TimeSyncLastAt       string `json:"time_sync_last_at"`       // 最近一次同步时间（界面展示）
	TimeSyncLastOK       bool   `json:"time_sync_last_ok"`       // 最近一次同步是否成功
	TimeSyncLastErr      string `json:"time_sync_last_err"`      // 最近一次同步错误（空=成功）
	TimeSyncOffsetMs     int64  `json:"time_sync_offset_ms"`     // 最近一次同步的时钟偏差（毫秒）

	// 告警渠道
	AlertWecom      bool   `json:"alert_wecom"`    // 企业微信机器人
	AlertDingtalk   bool   `json:"alert_dingtalk"` // 钉钉机器人
	AlertFeishu     bool   `json:"alert_feishu"`   // 飞书机器人
	AlertEmail      bool   `json:"alert_email"`    // 邮件
	WecomSecret     string `json:"wecom_secret"`   // 已掩码
	DingTalkURL     string `json:"dingtalk_url"`
	DingTalkSecret  string `json:"dingtalk_secret"` // 已掩码
	FeishuURL       string `json:"feishu_url"`
	FeishuSecret    string `json:"feishu_secret"` // 已掩码
	AlertCustom     bool   `json:"alert_custom"`
	CustomURL       string `json:"custom_url"`
	SMTPHost        string `json:"smtp_host"`
	SMTPPort        int    `json:"smtp_port"`
	SMTPUser        string `json:"smtp_user"`
	SMTPPass        string `json:"smtp_pass"` // 已掩码
	EmailFrom       string `json:"email_from"`
	EmailTo         string `json:"email_to"`
	EmailTLS        string `json:"email_tls"`         // implicit | starttls | 空=按端口自动
	EmailSkipVerify bool   `json:"email_skip_verify"` // 跳过 TLS 证书校验

	AlertTplIssue          string `json:"alert_tpl_issue"`           // 故障 / 异常类告警正文模板
	AlertTplRecover        string `json:"alert_tpl_recover"`         // 恢复类通知正文模板
	AlertSubjectTpl        string `json:"alert_subject_tpl"`         // 故障告警邮件标题模板
	AlertRecoverSubjectTpl string `json:"alert_recover_subject_tpl"` // 恢复通知邮件标题模板

	// 节点离线告警推送渠道（可多选，值为 AlertChannel* 常量；空=所有已启用渠道）
	OfflineAlertChannels []string `json:"offline_alert_channels,omitempty"`

	// Prometheus / VictoriaMetrics remote write 导出（token 已掩码）
	RemoteWriteEnabled  bool   `json:"remote_write_enabled"`
	RemoteWriteURL      string `json:"remote_write_url"`
	RemoteWriteToken    string `json:"remote_write_token"`
	RemoteWriteInterval int    `json:"remote_write_interval"`
	RemoteWriteState    struct {
		LastAtMS int64  `json:"last_at_ms"`
		LastOK   bool   `json:"last_ok"`
		LastErr  string `json:"last_err"`
		Sent     int64  `json:"sent"`
		Queue    int    `json:"queue"`
		Dropped  int64  `json:"dropped"`
	} `json:"remote_write_state"`
}

// ProbePoint 历史趋势点。
type ProbePoint struct {
	OK         bool    `json:"ok"`
	Ms         float64 `json:"ms"`
	Loss       float64 `json:"loss"`                  // 丢包率 %
	TS         int64   `json:"ts"`                    // unix 毫秒
	SSL        int     `json:"ssl,omitempty"`         // https：证书剩余天数
	Extra      string  `json:"extra,omitempty"`       // 附加信息（DNS 解析结果等）
	ResolvedIP string  `json:"resolved_ip,omitempty"` // 该次采样本节点实际探测到的目标 IP（按节点区分，CDN 场景尤其重要）
	PingCount  int     `json:"ping_count,omitempty"`  // 该次 ping 探测实际使用的快连包数（仅 ping 任务）
}

// TaskView 任务在界面上的视图（含每个源节点的最新状态）。
type TaskView struct {
	Task
	Resolved string                  `json:"resolved"` // 目标解析说明
	Probes   []ProbeStatus           `json:"probes"`   // 每个源节点状态
	History  map[string][]ProbePoint `json:"history"`  // key=agentID 最近拨测序列（用于图表）
}

// ProbeStatus 某节点对某任务的最新拨测状态。
type ProbeStatus struct {
	AgentID    string  `json:"agent_id"`
	Agent      string  `json:"agent"`
	OK         bool    `json:"ok"`
	LossPct    float64 `json:"loss_pct"`
	AvgMs      float64 `json:"avg_ms"`
	LastTS     string  `json:"last_ts"`
	HasData    bool    `json:"has_data"`
	Alerting   bool    `json:"alerting"`
	ResolvedIP string  `json:"resolved_ip,omitempty"` // 最近一次采样该节点实际探测到的目标 IP
	// 该执行节点已被删除：前端在对应时延胶囊上显示「节点已删除」异常标记。
	NodeDeleted bool `json:"node_deleted,omitempty"`
}
