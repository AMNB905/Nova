//go:build !windows

package monitor

func readHostSample() hostSample { return hostSample{} }

func processCPUSeconds() (float64, bool) { return 0, false }
