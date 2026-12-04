package app

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ammusic/internal/accounts"
	"ammusic/internal/cache"
	"ammusic/internal/config"
	"ammusic/internal/cookie"
	"ammusic/internal/deps"
	"ammusic/internal/httpx"
	"ammusic/internal/monitor"
	"ammusic/internal/rooms"
	"ammusic/internal/security"
	"ammusic/internal/source/bd"
	"ammusic/internal/source/qq"
	"ammusic/internal/source/qs"
	"ammusic/internal/source/sv"
	"ammusic/internal/source/sy"
	"ammusic/internal/source/wy"
	"ammusic/internal/source/xk"
	"ammusic/internal/system"
	"ammusic/internal/upload"
	"ammusic/internal/upstream"

	_ "github.com/go-sql-driver/mysql"
)

const maxCachedBody = 8 << 20

type App struct {
	cfg      *config.Config
	kv       cache.KV
	db       *sql.DB
	d        *deps.Deps
	mux      *http.ServeMux
	store    *cookie.Store
	metrics  *monitor.Monitor
	requests chan struct{}
	uploads  chan struct{}
}

func New(ctx context.Context, cfg *config.Config) (*App, error) {
	kv, err := openKV(ctx, cfg)
	if err != nil {
		return nil, err
	}
	db, err := openDB(ctx, cfg)
	if err != nil {
		_ = kv.Close()
		return nil, err
	}
	up := upstream.New(cfg.Upstream)
	guard := security.NewGuard(cfg.Security, kv)
	store := cookie.New(kv, filepath.Join(cfg.DataDir, "cookies"))
	store.SetDefault(cookie.QQ, cfg.QQCookie)
	store.SetDefault(cookie.WY, cfg.WYCookie)
	metrics := monitor.New()
	d := &deps.Deps{Cfg: cfg, KV: kv, DB: db, Up: up, Guard: guard, Cookies: store, Monitor: metrics, RawHTTP: up.HTTPClient()}
	maxRequests := cfg.MaxConcurrentRequests
	if maxRequests <= 0 {
		maxRequests = 32
	}
	maxUploads := cfg.MaxConcurrentUploads
	if maxUploads <= 0 {
		maxUploads = 2
	}
	a := &App{
		cfg: cfg, kv: kv, db: db, d: d, mux: http.NewServeMux(), store: store,
		metrics: metrics, requests: make(chan struct{}, maxRequests), uploads: make(chan struct{}, maxUploads),
	}
	a.routes(ctx)
	return a, nil
}

func (a *App) routes(ctx context.Context) {
	type module struct {
		name string
		reg  func(*http.ServeMux, *deps.Deps)
	}
	mods := []module{
		{"qq", qq.Register},
		{"wy", wy.Register},
		{"qs", qs.Register},
		{"bd", bd.Register},
		{"sy", sy.Register},
		{"xk", xk.Register},
		{"sv", sv.Register},
		{"accounts", func(m *http.ServeMux, d *deps.Deps) {
			if err := accounts.Register(m, d); err != nil {
				slog.Error("module register failed", "module", "accounts", "err", err)
			}
		}},
		{"rooms", func(m *http.ServeMux, d *deps.Deps) {
			if err := rooms.Register(m, d); err != nil {
				slog.Error("module register failed", "module", "rooms", "err", err)
			}
		}},
		{"system", func(m *http.ServeMux, d *deps.Deps) {
			if err := system.Register(m, d); err != nil {
				slog.Error("module register failed", "module", "system", "err", err)
			}
		}},
		{"upload", func(m *http.ServeMux, d *deps.Deps) {
			if err := upload.Register(m, d); err != nil {
				slog.Error("module register failed", "module", "upload", "err", err)
			}
		}},
	}
	for _, m := range mods {
		m.reg(a.mux, a.d)
	}

	a.mux.Handle("/security/activate.php", a.d.Guard.ActivateHandler(a.cfg.Security))
	a.static()
}

func (a *App) static() {
	data := a.cfg.DataDir
	a.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			a.notFound(w, r)
			return
		}
		httpx.JSON(w, 200, map[string]any{
			"code": 200, "service": "AMmusic-backend", "sources": []string{"qq", "wy", "qs", "bd"},
		})
	})
	a.mux.HandleFunc("/version.json", func(w http.ResponseWriter, r *http.Request) {
		serveFile(w, r, filepath.Join(data, "version.json"), "application/json; charset=utf-8")
	})
	for _, dir := range []string{"guide", "Musiccard"} {
		a.mux.Handle("/"+dir+"/", http.StripPrefix("/"+dir+"/", http.FileServer(http.Dir(filepath.Join(data, dir)))))
	}
}

func (a *App) notFound(w http.ResponseWriter, r *http.Request) {
	httpx.JSON(w, 404, map[string]any{"code": 404, "msg": "not found", "path": html.EscapeString(r.URL.Path)})
}

// Handler returns the middleware-wrapped root handler.
func (a *App) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		path := a.stripPrefix(r.URL.Path)
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		measure := a.metrics != nil && !isPerformanceRequest(r)
		if measure {
			a.metrics.Begin()
		}
		defer func() {
			if measure {
				a.metrics.Observe(r.Method, path, rec.status, time.Since(started))
			}
			if rec.status >= http.StatusInternalServerError {
				slog.Warn("request failed", "method", r.Method, "path", path, "status", rec.status, "ip", httpx.ClientIP(r), "ms", time.Since(started).Milliseconds())
			}
		}()
		if !a.acquire(rec, path) {
			return
		}
		defer a.release(path)
		a.serve(rec, r)
	})
}

