//go:build windows

package agent

// Windows 平台机器信息采集：使用 golang.org/x/sys/windows 与 kernel32 调用，无外部命令。

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"x-watch/internal/common"
)

var (
	kernel32                 = windows.NewLazySystemDLL("kernel32.dll")
	procGlobalMemoryStatusEx = kernel32.NewProc("GlobalMemoryStatusEx")
	procGetTickCount64       = kernel32.NewProc("GetTickCount64")
	procGetSystemTimes       = kernel32.NewProc("GetSystemTimes")
	iphlpapi                 = windows.NewLazySystemDLL("iphlpapi.dll")
	procGetTcpTable          = iphlpapi.NewProc("GetTcpTable")
)

// memoryStatusEx 对应 MEMORYSTATUSEX。
type memoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

var (
	lastTimes CPUTimes // 上次 CPU 时间采样
	timesMu   sync.Mutex
)

// CPUTimes 系统级 CPU 时间快照。
type CPUTimes struct {
	Idle   uint64
	Kernel uint64 // kernel 含 idle，总时间取 kernel+user
	User   uint64
	valid  bool
}

// mibIfRow 对应 MIB_IFROW（iphlpapi GetIfTable）。
type mibIfRow struct {
	Name             [256]uint16
	Index            uint32
	Type             uint32
	Mtu              uint32
	Speed            uint32
	PhysAddrLen      uint32
	PhysAddr         [8]byte
	AdminStatus      uint32
	OperStatus       uint32
	LastChange       uint32
	InOctets         uint32
	InUcastPkts      uint32
	InNUcastPkts     uint32
	InDiscards       uint32
	InErrors         uint32
	InUnknownProtos  uint32
	OutOctets        uint32
	OutUcastPkts     uint32
	OutNUcastPkts    uint32
	OutDiscards      uint32
	OutErrors        uint32
	OutUnknownProtos uint32
}

// mibTcpRow 对应 MIB_TCPROW（C 结构 20 字节；Go 对齐后 24，解析时用 binary 读避免错位）。
type mibTcpRow struct {
	State      uint32
	Local      [4]byte
	LocalPort  uint32
	Remote     [4]byte
	RemotePort uint32
	OwnPid     uint32
}

var (
	lastNet     winNet // 上次网络流量采样（汇总）
	lastNetMu   sync.Mutex
	lastNetIf   map[string]devCounter // 按网卡的上次累计值
	lastDiskPer map[string]devCounter // 按硬盘的上次累计值
)

// 磁盘 IO 使用 PDH 性能计数器读取，避免依赖外部命令。
// 计数器名称在英文索引库（Perflib\009）中按英文名查索引，再按系统语言取本地化名称，
// 这样中文 / 英文 Windows 都能取到 _Total 的读写字节速率。
var (
	pdhDLL                      = windows.NewLazySystemDLL("pdh.dll")
	procPdhOpenQuery            = pdhDLL.NewProc("PdhOpenQueryW")
	procPdhAddCounter           = pdhDLL.NewProc("PdhAddCounterW")
	procPdhAddEnglish           = pdhDLL.NewProc("PdhAddEnglishCounterW")
	procPdhCollectQueryData     = pdhDLL.NewProc("PdhCollectQueryData")
	procPdhGetFormattedCounterV = pdhDLL.NewProc("PdhGetFormattedCounterValue")
	procPdhExpandCounterPath    = pdhDLL.NewProc("PdhExpandCounterPathW")
	procPdhCloseQuery           = pdhDLL.NewProc("PdhCloseQuery")
	diskPDHOnce                 sync.Once
	diskPDHMu                   sync.Mutex
	diskPDHState                struct {
		ok          bool
		query       uintptr
		read, write uintptr
	}
)

// 按硬盘统计：展开 PhysicalDisk(*) / LogicalDisk(*) 实例，逐盘读取读写速率。
type diskPerItem struct {
	name        string
	read, write uintptr
}

var (
	diskPerOnce  sync.Once
	diskPerMu    sync.Mutex
	diskPerState struct {
		ok         bool
		query      uintptr
		items      []diskPerItem
		obj        string    // 成功使用的计数器对象（LogicalDisk 或 PhysicalDisk）
		ctrR, ctrW string    // 已解析的读/写计数器本地化名称
		scannedAt  time.Time // 上次展开实例的时间
	}
)

// diskPerRescanEvery 定期重新展开 PDH 实例：VHD / 新分区等在 Agent 启动后才出现的
// 盘符不会出现在首次展开结果里，若只扫一次这些盘将永远没有 IO 曲线（容量明细是
// 每次现查的，会出现「使用率图有 D 盘、IO 图没有」的不一致）。
const diskPerRescanEvery = 2 * time.Minute

// winNet 网络速率采样快照。
type winNet struct {
	Rx, Tx uint64
	At     time.Time
	valid  bool
}

// isVirtualWinIf 判断 MIB_IFROW 是否虚拟适配器（应从网卡速率列表中剔除）。
// 判据（按优先级）：
//   - loopback / tunnel 类型：虚拟
//   - 以太网类型但无有效物理地址（PhysAddrLen==0）：WAN Miniport / 隧道虚拟网卡，虚拟
//   - 以太网类型但速率为 unknown(0xFFFFFFFF)：虚拟/隧道网卡
//
// readNetStats 汇总并逐网卡读取已启用物理网卡的累计收发字节。
// 通过 iphlpapi GetIfTable2（MIB_IF_ROW2）枚举：64 位计数器不回绕、64 位速率
// 不会像旧 32 位 GetIfTable 那样把 10Gbps 溢出成"速率未知"，且直接给出真实
// 连接名（Alias）与驱动描述，无需再用 TCPIP_{GUID} 截断短名。
// 剔除：回环/隧道、WAN Miniport、Hyper-V vEthernet、WSL、TAP/TUN、VPN、
// WFP/QoS 过滤驱动克隆行；仅保留 OperStatus=Up 且媒体已连接的网卡。
func readNetStats() (rx, tx uint64, per map[string][2]uint64) {
	per = map[string][2]uint64{}
	for _, r := range common.WinIfRows() {
		if !r.OperUp || !r.MediaConnect {
			continue
		}
		if common.IsVirtualIfRow(r) {
			continue
		}
		rx += r.InOctets
		tx += r.OutOctets
		name := r.Alias
		if name == "" {
			name = r.Description
		}
		if name != "" {
			per[name] = [2]uint64{r.InOctets, r.OutOctets}
		}
	}
	return rx, tx, per
}

