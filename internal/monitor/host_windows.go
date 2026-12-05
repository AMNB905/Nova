//go:build windows

package monitor

import (
	"syscall"
	"unsafe"
)

var (
	kernel32Host             = syscall.NewLazyDLL("kernel32.dll")
	psapiHost                = syscall.NewLazyDLL("psapi.dll")
	getSystemTimesProc       = kernel32Host.NewProc("GetSystemTimes")
	globalMemoryStatusExProc = kernel32Host.NewProc("GlobalMemoryStatusEx")
	getCurrentProcessProc    = kernel32Host.NewProc("GetCurrentProcess")
	getProcessMemoryInfoProc = psapiHost.NewProc("GetProcessMemoryInfo")
	getProcessTimesProc      = kernel32Host.NewProc("GetProcessTimes")
)

type winFiletime struct {
	LowDateTime  uint32
	HighDateTime uint32
}

func (f winFiletime) value() uint64 { return uint64(f.HighDateTime)<<32 | uint64(f.LowDateTime) }

type winMemoryStatusEx struct {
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

type winProcessMemoryCountersEx struct {
	CB                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
	PrivateUsage               uintptr
}

func readHostSample() hostSample {
	var sample hostSample
	var idle, kernel, user winFiletime
	if ok, _, _ := getSystemTimesProc.Call(uintptr(unsafe.Pointer(&idle)), uintptr(unsafe.Pointer(&kernel)), uintptr(unsafe.Pointer(&user))); ok != 0 {
		sample.cpuIdle, sample.cpuKernel, sample.cpuUser = idle.value(), kernel.value(), user.value()
		sample.cpuAvailable = true
		sample.available = true
	}
	memory := winMemoryStatusEx{Length: uint32(unsafe.Sizeof(winMemoryStatusEx{}))}
	if ok, _, _ := globalMemoryStatusExProc.Call(uintptr(unsafe.Pointer(&memory))); ok != 0 {
		sample.memoryTotal = memory.TotalPhys
		sample.memoryUsed = memory.TotalPhys - memory.AvailPhys
		sample.available = true
	}
	process, _, _ := getCurrentProcessProc.Call()
	var counters winProcessMemoryCountersEx
	counters.CB = uint32(unsafe.Sizeof(counters))
	if ok, _, _ := getProcessMemoryInfoProc.Call(process, uintptr(unsafe.Pointer(&counters)), uintptr(counters.CB)); ok != 0 {
		sample.processMemory = uint64(counters.WorkingSetSize)
		sample.available = true
	}
	return sample
}

// processCPUSeconds 返回本进程累计占用的用户态+内核态 CPU 秒数。
// runtime/metrics 的 /cpu/classes/total:cpu-seconds 在部分 Windows 版本上恒为 0，
// 会导致面板 CPU 曲线失真，这里直接用 GetProcessTimes 读取。
func processCPUSeconds() (float64, bool) {
	process, _, _ := getCurrentProcessProc.Call()
	var creation, exit, kernel, user winFiletime
	if ok, _, _ := getProcessTimesProc.Call(process,
		uintptr(unsafe.Pointer(&creation)), uintptr(unsafe.Pointer(&exit)),
		uintptr(unsafe.Pointer(&kernel)), uintptr(unsafe.Pointer(&user))); ok == 0 {
		return 0, false
	}
	// FILETIME 以 100 纳秒为单位。
	return float64(kernel.value()+user.value()) / 1e7, true
}
