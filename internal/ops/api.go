package ops

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"ammusic/internal/cookie"
	"ammusic/internal/release"
)

const (
	maxAPIConnections = 32
	maxAPIBody        = 1024
	// maxUpload bounds an uploaded release executable before it is signed.
	maxUpload = 128 << 20
	// maxSiteUpload bounds an uploaded single-file website HTML.
	maxSiteUpload = 8 << 20

	tokenWindow   = 300 * time.Second
	nonceLifespan = 600

	// app-release endpoint constants. Installers are served from the same
	// music.xiaorou.top host so the manifest never exposes a third-party repo.
	appBaseURL  = "https://music.xiaorou.top"
	maxAppNotes = 4096
)

var (
	apiOperationID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	apiNonce       = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)
	apiHex64       = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

type apiController interface {
	status() any
	lookup(actor, id string) (Operation, bool)
	submit(actor, requestID, action, version string) (Operation, int, error)
}

func startAPI(ctx context.Context, cfg Config, controller *controller) (closeAPI func(), serveErr <-chan error, err error) {
	if cfg.Address == "" {
		return func() {}, nil, nil
	}
	// Token mode is the public "deploy from anywhere" entrypoint: plain HTTP on
	// loopback for a trusted reverse proxy, every request HMAC-authenticated.
	if cfg.Token != "" {
		return startTokenAPI(ctx, cfg, controller)
	}
	// Otherwise the management listener stays the mTLS-only control plane.
	srv, err := newAPIServer(ctx, cfg, controller)
	if err != nil {
		return nil, nil, err
	}
	ln, err := net.Listen("tcp", cfg.Address)
	if err != nil {
		return nil, nil, fmt.Errorf("listen on management address: %w", err)
	}
	closeAPI, serveErr = serveAPI(ctx, srv, ln, true)
	return closeAPI, serveErr, nil
}

func newAPIServer(ctx context.Context, cfg Config, controller apiController) (*http.Server, error) {
	if cfg.CertFile == "" || cfg.KeyFile == "" || cfg.ClientCAFile == "" {
		return nil, errors.New("management HTTPS requires server certificate, private key and client CA files")
	}
	cert, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("load management server certificate: %w", err)
	}
	roots, err := apiClientCAs(cfg.ClientCAFile)
	if err != nil {
		return nil, err
	}
	// One request at a time per accepted connection keeps the same concurrency
	// bound for TLS handshakes and controller calls.
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	return &http.Server{
		BaseContext: func(net.Listener) context.Context { return ctx },
		Handler:     &apiHandler{controller: controller, signingKeyFile: cfg.SigningKeyFile, releaseDir: cfg.ReleaseDir, dataDir: cfg.DataDir},
		Protocols:   protocols,
		TLSConfig: &tls.Config{
			MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert},
			ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots,
		},
		ReadHeaderTimeout: 3 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       15 * time.Second,
		MaxHeaderBytes:    8 << 10,
	}, nil
}

func startTokenAPI(ctx context.Context, cfg Config, controller apiController) (func(), <-chan error, error) {
	if len(cfg.Token) < 32 {
		return nil, nil, errors.New("management token must be at least 32 characters")
	}
	ln, err := net.Listen("tcp", cfg.Address)
	if err != nil {
		return nil, nil, fmt.Errorf("listen on management address: %w", err)
	}
	srv := &http.Server{
		BaseContext: func(net.Listener) context.Context { return ctx },
		Handler: &apiHandler{
			controller:     controller,
			token:          []byte(cfg.Token),
			nonces:         newNonceStore(),
			signingKeyFile: cfg.SigningKeyFile,
			releaseDir:     cfg.ReleaseDir,
			dataDir:        cfg.DataDir,
		},
		// The upload endpoint streams a multi-megabyte executable, so the read
		// budget must cover it. Writes stay small. Headers also carry a
		// base64-encoded change log for app-release, hence the larger cap.
		ReadHeaderTimeout: 3 * time.Second,
		ReadTimeout:       5 * time.Minute,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	closeAPI, serveErr := serveAPI(ctx, srv, ln, false)
	return closeAPI, serveErr, nil
}

func apiClientCAs(path string) (*x509.CertPool, error) {
	bundle, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read management client CA: %w", err)
	}
	roots := x509.NewCertPool()
	for {
		block, rest := pem.Decode(bundle)
		if block == nil || block.Type != "CERTIFICATE" {
			return nil, errors.New("management client CA file must contain CA certificates")
		}
		ca, err := x509.ParseCertificate(block.Bytes)
		if err != nil || !ca.IsCA || (ca.KeyUsage != 0 && ca.KeyUsage&x509.KeyUsageCertSign == 0) {
			return nil, errors.New("invalid management client CA certificate")
		}
		roots.AddCert(ca)
		bundle = bytes.TrimSpace(rest)
		if len(bundle) == 0 {
			return roots, nil
		}
	}
}