// readTCPStates 通过 GetTcpTable 统计 IPv4 TCP 连接状态。
func readTCPStates() (est, listen, tw, cw int) {
	if err := procGetTcpTable.Find(); err != nil {
		return
	}
	var size uint32
	// 首次调用预期返回 122（ERROR_INSUFFICIENT_BUFFER）并给出所需缓冲区大小
	if r1, _, _ := procGetTcpTable.Call(0, uintptr(unsafe.Pointer(&size)), 0); r1 == 0 || size == 0 {
		return
	}
	buf := make([]byte, size)
	if r1, _, _ := procGetTcpTable.Call(
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&size)), 0); r1 != 0 {
		return
	}
	n := *(*uint32)(unsafe.Pointer(&buf[0]))
	for i := uint32(0); i < n && 4+uint32(i)*20+20 <= uint32(len(buf)); i++ {
		st := binary.LittleEndian.Uint32(buf[4+i*20 : 4+i*20+4])
		switch st {
		case 5:
			est++
		case 2:
			listen++
		case 11:
			tw++
		case 8:
			cw++
		}
	}
	return
}

func filetimeToUint64(ft windows.Filetime) uint64 {
	return uint64(ft.HighDateTime)<<32 | uint64(ft.LowDateTime)
}

// perfIndex 在英文性能计数器索引库（009）中按名称查索引。
func perfIndex(sub, name string) (string, bool) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE,
		`SOFTWARE\Microsoft\Windows NT\CurrentVersion\Perflib\`+sub, registry.QUERY_VALUE)
	if err != nil {
		return "", false
	}
	defer k.Close()
	vals, _, err := k.GetStringsValue("Counter")
	if err != nil {
		return "", false
	}
	for i := 0; i+1 < len(vals); i += 2 {
		if strings.EqualFold(vals[i+1], name) {
			return vals[i], true
		}
	}
	return "", false
}

// perfName 在指定语言的计数器库中按索引取名称（本地化名称）。
func perfName(sub, idx string) string {
	if idx == "" {
		return ""
	}
	k, err := registry.OpenKey(registry.LOCAL_MACHINE,
		`SOFTWARE\Microsoft\Windows NT\CurrentVersion\Perflib\`+sub, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer k.Close()
	vals, _, err := k.GetStringsValue("Counter")
	if err != nil {
		return ""
	}
	for i := 0; i+1 < len(vals); i += 2 {
		if vals[i] == idx {
			return vals[i+1]
		}
	}
	return ""
}

// localizedPerfSub 返回当前系统语言的 Perflib 子键（如 0804）；取不到时回退英文库。
func localizedPerfSub() string {
	for _, sub := range []string{"", "CurrentLanguage"} {
		path := `SOFTWARE\Microsoft\Windows NT\CurrentVersion\Perflib`
		if sub != "" {
			path += `\` + sub
		}
		if k, err := registry.OpenKey(registry.LOCAL_MACHINE, path, registry.QUERY_VALUE); err == nil {
			v, _, e := k.GetStringValue("CurrentLanguage")
			k.Close()
			if e == nil && v != "" {
				return v
			}
		}
	}
	return "009"
}

// initDiskPDH 惰性初始化磁盘 IO 性能计数器查询。
func initDiskPDH() {
	diskPDHOnce.Do(func() {
		if procPdhOpenQuery.Find() != nil || procPdhCollectQueryData.Find() != nil ||
			procPdhGetFormattedCounterV.Find() != nil {
			return
		}
		// 优先用 Vista+ 的英文计数器接口，避免中文系统名称本地化导致路径失效；
		// 老系统回退到 Perflib 索引解析本地化名称。
		useEnglish := procPdhAddEnglish.Find() == nil
		add := procPdhAddCounter
		if useEnglish {
			add = procPdhAddEnglish
		} else if add.Find() != nil {
			return
		}
		lang := localizedPerfSub()
		readIdx, okR := perfIndex("009", "Disk Read Bytes/sec")
		writeIdx, okW := perfIndex("009", "Disk Write Bytes/sec")
		for _, obj := range []string{"LogicalDisk", "PhysicalDisk"} {
			objName, ctrRead, ctrWrite := obj, "Disk Read Bytes/sec", "Disk Write Bytes/sec"
			if !useEnglish {
				objIdx, ok := perfIndex("009", obj)
				if !ok || !okR || !okW {
					continue
				}
				n1, n2, n3 := perfName(lang, objIdx), perfName(lang, readIdx), perfName(lang, writeIdx)
				if n1 != "" && n2 != "" && n3 != "" {
					objName, ctrRead, ctrWrite = n1, n2, n3
				}
			}
			pathR := fmt.Sprintf(`\%s(_Total)\%s`, objName, ctrRead)
			pathW := fmt.Sprintf(`\%s(_Total)\%s`, objName, ctrWrite)
			var q, hR, hW uintptr
			if r1, _, _ := procPdhOpenQuery.Call(0, 0, uintptr(unsafe.Pointer(&q))); r1 != 0 {
				return
			}
			pR, pW := windows.StringToUTF16Ptr(pathR), windows.StringToUTF16Ptr(pathW)
			r1, _, _ := add.Call(q, uintptr(unsafe.Pointer(pR)), 0, uintptr(unsafe.Pointer(&hR)))
			r2, _, _ := add.Call(q, uintptr(unsafe.Pointer(pW)), 0, uintptr(unsafe.Pointer(&hW)))
			if r1 != 0 || r2 != 0 {
				_, _, _ = procPdhCloseQuery.Call(q)
				continue
			}
			diskPDHState.query, diskPDHState.read, diskPDHState.write = q, hR, hW
			diskPDHState.ok = true
			return
		}
	})
}

// pdhCounterValue 读取 PDH_FMT_DOUBLE 格式的计数值。
func pdhCounterValue(h uintptr) float64 {
	var buf [32]byte // PDH_FMT_COUNTERVALUE：CStatus(4) + 对齐填充 + double(8)
	r, _, _ := procPdhGetFormattedCounterV.Call(h, 0x00000200, 0, uintptr(unsafe.Pointer(&buf[0])))
	if r != 0 || binary.LittleEndian.Uint32(buf[:4]) != 0 {
		return 0
	}
	v := math.Float64frombits(binary.LittleEndian.Uint64(buf[8:16]))
	if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

// readDiskRates 读取整盘读写速率（B/s）。
func readDiskRates() (read, write float64) {
	initDiskPDH()
	diskPDHMu.Lock()
	defer diskPDHMu.Unlock()
	if !diskPDHState.ok {
		return 0, 0
	}
	if r, _, _ := procPdhCollectQueryData.Call(diskPDHState.query); r != 0 {
		return 0, 0
	}
	return pdhCounterValue(diskPDHState.read), pdhCounterValue(diskPDHState.write)
}

// pdhExpandPaths 展开 PDH 通配符路径，返回实际计数器路径列表。
func pdhExpandPaths(wild string) []string {
	if procPdhExpandCounterPath.Find() != nil {
		return nil
	}
	p := windows.StringToUTF16Ptr(wild)
	var size uint32
	_, _, _ = procPdhExpandCounterPath.Call(uintptr(unsafe.Pointer(p)), 0, uintptr(unsafe.Pointer(&size)))
	if size == 0 {
		return nil
	}
	buf := make([]uint16, size/2+2)
	n := uint32(len(buf) * 2)
	if r, _, _ := procPdhExpandCounterPath.Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n))); r != 0 {
		return nil
	}
	var out []string
	start := 0
	for i := 0; i < len(buf); i++ {
		if buf[i] != 0 {
			continue
		}
		if i > start {
			out = append(out, windows.UTF16ToString(buf[start:i]))
		}
		if i+1 >= len(buf) || buf[i+1] == 0 {
			break
		}
		start = i + 1
	}
	return out
}

// pdhInstance 从计数器路径中提取括号内的实例名。
func pdhInstance(path string) string {
	i, j := strings.Index(path, "("), strings.LastIndex(path, ")")
	if i >= 0 && j > i {
		return path[i+1 : j]
	}
	return ""
}

// isDriveLetterInstance 判断 PDH 逻辑盘实例名是否为带盘符的卷（如 C:）。
// HarddiskVolume1、Global 等无盘符实例没有容量明细，不纳入按分区统计。
func isDriveLetterInstance(name string) bool {
	if len(name) != 2 || name[1] != ':' {
		return false
	}
	c := name[0]
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

// buildDiskPerItems 展开指定计数器对象的全部实例并逐个添加读/写计数器。
// 返回新建的查询句柄与实例列表；失败时返回的 ok 为 false，query 未创建。
func buildDiskPerItems(objName, ctrR, ctrW string) (uintptr, []diskPerItem, bool) {
	var q uintptr
	if r, _, _ := procPdhOpenQuery.Call(0, 0, uintptr(unsafe.Pointer(&q))); r != 0 {
		return 0, nil, false
	}
	add := procPdhAddCounter
	if procPdhAddEnglish.Find() == nil {
		add = procPdhAddEnglish
	}
	rPaths := pdhExpandPaths(fmt.Sprintf(`\%s(*)\%s`, objName, ctrR))
	wPaths := pdhExpandPaths(fmt.Sprintf(`\%s(*)\%s`, objName, ctrW))
	wmap := map[string]string{}
	for _, p := range wPaths {
		wmap[pdhInstance(p)] = p
	}
	items := []diskPerItem{}
	for _, rp := range rPaths {
		name := pdhInstance(rp)
		wp, ok := wmap[name]
		// _Total 是所有分区的汇总项，与单个分区并列会重复计数。
		if name == "" || !ok || strings.EqualFold(name, "_Total") {
			continue
		}
		// LogicalDisk 下除盘符（C:）外还有 HarddiskVolume1 这类无盘符卷，
		// 它们没有对应的容量明细，只会在图中留下恒为 0 的孤立曲线。
		if strings.EqualFold(objName, "LogicalDisk") && !isDriveLetterInstance(name) {
			continue
		}
		pr, pw := windows.StringToUTF16Ptr(rp), windows.StringToUTF16Ptr(wp)
		var hR, hW uintptr
		if r1, _, _ := add.Call(q, uintptr(unsafe.Pointer(pr)), 0, uintptr(unsafe.Pointer(&hR))); r1 != 0 {
			continue
		}
		if r2, _, _ := add.Call(q, uintptr(unsafe.Pointer(pw)), 0, uintptr(unsafe.Pointer(&hW))); r2 != 0 {
			continue
		}
		items = append(items, diskPerItem{name: name, read: hR, write: hW})
	}
	// 兜底：个别系统上通配符展开不返回全部固定盘符（典型现象是容量图有 D 盘、
	// IO 图只有 C 盘）。容量枚举走的是 GetDriveType 逐盘符探测，与 Perflib 无关，
	// 因此这里对每个固定盘符显式添加计数器，确保容量枚举到的盘都有 IO 序列。
	if strings.EqualFold(objName, "LogicalDisk") {
		items = appendFixedDriveItems(q, add, objName, ctrR, ctrW, items)
	}
	if len(items) == 0 {
		_, _, _ = procPdhCloseQuery.Call(q)
		return 0, nil, false
	}
	return q, items, true
}

// appendFixedDriveItems 对通配符展开结果中缺失的固定盘符逐个显式添加读/写计数器。
// 读或写任一添加成功即保留该项（缺失一侧速率恒为 0）。items 原有序目保持在前。
func appendFixedDriveItems(q uintptr, add *windows.LazyProc, objName, ctrR, ctrW string, items []diskPerItem) []diskPerItem {
	have := map[string]bool{}
	for _, it := range items {
		have[strings.ToLower(it.name)] = true
	}
	for c := 'A'; c <= 'Z'; c++ {
		name := string(rune(c)) + ":"
		if have[strings.ToLower(name)] {
			continue
		}
		root := []uint16{uint16(c), ':', '\\', 0}
		if windows.GetDriveType(&root[0]) != windows.DRIVE_FIXED {
			continue
		}
		var hR, hW uintptr
		pR := windows.StringToUTF16Ptr(fmt.Sprintf(`\%s(%s)\%s`, objName, name, ctrR))
		pW := windows.StringToUTF16Ptr(fmt.Sprintf(`\%s(%s)\%s`, objName, name, ctrW))
		r1, _, _ := add.Call(q, uintptr(unsafe.Pointer(pR)), 0, uintptr(unsafe.Pointer(&hR)))
		r2, _, _ := add.Call(q, uintptr(unsafe.Pointer(pW)), 0, uintptr(unsafe.Pointer(&hW)))
		if r1 != 0 && r2 != 0 {
			continue // 该盘符在 Perflib 中确实不存在，留待下次重扫
		}
		items = append(items, diskPerItem{name: name, read: hR, write: hW})
	}
	return items
}

// resolvePerfNames 把英文对象/计数器名解析成本地化名称（老系统走 Perflib 索引）。
func resolvePerfNames(obj string) (objName, ctrR, ctrW string, ok bool) {
	lang := localizedPerfSub()
	readIdx, _ := perfIndex("009", "Disk Read Bytes/sec")
	writeIdx, _ := perfIndex("009", "Disk Write Bytes/sec")
	objName, ctrR, ctrW = obj, "Disk Read Bytes/sec", "Disk Write Bytes/sec"
	if procPdhAddEnglish.Find() == nil {
		return objName, ctrR, ctrW, true
	}
	if readIdx == "" || writeIdx == "" {
		return "", "", "", false
	}
	if objIdx, okO := perfIndex("009", obj); okO {
		n1, n2, n3 := perfName(lang, objIdx), perfName(lang, readIdx), perfName(lang, writeIdx)
		if n1 != "" && n2 != "" && n3 != "" {
			objName, ctrR, ctrW = n1, n2, n3
		}
	}
	return objName, ctrR, ctrW, true
}

// initDiskPerPDH 惰性初始化逐盘计数器；PhysicalDisk 不可用时回退 LogicalDisk。
// 实例集合由 rescanDiskPerLocked 定期刷新，见 diskPerRescanEvery。
func initDiskPerPDH() {
	diskPerOnce.Do(func() {
		if procPdhOpenQuery.Find() != nil || procPdhAddCounter.Find() != nil || procPdhCollectQueryData.Find() != nil {
			return
		}
		// 优先按逻辑盘（分区 C:/D:...）统计，与前端磁盘容量、分区数量同名对应；
		// 逻辑盘计数器不可用时才回退整盘 PhysicalDisk。
		for _, obj := range []string{"LogicalDisk", "PhysicalDisk"} {
			objName, ctrR, ctrW, ok := resolvePerfNames(obj)
			if !ok {
				continue
			}
			q, items, ok := buildDiskPerItems(objName, ctrR, ctrW)
			if !ok {
				continue
			}
			diskPerState.query, diskPerState.items, diskPerState.ok = q, items, true
			diskPerState.obj, diskPerState.ctrR, diskPerState.ctrW = objName, ctrR, ctrW
			diskPerState.scannedAt = time.Now()
			return
		}
	})
}

// rescanDiskPerLocked 重新展开实例集合；实例有增减（如新挂载的盘符）时重建计数器。
// 重建失败或集合未变化时保留原状态。需持有 diskPerMu。
func rescanDiskPerLocked() {
	if diskPerState.obj == "" || time.Since(diskPerState.scannedAt) < diskPerRescanEvery {
		return
	}
	diskPerState.scannedAt = time.Now()
	q, items, ok := buildDiskPerItems(diskPerState.obj, diskPerState.ctrR, diskPerState.ctrW)
	if !ok || sameNameSet(items, diskPerState.items) {
		if ok {
			_, _, _ = procPdhCloseQuery.Call(q)
		}
		return
	}
	if diskPerState.query != 0 {
		_, _, _ = procPdhCloseQuery.Call(diskPerState.query)
	}
	diskPerState.query, diskPerState.items = q, items
}

// diskVolumes 汇总所有固定磁盘分区（C: / D: ...）的容量与使用率明细。
// 与 PDH 的 LogicalDisk 实例名保持一致，前端使用量图与 IO 图能按同一分区名对应。
func diskVolumes() (total, free uint64, vols []common.DiskVol) {
	add := func(name string, p *uint16) {
		var freeAvail, tot, totalFree uint64
		if err := windows.GetDiskFreeSpaceEx(p, &freeAvail, &tot, &totalFree); err != nil || tot == 0 {
			return
		}
		used := tot - freeAvail
		pct := float64(used) / float64(tot) * 100
		total += tot
		free += freeAvail
		vols = append(vols, common.DiskVol{Name: name, Used: used, Total: tot, Percent: pct})
	}
	for c := 'A'; c <= 'Z'; c++ {
		root := []uint16{uint16(c), ':', '\\', 0}
		if windows.GetDriveType(&root[0]) != windows.DRIVE_FIXED {
			continue
		}
		name := string(rune(c)) + ":"
		if p, err := windows.UTF16PtrFromString(name + "\\"); err == nil {
			add(name, p)
		}
	}
	if len(vols) == 0 {
		// 盘符枚举失败时回退到 Agent 所在卷，至少保证有容量数据。
		if exe, err := os.Executable(); err == nil {
			vol := filepathVolumeName(exe)
			if p, err := windows.UTF16PtrFromString(vol); err == nil {
				add(vol, p)
			}
		}
	}
	return total, free, vols
}

// sameNameSet 比较两组逐盘实例的名字集合是否一致（顺序无关）。
func sameNameSet(a, b []diskPerItem) bool {
	if len(a) != len(b) {
		return false
	}
	m := map[string]int{}
	for _, it := range a {
		m[it.name]++
	}
	for _, it := range b {
		m[it.name]--
		if m[it.name] < 0 {
			return false
		}
	}
	return true
}

// readDiskRatesPer 读取每个硬盘的读写速率（B/s）。
func readDiskRatesPer() []common.DevRate {
	initDiskPerPDH()
	diskPerMu.Lock()
	defer diskPerMu.Unlock()
	if !diskPerState.ok {
		return nil
	}
	rescanDiskPerLocked()
	if r, _, _ := procPdhCollectQueryData.Call(diskPerState.query); r != 0 {
		return nil
	}
	out := make([]common.DevRate, 0, len(diskPerState.items))
	for _, it := range diskPerState.items {
		out = append(out, common.DevRate{Name: it.name, A: pdhCounterValue(it.read), B: pdhCounterValue(it.write)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// 硬件温度：多数据源兜底聚合。很多主板 / 虚拟机不暴露 ACPI 热区（MSAcpi_ThermalZoneTemperature
// 常返回「不支持」），单一链路断了温度就永远为 0，因此快查询按优先级聚合多个来源：
//
//	CPU/主板：LibreHardwareMonitor / OpenHardwareMonitor WMI → ACPI 热区 →
//	          性能计数器热区（Win32_PerfFormattedData_Counters_ThermalZoneInformation）→
//	          Win32_TemperatureProbe，各来源取最大有效值；
//	GPU：    上述 WMI 传感器 + nvidia-smi（PATH 及常见绝对路径）；
//	硬盘：   上述 WMI 传感器 + 慢查询的 StorageReliabilityCounter。
//
// WMI / StorageReliabilityCounter 查询较慢（后者可达 9 秒以上），心跳每 5 秒一次，改为后台缓存：
// 成功 30 秒刷新一次；失败 15 秒后重试（原先失败立即重试会让每次心跳都拉起 PowerShell）。
var (
	tempMu         sync.Mutex
	tempAt         time.Time
	tempCPU        float64
	tempGPU        float64
	tempBoard      float64
	tempDisk       float64
	tempRefreshing bool
)

const (
	tempRefreshEvery = 30 * time.Second // 成功后缓存有效期
	tempFailRetryIn  = 15 * time.Second // 失败后的重试间隔
)

// findPowerShell 优先用绝对路径定位 powershell.exe，兼容 PATH 缺失的服务环境。
func findPowerShell() string {
	for _, p := range []string{
		`C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`,
		`C:\Windows\Sysnative\WindowsPowerShell\v1.0\powershell.exe`, // 32 位进程访问 64 位目录
	} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	if p, err := exec.LookPath("powershell.exe"); err == nil {
		return p
	}
	return "powershell.exe"
}

// readWindowsTemps 读取缓存的 CPU / GPU / 主板 / 硬盘温度（摄氏度，0=不支持），到期时异步刷新。
func readWindowsTemps() (float64, float64, float64, float64) {
	tempMu.Lock()
	stale := time.Since(tempAt) >= tempRefreshEvery
	if stale && !tempRefreshing {
		tempRefreshing = true
		tempAt = time.Now()
		go refreshWindowsTemps()
	}
	c, g, b, d := tempCPU, tempGPU, tempBoard, tempDisk
	tempMu.Unlock()
	return c, g, b, d
}

// runPSTemps 执行温度查询脚本，返回逐行输出；失败/超时时返回 ok=false。
// 脚本前置 UTF-8 输出编码设置：Windows PowerShell 5.1 默认按控制台代码页（中文系统为
// GBK）写出重定向的 stdout，Go 这边按 UTF-8 解码会出现乱码（-temps 诊断里最明显）。
func runPSTemps(script string, timeout time.Duration) (lines []string, ok bool) {
	const enc = `try{[Console]::OutputEncoding=New-Object System.Text.UTF8Encoding $false}catch{};`
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, findPowerShell(), "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", enc+script).Output()
	if err != nil {
		return nil, false
	}
	s := strings.TrimPrefix(strings.ReplaceAll(string(out), "\r\n", "\n"), "\ufeff")
	return strings.Split(s, "\n"), true
}

func psTempNum(s string) float64 {
	v, e := strconv.ParseFloat(strings.TrimSpace(strings.TrimPrefix(s, "\ufeff")), 64)
	if e != nil || v <= 0 || v >= 150 {
		return 0
	}
	return v
}

func refreshWindowsTemps() {
	defer func() {
		tempMu.Lock()
		tempRefreshing = false
		tempMu.Unlock()
	}()

	var (
		wg     sync.WaitGroup
		native nativeTemps
		lhm    lhmTemps
	)
	wg.Add(2)

	// 通道 1：原生 WMI（进程内 COM，不启动 PowerShell）——ACPI 热区 / 性能计数器热区 /
	// Win32_TemperatureProbe / LHM-OHM 的 Sensor 类。多数机器 100~300ms 出结果。
	go func() { defer wg.Done(); native = readNativeWMITemps() }()

	// 通道 2：LHM Web 服务。新版 LibreHardwareMonitor（0.9+）已移除 WMI 提供程序，
	// 只保留 HTTP 接口（默认 127.0.0.1:8085/data.json），与 WMI 通道并行取数。
	go func() { defer wg.Done(); lhm = readLHMHTTPTemps() }()

	// 通道 3：原生硬盘温度（IOCTL_STORAGE_QUERY_PROPERTY），覆盖 NVMe / SATA，
	// 不需要 PowerShell、不解析厂商 SMART 结构。给 5 秒上限，防个别故障盘把刷新卡死。
	ioDisk := nativeDiskTempWithin(5 * time.Second)

	// 原生 IOCTL 没拿到硬盘温度时，并行跑一次慢查询兜底（不超过 30 秒），
	// 避免串行等待拖长刷新周期。
	var slowDisk chan float64
	if ioDisk == 0 {
		slowDisk = make(chan float64, 1)
		go func() {
			d, _ := runPSSlowDiskTemp()
			slowDisk <- d
		}()
	}

	wg.Wait()

	c, g, b := native.CPU, native.GPU, native.Board
	disk := native.Disk
	fastOK := true

	// 原生 WMI 一条读数都没有（WMI 仓库损坏 / 服务被禁用 / 精简系统）时，才退回
	// PowerShell 快查询。正常机器上不再拉起 PowerShell 进程。
	if native.empty() {
		pc, pg, pb, pd, ok := runPSFastTemps()
		fastOK = ok
		c, g, b, disk = pc, pg, pb, pd
	}

	// 硬盘温度：原生 IOCTL 优先（直接问存储栈，NVMe/SATA 都支持）。
	if ioDisk > disk {
		disk = ioDisk
	}
	if slowDisk != nil && disk == 0 {
		if d := <-slowDisk; d > 0 {
			disk = d
		}
	}

	// 说明：不内嵌内核驱动（避免被杀软/EDR 拦截），也绝不访问 Ring0。
	// CPU 核心温度（MSR）无驱动读不到，只能来自用户自行运行的 LibreHardwareMonitor /
	// OpenHardwareMonitor；无驱动链路最多能拿到 ACPI 热区 / 性能计数器 / 传感器软件
	// 暴露的值。全部拿不到时界面显示 “—”。
	if c == 0 {
		c = lhm.CPU
	}
	if g == 0 {
		g = lhm.GPU
	}
	if b == 0 {
		b = lhm.Board
	}
	if disk == 0 {
		disk = lhm.Disk
	}

	tempMu.Lock()
	tempCPU, tempGPU, tempBoard, tempDisk = c, g, b, disk
	if !fastOK {
		// 原生与 PowerShell 都失败：15 秒后重试，避免每 5 秒心跳都重跑一轮。
		tempAt = time.Now().Add(tempFailRetryIn - tempRefreshEvery)
	}
	tempMu.Unlock()
}

// runPSFastTemps 是原生 WMI 不可用时的兜底：一次 PowerShell 快查询取四类温度。
// 依次输出 4 行（CPU / GPU / 主板 / 硬盘-WMI），单位摄氏度，0 表示没有读数。
//
// 传感器分类按「标识路径包含关键字」判断，不能用 '/cpu' 这种带斜杠的字面量：
// LHM/OHM 的 Identifier/Parent 形如 /intelcpu/0/temperature/0、/amdcpu/0/...、
// /nvidiagpu/0/...、/hdd/0/...，'/cpu' 永远匹配不上 /intelcpu，会把 CPU 温度误判成主板。
func runPSFastTemps() (cpu, gpu, board, disk float64, ok bool) {
	const fastScript = `$ErrorActionPreference='SilentlyContinue';
