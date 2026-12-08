//go:build windows

package common

// Windows 网卡枚举与虚拟识别：基于 iphlpapi GetIfTable2（MIB_IF_ROW2）。
//
// 为什么不用 GetIfTable（MIB_IFROW）：
//   - dwSpeed 是 32 位，10Gbps（vmxnet3 / Hyper-V vEthernet 等）会溢出为
//     0xFFFFFFFF，被误判成"速率未知=虚拟"，导致真实网卡被整张表过滤光；
//   - dwInOctets/dwOutOctets 32 位会回绕；
//   - 接口名是 \DEVICE\TCPIP_{GUID}，需要二次映射才能看到真实连接名。
//
// MIB_IF_ROW2 提供真实连接名（Alias）、驱动描述、64 位速率与 64 位字节计数，
// 一次调用即可完成展示命名、虚拟识别与流量统计。

import (
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	iphlpapiDLL     = windows.NewLazySystemDLL("iphlpapi.dll")
	procGetIfTable2 = iphlpapiDLL.NewProc("GetIfTable2")
	procFreeMib     = iphlpapiDLL.NewProc("FreeMibTable")
)

// gaaFlagIncludeAllInterfaces：GAA_FLAG_INCLUDE_ALL_INTERFACES，包含已断开/禁用的适配器。
const gaaFlagIncludeAllInterfaces = 0x00000100

// WinIfRow GetIfTable2 读取的单网卡信息（字段含义见 MIB_IF_ROW2）。
type WinIfRow struct {
	Index        uint32 // 接口索引（IPv4 IfIndex）
	Type         uint32 // IANA 接口类型（6=以太网，24=loopback，131=隧道）
	PhysAddrLen  uint32 // 物理地址长度（虚拟/WAN Miniport 为 0）
	Alias        string // 连接名，如 "Ethernet0"、"Trunk"、"vEthernet (WAN-Trunk)"
	Description  string // 驱动描述，如 "vmxnet3 以太网适配器"
	OperUp       bool   // OperStatus == IfOperStatusUp(1)
	MediaConnect bool   // 媒体已连接（网线/链路在位）
	FilterClone  bool   // WFP 过滤驱动克隆行（与底层物理网卡计数重复）
	TxSpeed      uint64 // 标称发送速率 bit/s
	RxSpeed      uint64 // 标称接收速率 bit/s
	InOctets     uint64 // 累计接收字节数
	OutOctets    uint64 // 累计发送字节数
}

// MIB_IF_ROW2 字段偏移（按 netioapi.h 官方字段顺序 + x64 自然对齐推导）：
//
//	InterfaceLuid(8) InterfaceIndex(4) InterfaceGuid(16) Alias(514) Description(514)
//	PhysicalAddressLength(4) PhysicalAddress(32) PermanentPhysicalAddress(32)
//	Mtu(4) Type(4) TunnelType(4) MediaType(4) PhysicalMediumType(4)
//	AccessType(4) DirectionType(4) InterfaceAndOperStatusFlags(4)
//	OperStatus(4) AdminStatus(4) MediaConnectState(4) NetworkGuid(16)
//	ConnectionType(4) → 8 对齐填充 → TransmitLinkSpeed(8) ReceiveLinkSpeed(8)
//	InOctets(8) ... OutOctets(8) ... OutQLen(8)，行大小 1360
const (
	if2OffAlias       = 28
	if2OffDesc        = 542
	if2OffPhysLen     = 1056 // PhysicalAddressLength
	if2OffType        = 1128 // Type (IFTYPE)
	if2OffFlags       = 1152 // InterfaceAndOperStatusFlags 位域：bit1=FilterInterface
	if2OffOper        = 1156 // OperStatus：1=IfOperStatusUp
	if2OffMedia       = 1164 // MediaConnectState：1=Connected，2=Disconnected
	if2OffTxSpeed     = 1192
	if2OffRxSpeed     = 1200
	if2OffInOctets    = 1208
	if2OffOutOctets   = 1280
	if2RowSize        = 1352 // 行距实测校准（Windows 10/11/Server 实测一致）
	flagFilterIf      = 1 << 1
	if2OperUp         = 1
	if2MediaConnected = 1
	ifTypeLoopback2   = 24
	ifTypeTunnel2     = 131
)

