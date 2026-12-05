//go:build !windows

package monitor

import "syscall"

func readHostSample() hostSample { return hostSample{} }

// processCPUSeconds 返回本进程累计占用的用户态+内核态 CPU 秒数。
func processCPUSeconds() (float64, bool) {
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		return 0, false
	}
	seconds := float64(usage.Utime.Sec+usage.Stime.Sec) +
		float64(usage.Utime.Usec+usage.Stime.Usec)/1e6
	return seconds, true
}
