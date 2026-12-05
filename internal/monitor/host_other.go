//go:build !windows

package monitor

func readHostSample() hostSample { return hostSample{} }