func serveAPI(ctx context.Context, srv *http.Server, ln net.Listener, tls bool) (func(), <-chan error) {
	done := make(chan error, 1)
	closeServer := sync.OnceFunc(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			_ = srv.Close()
		}
	})
	stopWatch := context.AfterFunc(ctx, closeServer)
	go func() {
		defer close(done)
		defer stopWatch()
		listener := &apiListener{ln, make(chan struct{}, maxAPIConnections)}
		var err error
		if tls {
			err = srv.ServeTLS(listener, "", "")
		} else {
			err = srv.Serve(listener)
		}
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			done <- err
		}
	}()
	return closeServer, done
}

type apiListener struct {
	net.Listener
	slots chan struct{}
}

func (l *apiListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		select {
		case l.slots <- struct{}{}:
			return &apiConn{conn, sync.OnceFunc(func() { <-l.slots })}, nil
		default:
			_ = conn.Close()
		}
	}
}

type apiConn struct {
	net.Conn
	release func()
}

func (c *apiConn) Close() error {
	err := c.Conn.Close()
	c.release()
	return err
}

// nonceStore rejects replayed X-Ops-Nonce values within their validity window.
type nonceStore struct {
	mu   sync.Mutex
	seen map[string]int64
}

func newNonceStore() *nonceStore { return &nonceStore{seen: make(map[string]int64)} }

func (s *nonceStore) check(nonce string, now int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if exp, ok := s.seen[nonce]; ok && exp > now {
		return false
	}
	if len(s.seen) > 8192 {
		for k, v := range s.seen {
			if v <= now {
				delete(s.seen, k)
			}
		}
	}
	s.seen[nonce] = now + nonceLifespan
	return true
}

type apiHandler struct {
	controller apiController

	// token mode (public HMAC API). token==nil means mTLS mode.
	token  []byte
	nonces *nonceStore

	signingKeyFile, releaseDir string
	dataDir                    string
	uploadMu                   sync.Mutex
}

func (h *apiHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	actor, ok := h.authenticate(w, r)
	if !ok {
		return
	}
	h.route(w, r, actor)
}

func (h *apiHandler) authenticate(w http.ResponseWriter, r *http.Request) (string, bool) {
	if h.token == nil {
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.VerifiedChains[0]) == 0 {
			apiError(w, http.StatusUnauthorized, "verified client certificate required")
			return "", false
		}
		fingerprint := sha256.Sum256(r.TLS.VerifiedChains[0][0].Raw)
		return hex.EncodeToString(fingerprint[:]), true
	}
	return h.verifyToken(w, r)
}

