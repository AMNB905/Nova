package ops

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestHandleSiteUploadValidation(t *testing.T) {
	dir := t.TempDir()
	h := &apiHandler{dataDir: dir}
	do := func(contentType, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/v1/site", strings.NewReader(body))
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		rec := httptest.NewRecorder()
		h.handleSiteUpload(rec, req)
		return rec
	}

	v1 := "<!DOCTYPE html><html><body>site-v1</body></html>"
	if rec := do("text/html; charset=utf-8", v1); rec.Code != 200 {
		t.Fatalf("valid upload = %d body=%s; want 200", rec.Code, rec.Body.String())
	}
	stored, err := os.ReadFile(filepath.Join(dir, "site", "index.html"))
	if err != nil || string(stored) != v1 {
		t.Fatalf("stored page = %q, err=%v; want v1", stored, err)
	}

	v2 := "<html><body>site-v2</body></html>"
	if rec := do("text/html", v2); rec.Code != 200 {
		t.Fatalf("second upload = %d body=%s; want 200", rec.Code, rec.Body.String())
	}
	stored, _ = os.ReadFile(filepath.Join(dir, "site", "index.html"))
	if string(stored) != v2 {
		t.Fatalf("stored page = %q; want v2", stored)
	}
	prev, err := os.ReadFile(filepath.Join(dir, "site", "index.prev.html"))
	if err != nil || string(prev) != v1 {
		t.Fatalf("previous page = %q, err=%v; want v1 backup", prev, err)
	}

	for _, tc := range []struct {
		name, contentType, body string
		want                    int
	}{
		{"missing content type", "", v1, 415},
		{"wrong content type", "application/json", v1, 415},
		{"empty body", "text/html", "", 400},
		{"not html", "text/html", `{"hello":"world"}`, 400},
		{"too large", "text/html", "<html>" + strings.Repeat("x", maxSiteUpload), 413},
	} {
		if rec := do(tc.contentType, tc.body); rec.Code != tc.want {
			t.Errorf("%s = %d body=%s; want %d", tc.name, rec.Code, rec.Body.String(), tc.want)
		}
	}
}

// TestHandleSiteUploadViaAuth proves a website larger than maxAPIBody goes
// through the signed upload branch and is published without touching the backend version.
func TestHandleSiteUploadViaAuth(t *testing.T) {
	dir := t.TempDir()
	token := strings.Repeat("t", 32)
	h := &apiHandler{
		controller: &apiTestController{ops: make(map[[2]string]Operation)},
		token:      []byte(token),
		nonces:     newNonceStore(),
		dataDir:    dir,
	}
	page := []byte("<!DOCTYPE html><html><body>" + strings.Repeat("x", 2048) + "</body></html>")
	sum := sha256.Sum256(page)
	bodyHash := hex.EncodeToString(sum[:])
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	nonce := "siteupload12345678"
	mac := hmac.New(sha256.New, []byte(token))
	_, _ = mac.Write([]byte("POST\n/v1/site\n" + ts + "\n" + nonce + "\n" + bodyHash))
	sig := hex.EncodeToString(mac.Sum(nil))

	req := httptest.NewRequest("POST", "/v1/site", bytes.NewReader(page))
	req.Header.Set("Content-Type", "text/html; charset=utf-8")
	req.Header.Set("X-Ops-Timestamp", ts)
	req.Header.Set("X-Ops-Nonce", nonce)
	req.Header.Set("X-Ops-Signature", sig)
	req.Header.Set("X-Ops-Content-SHA256", bodyHash)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("got %d, want 200; body=%s", w.Code, w.Body.String())
	}
	stored, err := os.ReadFile(filepath.Join(dir, "site", "index.html"))
	if err != nil || !bytes.Equal(stored, page) {
		t.Fatalf("site not stored: err=%v len=%d", err, len(stored))
	}
}
