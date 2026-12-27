//go:build windows

package system

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// startQSQRChild launches the Qishui helper. Microsoft Edge cannot start from a
// LocalSystem service session on Windows (it exits before creating the DevTools
// port), while the backend runs as LocalSystem via Task Scheduler. In that case
// the helper is started in the active console user's session with the same
// stdin/stdout pipes, so Edge runs in a normal desktop session.
func startQSQRChild(node, script string) (*qsQRChild, error) {
	if !runningAsLocalSystem() {
		return startQSQRDirect(node, script)
	}
	return startQSQRInConsoleSession(node, script)
}

func runningAsLocalSystem() bool {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return false
	}
	return u.User.Sid.IsWellKnown(windows.WinLocalSystemSid)
}

func startQSQRDirect(node, script string) (*qsQRChild, error) {
	cmd := exec.Command(node, script)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("启动汽水登录助手失败：%w", err)
	}
	return &qsQRChild{
		stdin:  stdin,
		stdout: stdout,
		wait:   cmd.Wait,
		kill: func() error {
			if cmd.Process == nil {
				return nil
			}
			return cmd.Process.Kill()
		},
	}, nil
}

func startQSQRInConsoleSession(node, script string) (*qsQRChild, error) {
	sessionID := windows.WTSGetActiveConsoleSessionId()
	if sessionID == 0xFFFFFFFF {
		return nil, errors.New("启动汽水登录助手失败：当前没有已登录的桌面会话")
	}
	var userToken windows.Token
	if err := windows.WTSQueryUserToken(sessionID, &userToken); err != nil {
		return nil, fmt.Errorf("启动汽水登录助手失败：无法取得桌面用户令牌（%w）", err)
	}
	defer userToken.Close()
	var token windows.Token
	if err := windows.DuplicateTokenEx(userToken, windows.TOKEN_ALL_ACCESS, nil, windows.SecurityImpersonation, windows.TokenPrimary, &token); err != nil {
		return nil, fmt.Errorf("启动汽水登录助手失败：无法创建主令牌（%w）", err)
	}
	defer token.Close()
	var envBlock *uint16
	if err := windows.CreateEnvironmentBlock(&envBlock, token, false); err != nil {
		return nil, fmt.Errorf("启动汽水登录助手失败：无法创建运行环境（%w）", err)
	}
	defer windows.DestroyEnvironmentBlock(envBlock)

	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		return nil, err
	}
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		return nil, err
	}
	closeAll := func() {
		_ = stdinR.Close()
		_ = stdinW.Close()
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		_ = stderrR.Close()
		_ = stderrW.Close()
	}
	// Only the child ends may be inherited by CreateProcessAsUser.
	for _, pair := range []struct {
		f           *os.File
		inheritable bool
	}{
		{stdinR, true}, {stdinW, false},
		{stdoutR, false}, {stdoutW, true},
		{stderrR, false}, {stderrW, true},
	} {
		flags := uint32(0)
		if pair.inheritable {
			flags = windows.HANDLE_FLAG_INHERIT
		}
		if err := windows.SetHandleInformation(windows.Handle(pair.f.Fd()), windows.HANDLE_FLAG_INHERIT, flags); err != nil {
			closeAll()
			return nil, fmt.Errorf("启动汽水登录助手失败：无法设置管道继承属性（%w）", err)
		}
	}

	appPtr, err := windows.UTF16PtrFromString(node)
	if err != nil {
		closeAll()
		return nil, err
	}
	cmdLine, err := windows.UTF16PtrFromString(windows.ComposeCommandLine([]string{node, script}))
	if err != nil {
		closeAll()
		return nil, err
	}
	cwdPtr, err := windows.UTF16PtrFromString(filepath.Dir(script))
	if err != nil {
		closeAll()
		return nil, err
	}
	si := windows.StartupInfo{
		Cb:        uint32(unsafe.Sizeof(windows.StartupInfo{})),
		Flags:     windows.STARTF_USESTDHANDLES,
		StdInput:  windows.Handle(stdinR.Fd()),
		StdOutput: windows.Handle(stdoutW.Fd()),
		StdErr:    windows.Handle(stderrW.Fd()),
	}
	var pi windows.ProcessInformation
	flags := uint32(windows.CREATE_NO_WINDOW | windows.CREATE_UNICODE_ENVIRONMENT | windows.CREATE_NEW_PROCESS_GROUP)
	if err := windows.CreateProcessAsUser(token, appPtr, cmdLine, nil, nil, true, flags, envBlock, cwdPtr, &si, &pi); err != nil {
		closeAll()
		return nil, fmt.Errorf("启动汽水登录助手失败：无法在桌面会话中创建进程（%w）", err)
	}
	_ = windows.CloseHandle(pi.Thread)
	// Parent no longer needs the child ends; close them so EOF is observed when
	// the helper exits.
	_ = stdinR.Close()
	_ = stdoutW.Close()
	_ = stderrW.Close()

	go func() {
		_, _ = io.Copy(os.Stderr, stderrR)
		_ = stderrR.Close()
	}()

	handle := pi.Process
	var mu sync.Mutex
	closed := false
	wait := func() error {
		_, werr := windows.WaitForSingleObject(handle, windows.INFINITE)
		var code uint32
		_ = windows.GetExitCodeProcess(handle, &code)
		mu.Lock()
		if !closed {
			closed = true
			_ = windows.CloseHandle(handle)
		}
		mu.Unlock()
		if werr != nil {
			return werr
		}
		if code != 0 {
			return fmt.Errorf("exit status %d", code)
		}
		return nil
	}
	kill := func() error {
		mu.Lock()
		defer mu.Unlock()
		if closed {
			return nil
		}
		return windows.TerminateProcess(handle, 1)
	}
	return &qsQRChild{stdin: stdinW, stdout: stdoutR, wait: wait, kill: kill}, nil
}
