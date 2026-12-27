package system

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestQSQRHelpers(t *testing.T) {
	m := map[string]any{"status": "scanned", "expiresAt": float64(123), "ok": true}
	if got := asString(m, "status"); got != "scanned" {
		t.Fatalf("asString = %q", got)
	}
	if !asBool(m, "ok") || asBool(m, "missing") {
		t.Fatalf("asBool incorrect")
	}
	if got := asInt64(m, "expiresAt"); got != 123 {
		t.Fatalf("asInt64 = %d", got)
	}
	if len(randomToken(8)) != 16 {
		t.Fatalf("randomToken length unexpected")
	}
}

// TestQSQRHelperIntegration exercises the real helper on Windows build hosts only.
// Linux CI has neither Edge nor the helper's runtime and skips this test.
func TestQSQRHelperIntegration(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("windows-only helper integration")
	}
	if _, err := qsFindNode(); err != nil {
		t.Skipf("node unavailable: %v", err)
	}
	s := &srv{dir: t.TempDir()}
	proc, err := s.startQSQRProc(context.Background())
	if err != nil {
		t.Skipf("helper unavailable: %v", err)
	}
	defer proc.stop()

	reply, err := proc.call(map[string]any{
		"cmd": "create", "trace": randomToken(4), "next": "https://api.qishui.com",
	}, qsQRCreateTimeout)
	if err != nil {
		t.Fatalf("create call: %v", err)
	}
	if ok, _ := reply["ok"].(bool); !ok {
		t.Skipf("qishui create unavailable in this environment: %s", asString(reply, "message"))
	}
	if asString(reply, "token") == "" || !strings.HasPrefix(asString(reply, "qrcode"), "data:image/") {
		t.Fatalf("incomplete create reply: %v", reply)
	}
	checked, err := proc.call(map[string]any{"cmd": "check"}, qsQRCheckTimeout)
	if err != nil {
		t.Fatalf("check call: %v", err)
	}
	if ok, _ := checked["ok"].(bool); !ok {
		t.Fatalf("check failed: %v", checked)
	}
	if status := asString(checked, "status"); status != "waiting" && status != "scanned" {
		t.Fatalf("unexpected check status %q: %v", status, checked)
	}
	_ = time.Now()
}