function Mx($a){ $a=@($a | Where-Object { $_ -gt 0 -and $_ -lt 150 }); if ($a.Count) { [math]::Round(($a | Measure-Object -Maximum).Maximum,1) } else { 0 } }
$lc=0.0;$lg=0.0;$lb=0.0;$ld=0.0;
foreach($ns in @('root/LibreHardwareMonitor','root/OpenHardwareMonitor')){
  foreach($x in @(Get-CimInstance -Namespace $ns -ClassName Sensor)){
    if([string]$x.SensorType -ne 'Temperature'){ continue }
    $v=0.0; try { $v=[double]$x.Value } catch { continue }
    if($v -le 0 -or $v -ge 150){ continue }
    $p=(([string]$x.Parent)+' '+([string]$x.Identifier)+' '+([string]$x.Name)).ToLower();
    if($p -match 'cpu'){ if($v -gt $lc){ $lc=$v } }
    elseif($p -match 'gpu|nvidia|radeon|graphics'){ if($v -gt $lg){ $lg=$v } }
    elseif($p -match 'hdd|ssd|disk|nvme|storage'){ if($v -gt $ld){ $ld=$v } }
    elseif($v -gt $lb){ $lb=$v } } }
$ac=0.0;$ab=0.0;
$z=@(Get-CimInstance -Namespace root/wmi -ClassName MSAcpi_ThermalZoneTemperature | ForEach-Object { [pscustomobject]@{ N=[string]$_.InstanceName; T=$_.CurrentTemperature/10.0-273.15 } } | Where-Object { $_.T -gt 0 -and $_.T -lt 150 });
if($z.Count){ $ac=Mx ($z | ForEach-Object { $_.T }); $ab=Mx ($z | Where-Object { $_.N -match 'THRM|MB|BOARD|SYS|CHIP' } | ForEach-Object { $_.T }); if($ab -eq 0){ $ab=$ac } }
$pc=Mx (Get-CimInstance -ClassName Win32_PerfFormattedData_Counters_ThermalZoneInformation | ForEach-Object { $_.HighPrecisionTemperature/10.0-273.15 });
$tp=Mx (Get-CimInstance -ClassName Win32_TemperatureProbe | ForEach-Object { $_.CurrentTemperature/10.0-273.15 });
$nv=Get-Command nvidia-smi -ErrorAction SilentlyContinue;
if(-not $nv){ foreach($np in @('C:\Program Files\NVIDIA Corporation\NVSMI\nvidia-smi.exe','C:\Windows\System32\nvidia-smi.exe')){ if(Test-Path $np){ $nv=$np; break } } }
$g=@();
if($nv){ $g=@(& $nv --query-gpu=temperature.gpu --format=csv,noheader,nounits | ForEach-Object { [double](($_ -split ',')[0].Trim()) }) }
Mx @($lc,$ac,$pc,$tp); Mx ($g+@($lg)); Mx @($lb,$ab); Mx @($ld)`
	lines, ok := runPSTemps(fastScript, 10*time.Second)
	if !ok {
		return 0, 0, 0, 0, false
	}
	get := func(i int) float64 {
		if i < len(lines) {
			return psTempNum(lines[i])
		}
		return 0
	}
	return get(0), get(1), get(2), get(3), true
}

// runPSSlowDiskTemp 硬盘温度兜底：StorageReliabilityCounter → SMART 194/190。
// 慢（单项可达 9 秒以上），只在原生 IOCTL 与 WMI 传感器都没拿到硬盘温度时调用。
func runPSSlowDiskTemp() (float64, bool) {
	const diskScript = `$ErrorActionPreference='SilentlyContinue';