// verifyToken authenticates a token-mode request and, for non-upload bodies,
// swaps r.Body with a buffered copy so the router can read it again.
func (h *apiHandler) verifyToken(w http.ResponseWriter, r *http.Request) (string, bool) {
	tsRaw := r.Header.Get("X-Ops-Timestamp")
	nonce := r.Header.Get("X-Ops-Nonce")
	sigRaw := r.Header.Get("X-Ops-Signature")
	if tsRaw == "" || !apiNonce.MatchString(nonce) || !apiHex64.MatchString(sigRaw) {
		apiError(w, http.StatusUnauthorized, "missing or invalid X-Ops-* signature headers")
		return "", false
	}
	ts, err := strconv.ParseInt(tsRaw, 10, 64)
	if err != nil {
		apiError(w, http.StatusUnauthorized, "invalid X-Ops-Timestamp")
		return "", false
	}
	now := time.Now().Unix()
	if diff := now - ts; diff > int64(tokenWindow.Seconds()) || diff < -int64(tokenWindow.Seconds()) {
		apiError(w, http.StatusUnauthorized, "X-Ops-Timestamp outside allowed window")
		return "", false
	}
	if !h.nonces.check(nonce, now) {
		apiError(w, http.StatusUnauthorized, "replayed X-Ops-Nonce")
		return "", false
	}

	var bodyHash string
	isUpload := r.Method == http.MethodPost && (r.URL.Path == "/v1/release" || r.URL.Path == "/v1/app-release" || r.URL.Path == "/v1/site" || r.URL.Path == "/v1/mv-bundle" || r.URL.Path == "/v1/visualizer-web-bundle")
	if isUpload {
		bodyHash = r.Header.Get("X-Ops-Content-SHA256")
		if !apiHex64.MatchString(bodyHash) {
			apiError(w, http.StatusUnauthorized, "X-Ops-Content-SHA256 required for uploads")
			return "", false
		}
	} else {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxAPIBody))
		if err != nil {
			apiError(w, http.StatusRequestEntityTooLarge, "request body exceeds 1024 bytes")
			return "", false
		}
		sum := sha256.Sum256(body)
		bodyHash = hex.EncodeToString(sum[:])
		r.Body = io.NopCloser(bytes.NewReader(body))
	}

	canonical := strings.Join([]string{r.Method, r.URL.Path, tsRaw, nonce, bodyHash}, "\n")
	mac := hmac.New(sha256.New, h.token)
	_, _ = mac.Write([]byte(canonical))
	want := mac.Sum(nil)
	got, err := hex.DecodeString(sigRaw)
	if err != nil || subtle.ConstantTimeCompare(got, want) != 1 {
		apiError(w, http.StatusUnauthorized, "invalid signature")
		return "", false
	}
	return "operator", true
}

func (h *apiHandler) route(w http.ResponseWriter, r *http.Request, actor string) {
	path := r.URL.Path
	if r.URL.EscapedPath() != path || r.URL.RawQuery != "" || r.URL.ForceQuery {
		apiError(w, http.StatusBadRequest, "expected an exact API path without query parameters")
		return
	}

	const operations = "/v1/operations/"
	switch {
	case path == "/v1/status", strings.HasPrefix(path, operations):
		if !apiMethod(w, r, http.MethodGet) {
			return
		}
		if r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			apiError(w, http.StatusBadRequest, "GET does not accept a request body")
			return
		}
		if path == "/v1/status" {
			apiJSON(w, http.StatusOK, h.controller.status())
			return
		}
		id := strings.TrimPrefix(path, operations)
		if !apiOperationID.MatchString(id) {
			apiError(w, http.StatusBadRequest, "invalid operation ID")
			return
		}
		op, ok := h.controller.lookup(actor, id)
		if !ok {
			apiError(w, http.StatusNotFound, "operation not found")
			return
		}
		apiJSON(w, http.StatusOK, op)
	case path == "/v1/release":
		h.handleRelease(w, r)
	case path == "/v1/app-release":
		h.handleAppRelease(w, r)
	case path == "/v1/site":
		h.handleSiteUpload(w, r)
	case path == "/v1/mv-bundle":
		h.handleMVBundle(w, r)
	case path == "/v1/visualizer-web-bundle":
		h.handleVisualizerWebBundle(w, r)
	case path == "/v1/restart", path == "/v1/deploy", path == "/v1/rollback":
		if !apiMethod(w, r, http.MethodPost) {
			return
		}
		ids := r.Header.Values("Idempotency-Key")
		if len(ids) != 1 || !apiOperationID.MatchString(ids[0]) {
			apiError(w, http.StatusBadRequest, "one valid Idempotency-Key is required")
			return
		}
		action := strings.TrimPrefix(path, "/v1/")
		version, ok := apiBody(w, r, action)
		if !ok {
			return
		}
		op, code, err := h.controller.submit(actor, ids[0], action, version)
		if err != nil {
			apiError(w, code, err.Error())
			return
		}
		apiJSON(w, code, op)
	default:
		apiError(w, http.StatusNotFound, "unknown endpoint")
	}
}

