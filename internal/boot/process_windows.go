// Package boot provides the Windows launcher's installation and process lifetime controls.
package boot

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// LockInstallation holds a machine-wide named mutex by retaining the only
// handle. Directory identity covers junctions, alternate case and short names.
func LockInstallation(root string) (func(), error) {
	dir, err := os.Open(root)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(dir.Fd()), &info); err != nil {
		return nil, err
	}
	identity := fmt.Sprintf("%08x-%08x%08x", info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow)
	if info.FileIndexHigh == 0 && info.FileIndexLow == 0 {
		identity = fmt.Sprintf("%x", sha256.Sum256([]byte(strings.ToLower(filepath.Clean(root)))))
	}
	name, err := windows.UTF16PtrFromString(`Global\AMMusic-` + identity)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateMutexEx(nil, name, 0, windows.SYNCHRONIZE)
	if err != nil {
		if h != 0 {
			windows.CloseHandle(h)
		}
		if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			return nil, fmt.Errorf("ammusic is already running for installation %q", root)
		}
		return nil, fmt.Errorf("lock installation %q: %w", root, err)
	}
	return func() { windows.CloseHandle(h) }, nil
}

// AttachJob must complete before the child receives its activation byte. The
// last job handle belongs to this process, so Windows cleans up even on crash.
func AttachJob(pid int) (func(), error) {
	h, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	closeJob := func() { windows.CloseHandle(h) }
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, err = windows.SetInformationJobObject(h, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits)))
	if err != nil {
		closeJob()
		return nil, err
	}
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		closeJob()
		return nil, err
	}
	defer windows.CloseHandle(process)
	if err := windows.AssignProcessToJobObject(h, process); err != nil {
		closeJob()
		return nil, err
	}
	return closeJob, nil
}