// WinIfRows 枚举全部接口（GetIfTable2），失败时返回 nil。
func WinIfRows() []WinIfRow {
	if err := procGetIfTable2.Find(); err != nil {
		return nil
	}
	var tbl uintptr
	if r, _, _ := procGetIfTable2.Call(uintptr(unsafe.Pointer(&tbl))); r != 0 || tbl == 0 {
		return nil
	}
	defer procFreeMib.Call(tbl)
	n := *(*uint32)(unsafe.Pointer(tbl))
	if n == 0 || uint64(8)+uint64(n)*if2RowSize > 1<<30 {
		return nil
	}
	base := tbl + 8 // MIB_IF_TABLE2：NumEntries(4) + 对齐(4) + Table[]
	rows := make([]WinIfRow, 0, n)
	for i := uint32(0); i < n; i++ {
		p := base + uintptr(i)*if2RowSize
		rows = append(rows, WinIfRow{
			Index:        *(*uint32)(unsafe.Pointer(p + 8)),
			Type:         *(*uint32)(unsafe.Pointer(p + if2OffType)),
			PhysAddrLen:  *(*uint32)(unsafe.Pointer(p + if2OffPhysLen)),
			Alias:        utf16At(p, if2OffAlias),
			Description:  utf16At(p, if2OffDesc),
			OperUp:       *(*uint32)(unsafe.Pointer(p + if2OffOper)) == if2OperUp,
			MediaConnect: *(*uint32)(unsafe.Pointer(p + if2OffMedia)) == if2MediaConnected,
			FilterClone:  *(*uint32)(unsafe.Pointer(p + if2OffFlags))&flagFilterIf != 0,
			TxSpeed:      *(*uint64)(unsafe.Pointer(p + if2OffTxSpeed)),
			RxSpeed:      *(*uint64)(unsafe.Pointer(p + if2OffRxSpeed)),
			InOctets:     *(*uint64)(unsafe.Pointer(p + if2OffInOctets)),
			OutOctets:    *(*uint64)(unsafe.Pointer(p + if2OffOutOctets)),
		})
	}
	return rows
}

// utf16At 读取行内偏移处 NUL 结尾的 UTF-16 字符串（最长 257 字符）。
func utf16At(p uintptr, off int) string {
	var w [257]uint16
	for i := 0; i < 257; i++ {
		v := *(*uint16)(unsafe.Pointer(p + uintptr(off) + uintptr(i)*2))
		if v == 0 {
			return strings.TrimSpace(windows.UTF16ToString(w[:i]))
		}
		w[i] = v
	}
	return strings.TrimSpace(windows.UTF16ToString(w[:]))
}

// WinAdapterInfo 通过 GetAdaptersAddresses 取到的适配器标识（保留给需要连接名映射的调用方）。
type WinAdapterInfo struct {
	FriendlyName string // 连接名，如 "Trunk"、"vEthernet (WAN-Trunk)"
	Description  string // 驱动描述，如 "QLogic BCM5716 Gigabit Ethernet"
}