// handleRelease signs an uploaded Windows/amd64 executable into ReleaseDir/version,
// where it is served over /releases/ and can then be fetched by deploy.
func (h *apiHandler) handleRelease(w http.ResponseWriter, r *http.Request) {
	if !apiMethod(w, r, http.MethodPost) {
		return
	}
	version := r.Header.Get("X-Version")
	if !release.ValidVersion(version) {
		apiError(w, http.StatusBadRequest, "invalid X-Version")
		return
	}
	if h.signingKeyFile == "" || h.releaseDir == "" {
		apiError(w, http.StatusServiceUnavailable, "release signing key and directory are not configured")
		return
	}
	tmp, err := os.CreateTemp("", "release-upload-*")
	if err != nil {
		apiError(w, http.StatusInternalServerError, "cannot stage upload")
		return
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	defer tmp.Close()
	n, err := io.Copy(tmp, http.MaxBytesReader(w, r.Body, maxUpload+1))
	if err != nil {
		apiError(w, http.StatusBadRequest, "could not read upload body")
		return
	}
	if n > maxUpload {
		apiError(w, http.StatusRequestEntityTooLarge, "upload exceeds 128 MB")
		return
	}
	if err := tmp.Sync(); err != nil {
		apiError(w, http.StatusInternalServerError, "cannot flush upload")
		return
	}
	if err := tmp.Close(); err != nil {
		apiError(w, http.StatusInternalServerError, "cannot finalize upload")
		return
	}
	h.uploadMu.Lock()
	err = release.Sign(h.signingKeyFile, h.releaseDir, version, tmpPath)
	h.uploadMu.Unlock()
	if err != nil {
		apiError(w, http.StatusBadRequest, "release rejected: "+err.Error())
		return
	}
	apiJSON(w, http.StatusOK, map[string]string{"version": version, "status": "published"})
}

// appUpdateFile mirrors data/update/update.json. Force is carried through
// verbatim so app-release only rewrites the latest stanza.
type appUpdateFile struct {
	Latest appUpdateLatest `json:"latest"`
	Force  json.RawMessage `json:"force,omitempty"`
}

type appUpdateLatest struct {
	Code   int    `json:"code"`
	Name   string `json:"name"`
	URL    string `json:"url"`
	Notes  string `json:"notes"`
	Asset  string `json:"asset"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// handleAppRelease publishes an uploaded APK installer and rewrites update.json
// so the Android app picks it up on its next update check. The APK body streams
// to a temp file, is checked for a ZIP magic, hashed, then atomically moved
// into data/dl before update.json is atomically updated.
func (h *apiHandler) handleAppRelease(w http.ResponseWriter, r *http.Request) {
	if !apiMethod(w, r, http.MethodPost) {
		return
	}
	if h.dataDir == "" {
		apiError(w, http.StatusServiceUnavailable, "app release directory is not configured")
		return
	}
	version := r.Header.Get("X-Version")
	if !release.ValidVersion(version) {
		apiError(w, http.StatusBadRequest, "invalid X-Version")
		return
	}
	code, err := strconv.Atoi(r.Header.Get("X-Code"))
	if err != nil || code <= 0 {
		apiError(w, http.StatusBadRequest, "invalid X-Code")
		return
	}
	notes, err := base64.StdEncoding.DecodeString(r.Header.Get("X-Notes"))
	if err != nil || len(bytes.TrimSpace(notes)) == 0 || len(notes) > maxAppNotes {
		apiError(w, http.StatusBadRequest, "invalid X-Notes (base64)")
		return
	}

	tmp, err := os.CreateTemp("", "app-release-*")
	if err != nil {
		apiError(w, http.StatusInternalServerError, "cannot stage upload")
		return
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	defer tmp.Close()
	n, err := io.Copy(tmp, http.MaxBytesReader(w, r.Body, maxUpload+1))
	if err != nil {
		apiError(w, http.StatusBadRequest, "could not read upload body")
		return
	}
	if n > maxUpload {
		apiError(w, http.StatusRequestEntityTooLarge, "upload exceeds 128 MB")
		return
	}
	if err := tmp.Sync(); err != nil {
		apiError(w, http.StatusInternalServerError, "cannot flush upload")
		return
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		apiError(w, http.StatusInternalServerError, "cannot rewind upload")
		return
	}
	var magic [4]byte
	if _, err := io.ReadFull(tmp, magic[:]); err != nil {
		apiError(w, http.StatusBadRequest, "upload is too small to be an APK")
		return
	}
	if !bytes.Equal(magic[:], []byte("PK\x03\x04")) {
		apiError(w, http.StatusBadRequest, "upload is not an APK (ZIP) archive")
		return
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		apiError(w, http.StatusInternalServerError, "cannot rewind upload")
		return
	}
	hasher := sha256.New()
	if _, err := io.Copy(hasher, tmp); err != nil {
		apiError(w, http.StatusInternalServerError, "cannot hash upload")
		return
	}
	digest := hex.EncodeToString(hasher.Sum(nil))
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		apiError(w, http.StatusInternalServerError, "cannot rewind upload")
		return
	}

	asset := "Nova-" + version + ".apk"
	latest := appUpdateLatest{
		Code:   code,
		Name:   version,
		URL:    appBaseURL + "/dl/" + asset,
		Notes:  string(notes),
		Asset:  asset,
		Size:   n,
		SHA256: digest,
	}

	h.uploadMu.Lock()
	defer h.uploadMu.Unlock()

	if err := writeFileAtomic(filepath.Join(h.dataDir, "dl", asset), tmp, 0o644); err != nil {
		apiError(w, http.StatusInternalServerError, "cannot store APK")
		return
	}
	if err := updateAppManifest(filepath.Join(h.dataDir, "update", "update.json"), latest); err != nil {
		apiError(w, http.StatusInternalServerError, "cannot update update.json: "+err.Error())
		return
	}
	apiJSON(w, http.StatusOK, map[string]any{
		"version": version, "code": code, "asset": asset, "size": n, "sha256": digest, "status": "published",
	})
}

// handleSiteUpload 接收单文件官网 HTML，并以原子方式写入 data/site/index.html。
// 后端每次请求都会优先读取这个文件，因此上传后下一次刷新页面即可生效，不需要重新构建、部署或重启后端。
func (h *apiHandler) handleSiteUpload(w http.ResponseWriter, r *http.Request) {
	if !apiMethod(w, r, http.MethodPost) {
		return
	}
	if h.dataDir == "" {
		apiError(w, http.StatusServiceUnavailable, "site directory is not configured")
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || (mediaType != "text/html" && mediaType != "text/plain" && mediaType != "application/octet-stream") {
		apiError(w, http.StatusUnsupportedMediaType, "expected text/html body")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSiteUpload+1))
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			apiError(w, http.StatusRequestEntityTooLarge, "site upload exceeds 8 MB")
		} else {
			apiError(w, http.StatusBadRequest, "could not read site upload")
		}
		return
	}
	if len(body) == 0 {
		apiError(w, http.StatusBadRequest, "empty site upload")
		return
	}
	if len(body) > maxSiteUpload {
		apiError(w, http.StatusRequestEntityTooLarge, "site upload exceeds 8 MB")
		return
	}
	lower := bytes.ToLower(body)
	if !bytes.Contains(lower, []byte("<!doctype html")) && !bytes.Contains(lower, []byte("<html")) {
		apiError(w, http.StatusBadRequest, "upload does not look like an HTML document")
		return
	}
	digest := sha256.Sum256(body)
	hexDigest := hex.EncodeToString(digest[:])

	h.uploadMu.Lock()
	defer h.uploadMu.Unlock()

	dir := filepath.Join(h.dataDir, "site")
	sitePath := filepath.Join(dir, "index.html")
	if old, err := os.ReadFile(sitePath); err == nil && len(old) > 0 && !bytes.Equal(old, body) {
		// 保留上一版备份，方便出错时人工换回；备份文件不会被公开访问。
		_ = writeFileAtomic(filepath.Join(dir, "index.prev.html"), bytes.NewReader(old), 0o644)
	}
	if err := writeFileAtomic(sitePath, bytes.NewReader(body), 0o644); err != nil {
		apiError(w, http.StatusInternalServerError, "cannot store site page")
		return
	}
	apiJSON(w, http.StatusOK, map[string]any{
		"status": "published", "size": len(body), "sha256": hexDigest, "url": appBaseURL + "/",
	})
}

func writeFileAtomic(path string, src io.Reader, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".app-*.tmp")
	if err != nil {
		return err
	}
	tmp := file.Name()
	defer os.Remove(tmp)
	if err := file.Chmod(perm); err != nil {
		file.Close()
		return err
	}
	if _, err := io.Copy(file, src); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func updateAppManifest(path string, latest appUpdateLatest) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var doc appUpdateFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		return err
	}
	doc.Latest = latest
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	out = append(out, '\n')
	return cookie.AtomicWriteFile(path, out)
}

func apiMethod(w http.ResponseWriter, r *http.Request, want string) bool {
	if r.Method == want {
		return true
	}
	w.Header().Set("Allow", want)
	apiError(w, http.StatusMethodNotAllowed, "method not allowed")
	return false
}

func apiBody(w http.ResponseWriter, r *http.Request, action string) (string, bool) {
	if values := r.Header.Values("Content-Type"); len(values) != 0 {
		media, _, err := mime.ParseMediaType(values[0])
		if len(values) != 1 || err != nil || media != "application/json" {
			apiError(w, http.StatusUnsupportedMediaType, "expected application/json")
			return "", false
		}
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxAPIBody))
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			apiError(w, http.StatusRequestEntityTooLarge, "request body exceeds 1024 bytes")
		} else {
			apiError(w, http.StatusBadRequest, "could not read request body")
		}
		return "", false
	}
	if len(body) == 0 && action != "deploy" {
		return "", true
	}
	// Validate the whole document, then read object keys in order to preserve
	// case and detect duplicates that unmarshalling into a struct would hide.
	d := json.NewDecoder(bytes.NewReader(body))
	open, err := d.Token()
	if err == nil && open == json.Delim('{') && json.Valid(body) {
		if action != "deploy" && !d.More() {
			return "", true
		}
		if action == "deploy" && d.More() {
			key, _ := d.Token()
			var version string
			if key == "version" && d.Decode(&version) == nil && !d.More() && release.ValidVersion(version) {
				return version, true
			}
		}
	}
	apiError(w, http.StatusBadRequest, "invalid request body for "+action)
	return "", false
}

func apiError(w http.ResponseWriter, code int, message string) {
	apiJSON(w, code, map[string]string{"error": message})
}

func apiJSON(w http.ResponseWriter, code int, value any) {
	data, err := json.Marshal(value)
	if err != nil {
		code = http.StatusInternalServerError
		data = []byte(`{"error":"could not encode response"}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(data)
}
