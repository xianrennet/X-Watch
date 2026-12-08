//go:build windows

// 原生硬盘温度：直接对 \\.\PhysicalDriveN 发 IOCTL_STORAGE_QUERY_PROPERTY
// （StorageDeviceTemperatureProperty），由 Windows 存储栈向 NVMe / SATA 盘要温度，
// 全程用户态、无第三方依赖、不读 SMART 厂商私有结构。
//
// 相比原来的两条链路更快更稳：
//   - Get-StorageReliabilityCounter 走 PowerShell + Storage 模块，单次可达 9 秒；
//   - MSStorageDriver_FaultPredictData 读 SMART 属性 194/190，只覆盖 SATA，
//     且依赖老式 IDE/ATA 通道，NVMe 盘拿不到。
//
// 该 IOCTL 需要打开物理盘句柄（管理员/SYSTEM 权限），Agent 以服务方式运行天然满足；
// 普通用户运行时 CreateFile 会返回拒绝访问，此时自动退回原有 PowerShell 链路。
package agent

import (
	"encoding/binary"
	"fmt"
	"sync"
	"time"

	"golang.org/x/sys/windows"
)

const (
	ioctlStorageQueryProperty        = 0x2D1400 // IOCTL_STORAGE_QUERY_PROPERTY
	storageDeviceTemperatureProperty = 52       // StorageDeviceTemperatureProperty（winioctl.h，48+4）
	// STORAGE_TEMPERATURE_DATA_DESCRIPTOR 固定头长度，温度项紧随其后。
	storageTempDescHeaderLen = 24
	storageTempInfoLen       = 16
)

// nativeDiskTemps 并行查询所有物理盘，返回「最高有效温度」以及逐盘明细。
// 多盘机器只上报一个温度（数据模型如此），取最大值便于发现过热盘。
func nativeDiskTemps() (max float64, details []string) {
	var (
		mu sync.Mutex
		wg sync.WaitGroup
	)
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			temps, err := queryDriveTemps(idx)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				switch err {
				case windows.ERROR_FILE_NOT_FOUND, windows.ERROR_PATH_NOT_FOUND:
					// 盘号不存在，正常情况，不打印
				case windows.ERROR_ACCESS_DENIED:
					details = append(details, fmt.Sprintf("PhysicalDrive%d: 拒绝访问（需以管理员 / SYSTEM 身份运行）", idx))
				case windows.ERROR_IO_DEVICE, windows.ERROR_INVALID_FUNCTION, windows.ERROR_NOT_SUPPORTED:
					// 虚拟盘 / 老盘 / 部分 USB 盒不实现温度属性
					details = append(details, fmt.Sprintf("PhysicalDrive%d: 盘未提供温度属性（虚拟盘或老盘常见）", idx))
				default:
					details = append(details, fmt.Sprintf("PhysicalDrive%d: %v", idx, err))
				}
				return
			}
			for _, t := range temps {
				if t > 0 && t < 150 {
					if t > max {
						max = t
					}
					details = append(details, fmt.Sprintf("PhysicalDrive%d: %.0f°C", idx, t))
				}
			}
		}(i)
	}
	wg.Wait()
	return max, details
}

// queryDriveTemps 返回单块盘的各温度传感器读数（摄氏度）。盘不支持时返回空。
func queryDriveTemps(index int) ([]float64, error) {
	path := fmt.Sprintf(`\\.\PhysicalDrive%d`, index)
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(h)

	// STORAGE_PROPERTY_QUERY：PropertyId(4) + QueryType(4) + AdditionalParameters[1]
	// QueryType=PropertyStandardQuery(0)，Additional 至少 1 字节（对齐用）。
	in := make([]byte, 12)
	binary.LittleEndian.PutUint32(in[0:], storageDeviceTemperatureProperty)
	binary.LittleEndian.PutUint32(in[4:], 0)

	const outLen = storageTempDescHeaderLen + storageTempInfoLen*8
	out := make([]byte, outLen)
	var returned uint32

	err = windows.DeviceIoControl(h, ioctlStorageQueryProperty,
		&in[0], uint32(len(in)), &out[0], uint32(len(out)), &returned, nil)
	if err != nil {
		return nil, err
	}
	if returned < storageTempDescHeaderLen {
		return nil, nil
	}
	infoCount := int(binary.LittleEndian.Uint16(out[12:]))
	if infoCount <= 0 {
		return nil, nil
	}
	if infoCount > 8 {
		infoCount = 8
	}
	if storageTempDescHeaderLen+storageTempInfoLen*infoCount > int(returned) {
		infoCount = (int(returned) - storageTempDescHeaderLen) / storageTempInfoLen
	}
	temps := make([]float64, 0, infoCount)
	for i := 0; i < infoCount; i++ {
		off := storageTempDescHeaderLen + i*storageTempInfoLen
		t := int16(binary.LittleEndian.Uint16(out[off+2:]))
		temps = append(temps, float64(t))
	}
	return temps, nil
}

// nativeDiskTempValue 是给外层用的便捷封装：只关心最终温度，明细丢弃。
func nativeDiskTempValue() float64 {
	max, _ := nativeDiskTemps()
	return max
}

// nativeDiskTempWithin 带超时的版本：故障盘（已被拔出 / 固件挂死）上的
// DeviceIoControl 可能长时间不返回，不能让心跳线程陪着一起等。
func nativeDiskTempWithin(d time.Duration) float64 {
	ch := make(chan float64, 1)
	go func() { ch <- nativeDiskTempValue() }()
	select {
	case v := <-ch:
		return v
	case <-time.After(d):
		return 0
	}
}