// WinAdapterNames 返回 接口索引 → 适配器标识 映射；失败时返回空表。
func WinAdapterNames() map[uint32]WinAdapterInfo {
	m := map[uint32]WinAdapterInfo{}
	var size uint32
	_ = windows.GetAdaptersAddresses(windows.AF_UNSPEC, gaaFlagIncludeAllInterfaces, 0, nil, &size)
	if size == 0 {
		return m
	}
	buf := make([]byte, size)
	if err := windows.GetAdaptersAddresses(windows.AF_UNSPEC, gaaFlagIncludeAllInterfaces, 0,
		(*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])), &size); err != nil {
		return m
	}
	for aa := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])); aa != nil; aa = aa.Next {
		info := WinAdapterInfo{
			FriendlyName: utf16PtrToString(aa.FriendlyName),
			Description:  utf16PtrToString(aa.Description),
		}
		if aa.IfIndex != 0 {
			m[aa.IfIndex] = info
		}
	}
	return m
}

// IsVirtualAdapterName 按连接名与驱动描述判断是否虚拟适配器。
// 覆盖：Hyper-V vEthernet、WSL、Wi-Fi Direct、VMware/VirtualBox 虚拟网卡、
// TAP/TUN（OpenVPN 等）、VPN 拨号、回环等常见虚拟/隧道适配器。
func IsVirtualAdapterName(friendly, desc string) bool {
	s := strings.ToLower(friendly) + "\n" + strings.ToLower(desc)
	for _, k := range []string{
		"vethernet", "hyper-v", "virtual", "vmware", "virtualbox", "loopback",
		"km-test", "microsoft kernel debug",
	} {
		if strings.Contains(s, k) {
			return true
		}
	}
	// 短词按词边界匹配，避免误伤 "Trunk" 这类真实连接名。
	for _, w := range []string{"tap", "tun", "vpn", "wsl", "veth"} {
		if hasWordToken(s, w) {
			return true
		}
	}
	return false
}

// IsIfFilterClone 判断是否 WFP/QoS 等过滤驱动克隆行：这类行与底层物理网卡
// 共享同一份计数器（GetIfTable2 会为每个 LightWeight Filter / QoS 调度器
// 额外输出一行），不去重会让同一块网卡在图例里出现多次。
func IsIfFilterClone(r WinIfRow) bool {
	if r.FilterClone {
		return true
	}
	s := strings.ToLower(r.Alias) + "\n" + strings.ToLower(r.Description)
	return strings.Contains(s, "-wfp") ||
		strings.Contains(s, "lightweight filter") ||
		strings.Contains(s, "-qos packet scheduler")
}

// IsVirtualIfRow 综合判断一行接口是否虚拟适配器（应从网卡列表中剔除）：
//   - 回环 / 隧道类型
//   - 连接名或驱动描述命中虚拟关键字（Hyper-V vEthernet、WSL、TAP/TUN、VPN 等）
//   - WFP/QoS 过滤驱动克隆行（与物理网卡计数重复）
//   - 以太网类但无物理地址（WAN Miniport 等）
//
// 注意：不再用「速率未知(0xFFFFFFFF)」判据——MIB_IF_ROW2 的 64 位速率没有
// 溢出问题，而 10Gbps 网卡在旧 32 位 GetIfTable 里恰好溢出成该值，是误判根源。
func IsVirtualIfRow(r WinIfRow) bool {
	if r.Type == ifTypeLoopback2 || r.Type == ifTypeTunnel2 {
		return true
	}
	if IsVirtualAdapterName(r.Alias, r.Description) {
		return true
	}
	if IsIfFilterClone(r) {
		return true
	}
	if r.Type == 6 && r.PhysAddrLen == 0 {
		return true
	}
	return false
}

// hasWordToken 把文本按非字母数字切分成词，任一词以 w 开头即命中
// （如 "tap-windows"、"tun0"、"vpn" 命中；"trunk" 不命中）。
func hasWordToken(s, w string) bool {
	for _, tok := range strings.FieldsFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r >= 'A' && r <= 'Z')
	}) {
		if strings.HasPrefix(tok, w) {
			return true
		}
	}
	return false
}

// utf16PtrToString 读 NUL 结尾的 UTF-16 字符串指针。
func utf16PtrToString(p *uint16) string {
	return strings.TrimSpace(windows.UTF16PtrToString(p))
}
