//go:build windows

package system

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/windows"
)

// startQSQRChild launches the Qishui helper. Microsoft Edge cannot start from a
// LocalSystem service session on Windows (it exits before creating the DevTools
// port), while the backend runs as LocalSystem via Task Scheduler. In that case
// the helper is launched through an interactive scheduled task in the logged-in
// Administrator desktop session and talks to this process over a loopback TCP
// socket.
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

const qsQRTaskName = "NovaQSQR"

type qsQRNotifyConn struct {
	net.Conn
	once sync.Once
	done chan struct{}
}

func (c *qsQRNotifyConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if err != nil {
		c.once.Do(func() { close(c.done) })
	}
	return n, err
}

func startQSQRInConsoleSession(node, script string) (*qsQRChild, error) {
	absScript, err := filepath.Abs(script)
	if err != nil {
		return nil, fmt.Errorf("启动汽水登录助手失败：%w", err)
	}
	portFile := filepath.Join(filepath.Dir(absScript), "qs_qr_port.txt")

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("启动汽水登录助手失败：无法创建本机通信端口（%w）", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := os.WriteFile(portFile, []byte(strconv.Itoa(port)), 0o644); err != nil {
		_ = listener.Close()
		return nil, fmt.Errorf("启动汽水登录助手失败：无法写入通信端口（%w）", err)
	}
	taskCmd := fmt.Sprintf(`"%s" "%s" --tcp-port-file "%s"`, node, absScript, portFile)
	create := exec.Command("schtasks.exe", "/create", "/tn", qsQRTaskName, "/tr", taskCmd, "/sc", "once", "/st", "00:00", "/ru", "Administrator", "/it", "/f")
	if out, err := create.CombinedOutput(); err != nil {
		_ = listener.Close()
		return nil, fmt.Errorf("启动汽水登录助手失败：无法注册桌面任务（%v：%s）", err, strings.TrimSpace(string(out)))
	}
	run := exec.Command("schtasks.exe", "/run", "/tn", qsQRTaskName)
	if out, err := run.CombinedOutput(); err != nil {
		_ = listener.Close()
		return nil, fmt.Errorf("启动汽水登录助手失败：无法触发桌面任务（%v：%s）", err, strings.TrimSpace(string(out)))
	}
	if tl, ok := listener.(*net.TCPListener); ok {
		_ = tl.SetDeadline(time.Now().Add(20 * time.Second))
	}
	conn, err := listener.Accept()
	_ = listener.Close()
	if err != nil {
		return nil, fmt.Errorf("启动汽水登录助手失败：助手未连接本机通信端口（%w）", err)
	}
	notify := &qsQRNotifyConn{Conn: conn, done: make(chan struct{})}
	return &qsQRChild{
		stdin:  notify,
		stdout: notify,
		wait: func() error {
			<-notify.done
			return nil
		},
		kill: func() error {
			return conn.Close()
		},
	}, nil
}