$d = Get-PhysicalDisk | ForEach-Object { Get-StorageReliabilityCounter -PhysicalDisk $_ } | ForEach-Object { $_.Temperature } | Where-Object { $_ -gt 0 -and $_ -lt 150 };
if ($d) { [math]::Round(($d | Measure-Object -Maximum).Maximum,1) } else {
  $s = Get-CimInstance -Namespace root/wmi -ClassName MSStorageDriver_FaultPredictData | ForEach-Object { $_.VendorSpecific };
  $m = @();
  foreach ($v in $s) { if ($v -and $v.Length -gt 362) {
    for ($i = 2; $i + 12 -le 362; $i += 12) {
      $id = $v[$i];
      if ($id -eq 194 -or $id -eq 190) {
        $raw = [int]$v[$i+6] + [int]$v[$i+7]*256 + [int]$v[$i+8]*65536;
        $t = $raw % 256;
        if ($t -gt 0 -and $t -lt 150) { $m += $t }
      }
    }
  } };
  if ($m) { [math]::Round(($m | Measure-Object -Maximum).Maximum,1) } else { 0 }
}`
	lines, ok := runPSTemps(diskScript, 30*time.Second)
	if !ok || len(lines) == 0 {
		return 0, false
	}
	return psTempNum(lines[0]), true
}

// readWindowsOSVersion 从注册表读取具体的 Windows 产品名与版本明细。
// 返回 (产品名, 版本详情)。读取失败时退回通用名 "Windows"，详情为空。
func readWindowsOSVersion() (string, string) {
	const keyPath = `SOFTWARE\Microsoft\Windows NT\CurrentVersion`
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, keyPath, registry.QUERY_VALUE)
	if err != nil {
		return "Windows", ""
	}
	defer k.Close()
	get := func(name string) string {
		v, _, e := k.GetStringValue(name)
		if e != nil {
			return ""
		}
		return strings.TrimSpace(v)
	}
	product := get("ProductName")
	edition := get("EditionID")
	instType := get("InstallationType")
	display := get("DisplayVersion")
	release := get("ReleaseId")
	build := get("CurrentBuild")
	if build == "" { // 个别精简/服务器系统只写 CurrentBuildNumber
		build = get("CurrentBuildNumber")
	}
	buildFull := build
	// UBR 是 REG_DWORD（累计更新修订号），拼上它才是完整的 OS Build。
	if u, _, e := k.GetIntegerValue("UBR"); e == nil && build != "" {
		buildFull = build + "." + strconv.FormatUint(u, 10)
	}
	// 关键修正：Windows 11 的注册表 ProductName 至今仍写着 "Windows 10 Pro/Home/..."，
	// 微软为兼容性一直没有改。若只看 ProductName，所有 Win11 机器都会被识别成 Win10。
	product = correctWindowsProduct(product, build, instType)
	if product == "" {
		product = windowsNameFromBuild(build, instType)
	}

	ver := display
	if ver == "" {
		ver = release
	}
	var parts []string
	if ver != "" {
		parts = append(parts, "版本 "+ver)
	}
	if buildFull != "" {
		parts = append(parts, "Build "+buildFull)
	}
	if cn := windowsEditionCN(edition); cn != "" {
		parts = append(parts, cn)
	}
	if strings.EqualFold(instType, "Server Core") {
		parts = append(parts, "Server Core")
	}
	bits := "32 位"
	if runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64" {
		bits = "64 位"
	}
	parts = append(parts, bits)
	return product, strings.Join(parts, " · ")
}

// correctWindowsProduct 按内核 Build 号纠正 ProductName 的 Win10/Win11 误标。
//
// 背景：Windows 11 的注册表
//
//	HKLM\SOFTWARE\Microsoft\Windows NT\CurrentVersion\ProductName
//	至今仍是 "Windows 10 Pro" / "Windows 10 Home" —— 微软为兼容老程序没有改。
//	因此必须用 Build 号（Win11 从 22000 起）判定，否则整机被识别成 Win10。
//	Server 版（ProductName 含 Server，或 InstallationType=Server*）不参与替换。
func correctWindowsProduct(product, build, instType string) string {
	b, err := strconv.Atoi(strings.TrimSpace(build))
	if err != nil || b < 22000 {
		return product
	}
	if !strings.Contains(product, "Windows 10") {
		return product
	}
	if strings.Contains(product, "Server") || strings.HasPrefix(strings.ToLower(strings.TrimSpace(instType)), "server") {
		return product
	}
	return strings.Replace(product, "Windows 10", "Windows 11", 1)
}

// windowsEditionCN 把注册表 EditionID 转成易读中文；未知值原样返回。
func windowsEditionCN(edition string) string {
	switch strings.ToLower(strings.TrimSpace(edition)) {
	case "serverstandard":
		return "标准版"
	case "serverdatacenter":
		return "数据中心版"
	case "serverenterprise":
		return "企业版"
	case "serverstandardcore", "serverdatacentercore", "servercore":
		return "核心版"
	case "professional", "professionaln":
		return "专业版"
	case "professionalworkstation", "professionalworkstationn":
		return "专业工作站版"
	case "enterprise", "enterprisen":
		return "企业版"
	case "enterprises", "enterprisesn":
		return "企业版 LTSC"
	case "iotenterprise":
		return "IoT 企业版"
	case "iotenterprises":
		return "IoT 企业版 LTSC"
	case "home", "core", "coren":
		return "家庭版"
	case "corecountryspecific":
		return "家庭中文版"
	case "coresinglelanguage":
		return "家庭单语言版"
	case "cloud", "cloudn", "cloudedition", "cloudeditionn":
		return "家庭版 S 模式"
	case "education", "educationn":
		return "教育版"
	case "professionaleducation":
		return "专业教育版"
	}
	return strings.TrimSpace(edition)
}

// windowsNameFromBuild 注册表 ProductName 缺失时按 Build 号推断系统名称。
func windowsNameFromBuild(build, instType string) string {
	b, _ := strconv.Atoi(build)
	server := strings.HasPrefix(strings.ToLower(instType), "server")
	type pair struct{ s, c string }
	var p pair
	switch {
	case b >= 26200:
		p = pair{"Windows Server 2025", "Windows 11 25H2"}
	case b >= 26100:
		p = pair{"Windows Server 2025", "Windows 11 24H2"}
	case b >= 25398:
		p = pair{"Windows Server 2025", "Windows 11 24H2"}
	case b >= 22631:
		p = pair{"Windows Server 2022", "Windows 11 23H2"}
	case b >= 22621:
		p = pair{"Windows Server 2022", "Windows 11 22H2"}
	case b >= 22000:
		p = pair{"Windows Server 2022", "Windows 11 21H2"}
	case b >= 20348:
		p = pair{"Windows Server 2022", "Windows 10 21H2"}
	case b >= 19045:
		p = pair{"Windows Server 2019", "Windows 10 22H2"}
	case b >= 17763:
		p = pair{"Windows Server 2019", "Windows 10 1809"}
	case b >= 14393:
		p = pair{"Windows Server 2016", "Windows 10 1607"}
	case b >= 10240:
		p = pair{"Windows Server 2016", "Windows 10 1507"}
	case b >= 9600:
		p = pair{"Windows Server 2012 R2", "Windows 8.1"}
	case b >= 9200:
		p = pair{"Windows Server 2012", "Windows 8"}
	case b >= 7601:
		p = pair{"Windows Server 2008 R2", "Windows 7 SP1"}
	default:
		return "Windows"
	}
	if server {
		return p.s
	}
	return p.c
}

// readWindowsCPUModel 读取 CPU 的完整型号名（注册表 ProcessorNameString），
// 失败时退回 PROCESSOR_IDENTIFIER 环境变量（旧实现只取该变量，显示的是 "Intel64 Family 6 Model..."）。
func readWindowsCPUModel() string {
	const keyPath = `HARDWARE\DESCRIPTION\System\CentralProcessor\0`
	if k, err := registry.OpenKey(registry.LOCAL_MACHINE, keyPath, registry.QUERY_VALUE); err == nil {
		defer k.Close()
		if v, _, e := k.GetStringValue("ProcessorNameString"); e == nil && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return strings.TrimSpace(os.Getenv("PROCESSOR_IDENTIFIER"))
}

// collectSysInfo 采集机器信息快照。
func collectSysInfo() *common.SysInfo {
	si := &common.SysInfo{Arch: runtime.GOARCH, Procs: -1}

	// 操作系统版本：注册表读取完整产品名 / 版本代号 / Build / 版本类型，不再只显示 "Windows"
	si.OSName, si.OSVersion = readWindowsOSVersion()
	if v := windows.RtlGetVersion(); v != nil {
		si.Kernel = itoa(int(v.MajorVersion)) + "." + itoa(int(v.MinorVersion)) + "." + itoa(int(v.BuildNumber))
	}

	// CPU 型号（优先读取完整型号名）
	si.CPUModel = readWindowsCPUModel()
	si.CPUCores = runtime.NumCPU()
	if phys, logical := readCPUTopologyWindows(); phys > 0 {
		si.PhysCores = phys
		if logical > 0 {
			si.CPUCores = logical
		}
	}

	// 内存
	var ms memoryStatusEx
	ms.Length = uint32(unsafe.Sizeof(ms))
	if r1, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&ms))); r1 != 0 {
		si.MemTotal = ms.TotalPhys
		si.MemUsed = ms.TotalPhys - ms.AvailPhys
		si.SwapTotal = ms.TotalPageFile
		si.SwapUsed = ms.TotalPageFile - ms.AvailPageFile
	}

	// 磁盘：汇总所有固定分区容量与明细，与前端「磁盘使用 / 磁盘数量 / 按分区」一致。
	si.DiskTotal, si.DiskFree, si.DiskVols = diskVolumes()
	si.DiskCount = len(si.DiskVols)

	// 运行时长
	if r1, _, _ := procGetTickCount64.Call(); r1 != 0 {
		si.UptimeSec = uint64(r1) / 1000
	}

	// CPU 使用率（两次采集间隔）
	var idle, kernel, user windows.Filetime
	if r1, _, _ := procGetSystemTimes.Call(
		uintptr(unsafe.Pointer(&idle)),
		uintptr(unsafe.Pointer(&kernel)),
		uintptr(unsafe.Pointer(&user))); r1 != 0 {
		cur := CPUTimes{
			Idle:   filetimeToUint64(idle),
			Kernel: filetimeToUint64(kernel),
			User:   filetimeToUint64(user),
			valid:  true,
		}
		timesMu.Lock()
		if lastTimes.valid {
			dIdle := cur.Idle - lastTimes.Idle
			dTotal := (cur.Kernel + cur.User) - (lastTimes.Kernel + lastTimes.User)
			if dTotal > 0 {
				pct := float64(dTotal-dIdle) / float64(dTotal) * 100
				if pct < 0 {
					pct = 0
				}
				si.CPUPercent = pct
			}
		}
		lastTimes = cur
		timesMu.Unlock()
	}

	// 网络累计与实时速率（汇总 + 按网卡）
	rx, tx, perIf := readNetStats()
	si.NetRx, si.NetTx = rx, tx
	now := time.Now()
	lastNetMu.Lock()
	if lastNet.valid && rx >= lastNet.Rx && tx >= lastNet.Tx {
		d := now.Sub(lastNet.At).Seconds()
		if d > 0 {
			si.NetRxRate = float64(rx-lastNet.Rx) / d
			si.NetTxRate = float64(tx-lastNet.Tx) / d
			if si.NetRxRate < 0 {
				si.NetRxRate = 0
			}
			if si.NetTxRate < 0 {
				si.NetTxRate = 0
			}
		}
	}
	lastNet = winNet{Rx: rx, Tx: tx, At: now, valid: true}
	lastNetMu.Unlock()
	si.NetIfRate = devRates(perIf, lastNetIf, now, 1)
	lastNetIf = saveDevCounters(perIf, lastNetIf, now)

	// 磁盘 IO 速率（PDH 计数器，B/s）；不支持时保持 0，前端图表按 0 展示
	si.DiskReadRate, si.DiskWriteRate = readDiskRates()
	si.DiskIORate = readDiskRatesPer()

	// TCP 连接统计
	si.TCPEst, si.TCPListen, si.TCPTw, si.TCPCw = readTCPStates()
	// 硬件温度（缓存，不阻塞心跳）
	si.CPUTemp, si.GPUTemp, si.BoardTemp, si.DiskTemp = readWindowsTemps()
	// 硬件扩展指标：CPU 频率 / GPU 负载 / 电池 / 虚拟化 / 启动时间 / 磁盘健康。
	collectHardwareExt(si)
	return si
}

// itoa 整数转字符串。
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

// filepathVolumeName 取路径所在盘符（如 C:\）。
func filepathVolumeName(p string) string {
	if len(p) >= 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/') {
		return p[:3]
	}
	return "C:\\"
}