func isPerformanceRequest(r *http.Request) bool {
	return strings.HasSuffix(strings.ToLower(r.URL.Path), "/system/api.php") && r.URL.Query().Get("action") == "performance"
}

func (a *App) acquire(w http.ResponseWriter, path string) bool {
	select {
	case a.requests <- struct{}{}:
	default:
		w.Header().Set("Retry-After", "1")
		httpx.FailStatus(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "服务繁忙，请稍后重试")
		return false
	}
	if path == "/Upload.php" {
		select {
		case a.uploads <- struct{}{}:
		default:
			<-a.requests
			w.Header().Set("Retry-After", "2")
			httpx.FailStatus(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "上传任务繁忙，请稍后重试")
			return false
		}
	}
	return true
}

func (a *App) release(path string) {
	if path == "/Upload.php" {
		<-a.uploads
	}
	<-a.requests
}

func (a *App) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-Token, Authorization, X-Upload-Token, X-Am-App, X-Am-KeyId, X-Am-Ticket, X-Am-Ts, X-Am-Nonce, X-Am-Sign")
		w.WriteHeader(http.StatusNoContent)
		return
	}

	path := a.stripPrefix(r.URL.Path)
	if deniedPath(path) {
		httpx.JSON(w, 403, map[string]any{"code": 403, "msg": "forbidden"})
		return
	}
	r = r.Clone(r.Context())
	r.URL.Path = path
	r.URL.RawPath = ""

	r = security.WithState(r)
	if r.Body != nil && (r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch) && path != "/Upload.php" {
		if r.ContentLength > maxCachedBody {
			httpx.Fail(w, http.StatusRequestEntityTooLarge, "请求体过大")
			return
		}
		nr, body, err := httpx.ReadAndCacheBody(r, maxCachedBody)
		if err != nil {
			httpx.Fail(w, http.StatusRequestEntityTooLarge, "请求体过大")
			return
		}
		r = nr
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
	}
	a.mux.ServeHTTP(w, r)
}

func (a *App) stripPrefix(p string) string {
	for _, prefix := range a.cfg.URLPrefixes {
		if prefix == "" || prefix == "/" {
			continue
		}
		if p == prefix {
			return "/"
		}
		if strings.HasPrefix(p, prefix+"/") {
			p = p[len(prefix):]
			break
		}
	}
	if p == "" {
		return "/"
	}
	return p
}

func deniedPath(p string) bool {
	if p == "/version.json" || p == "/sy/notice.json" {
		return false
	}
	lower := strings.ToLower(p)
	for _, ext := range []string{".txt", ".bak", ".bak2", ".bak3", ".pem", ".log", ".md"} {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return strings.HasSuffix(lower, "/config.php") || strings.HasSuffix(lower, "/upload_token.php")
}

func serveFile(w http.ResponseWriter, r *http.Request, path, ctype string) {
	f, err := os.Open(path)
	if err != nil {
		httpx.JSON(w, 404, map[string]any{"code": 404, "msg": "not found", "path": html.EscapeString(r.URL.Path)})
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		httpx.JSON(w, 404, map[string]any{"code": 404, "msg": "not found", "path": html.EscapeString(r.URL.Path)})
		return
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, st.Name(), st.ModTime(), f)
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	return s.ResponseWriter.Write(b)
}

func (s *statusRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func openKV(ctx context.Context, cfg *config.Config) (cache.KV, error) {
	if cfg.RedisAddr == "" {
		slog.Warn("redis not configured, using in-process cache (security state is not shared)")
		return cache.NewMemory(), nil
	}
	kv, err := cache.NewRedis(ctx, cfg.RedisAddr, cfg.RedisPassword, cfg.RedisDB, cfg.RedisPoolSize)
	if err != nil {
		if os.Getenv("AM_ALLOW_MEMORY") == "1" {
			slog.Warn("redis unavailable, falling back to in-process cache", "err", err)
			return cache.NewMemory(), nil
		}
		return nil, fmt.Errorf("redis: %w", err)
	}
	slog.Info("redis connected", "addr", cfg.RedisAddr)
	return kv, nil
}

func openDB(ctx context.Context, cfg *config.Config) (*sql.DB, error) {
	if cfg == nil || cfg.MySQLDSN == "" {
		slog.Warn("mysql dsn not configured; accounts/rooms/system APIs will return 500")
		return nil, nil
	}
	db, err := sql.Open("mysql", cfg.MySQLDSN)
	if err != nil {
		return nil, err
	}
	maxOpen := cfg.MySQLMaxOpenConns
	if maxOpen <= 0 {
		maxOpen = 8
	}
	maxIdle := cfg.MySQLMaxIdleConns
	if maxIdle < 0 {
		maxIdle = 0
	}
	if maxIdle > maxOpen {
		maxIdle = maxOpen
	}
	db.SetMaxOpenConns(maxOpen)
	db.SetMaxIdleConns(maxIdle)
	db.SetConnMaxLifetime(30 * time.Minute)
	db.SetConnMaxIdleTime(5 * time.Minute)
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("mysql: %w", err)
	}
	return db, nil
}

func (a *App) DB() *sql.DB { return a.db }

func (a *App) Close() error {
	var errs []error
	if a.db != nil {
		errs = append(errs, a.db.Close())
	}
	if a.kv != nil {
		errs = append(errs, a.kv.Close())
	}
	return errors.Join(errs...)
}
