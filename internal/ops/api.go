package ops

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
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
	"regexp"
	"strings"
	"sync"
	"time"

	"ammusic/internal/release"
)

const (
	maxAPIConnections = 32
	maxAPIBody        = 1024
)

var apiOperationID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

type apiController interface {
	status() any
	lookup(actor, id string) (Operation, bool)
	submit(actor, requestID, action, version string) (Operation, int, error)
}

func startAPI(ctx context.Context, cfg Config, controller *controller) (closeAPI func(), serveErr <-chan error, err error) {
	if cfg.Address == "" {
		return func() {}, nil, nil
	}
	srv, err := newAPIServer(ctx, cfg, controller)
	if err != nil {
		return nil, nil, err
	}
	ln, err := net.Listen("tcp", cfg.Address)
	if err != nil {
		return nil, nil, fmt.Errorf("listen on management address: %w", err)
	}
	closeAPI, serveErr = serveAPI(ctx, srv, ln)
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
		Handler:     apiHandler{controller},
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

func serveAPI(ctx context.Context, srv *http.Server, ln net.Listener) (func(), <-chan error) {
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
		err := srv.ServeTLS(&apiListener{ln, make(chan struct{}, maxAPIConnections)}, "", "")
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

type apiHandler struct{ controller apiController }

func (h apiHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.VerifiedChains[0]) == 0 {
		apiError(w, http.StatusUnauthorized, "verified client certificate required")
		return
	}
	fingerprint := sha256.Sum256(r.TLS.VerifiedChains[0][0].Raw)
	actor := hex.EncodeToString(fingerprint[:])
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
