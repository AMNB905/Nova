package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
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
	"ammusic/internal/quality"
	"ammusic/internal/rooms"
	"ammusic/internal/security"
	"ammusic/internal/source/ac"
	"ammusic/internal/source/bd"
	"ammusic/internal/source/kg"
	"ammusic/internal/source/mc"
	"ammusic/internal/source/qq"
	"ammusic/internal/source/qs"
	"ammusic/internal/source/rev"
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
	cfg *config.Config
	kv  cache.KV
	db  *sql.DB
	d   *deps.Deps
	mux *http.ServeMux
	// accMux 只承载账户服务：accounts.xiaorou.top 以及 /Accounts/ 前缀的请求走它，
	// 这样账户服务的根路径（/api.php、/avatars、/voice）不会和房间服务的同名路由打架。
	accMux    *http.ServeMux
	store     *cookie.Store
	metrics   *monitor.Monitor
	requests  chan struct{}
	uploads   chan struct{}
	mvPublish *mvPublisher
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
	// A credential saved while KV was unavailable only reached the file mirror;
	// converge both sides so the deployment never keeps serving the old value.
	go func() {
		syncCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		for _, err := range store.Sync(syncCtx) {
			slog.Warn("credential sync failed", "err", err)
		}
	}()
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
		mvPublish: newMVPublish(),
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
		{"quality", quality.RegisterEndpoint},
		{"qq", qq.Register},
		{"wy", wy.Register},
		{"qs", qs.Register},
		{"bd", bd.Register},
		{"kg", kg.Register},
		{"sy", sy.Register},
		{"xk", xk.Register},
		{"sv", sv.Register},
		// 影视（AniCh 番剧解析）模块，见 internal/source/ac 与 C:\default-workspace\anich
		{"ac", ac.Register},
		// 网络小说 / 漫画抓取模块（原 C:\漫画小说），见 internal/source/mc
		{"mc", mc.Register},
		// 逆向服务（C:\逆向 的 netease-api / qqmusic-api）转发，见 internal/source/rev
		{"rev", rev.Register},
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
	kg.StartAutoCheckIn(ctx)
	bd.StartAutoCheckIn(ctx)
	qq.StartAutoRefresh(ctx, a.d)

	// 账户服务独立挂一套 mux：根路径直出 /api.php、/avatars、/voice，
	// 与旧账户服务的 URL 完全一致，隧道不用改路径。
	a.accMux = http.NewServeMux()
	if err := accounts.Register(a.accMux, a.d); err != nil {
		slog.Error("module register failed", "module", "accounts", "err", err)
	}

	a.mux.Handle("/security/activate.php", a.d.Guard.ActivateHandler(a.cfg.Security))
	a.static()
}

func (a *App) static() {
	data := a.cfg.DataDir
	a.mux.HandleFunc("/", a.serveRoot)
	// 官网别名：/index.html 与 /site 始终返回官网；/health 始终返回服务信息 JSON。
	a.mux.HandleFunc("/index.html", a.serveSiteIndex)
	a.mux.HandleFunc("/site", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/", http.StatusMovedPermanently)
	})
	a.mux.HandleFunc("/site/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/site/" && r.URL.Path != "/site/index.html" {
			a.notFound(w, r)
			return
		}
		a.serveSiteIndex(w, r)
	})
	a.mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		writeServiceInfo(w)
	})
	a.mux.HandleFunc("/version.json", func(w http.ResponseWriter, r *http.Request) {
		// 老客户端仍会读 /version.json；统一回主清单，避免历史文件里残留
		// 第三方仓库地址或过旧版本。
		serveManifest(w, r, filepath.Join(data, "update", "update.json"))
	})
	// 应用内更新的主路线：清单与安装包都放在自家服务器上。
	// 走自家 8300 直出，不再经过 GitHub 的 302 跳对象存储，也就没有「下到一半断流」。
	a.mux.HandleFunc("/update.json", func(w http.ResponseWriter, r *http.Request) {
		serveManifest(w, r, filepath.Join(data, "update", "update.json"))
	})
	a.mux.HandleFunc("/dl/", func(w http.ResponseWriter, r *http.Request) {
		if !serveDownload(w, r, data) {
			a.notFound(w, r)
		}
	})
	for _, dir := range []string{"guide", "Musiccard", "releases"} {
		a.mux.Handle("/"+dir+"/", http.StripPrefix("/"+dir+"/", http.FileServer(http.Dir(filepath.Join(data, dir)))))
	}
	// 云端歌词 MV 静态资源（效果清单、独立效果脚本、画廊与 WebView 播放器）。
	a.mux.HandleFunc("/mv/", a.serveMV)
	a.mux.HandleFunc("/mv", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/mv/", http.StatusMovedPermanently)
	})
	// 原版 Folia 歌词 MV Web 产物与 Nova 分包清单（资源按模式按需下载）。
	a.mux.HandleFunc("/visualizer-web/", a.serveVisualizerWeb)
	a.mux.HandleFunc("/visualizer-web", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/visualizer-web/", http.StatusPermanentRedirect)
	})
	// 工作进程侧的有签名 MV 资源发布入口；启动器尚未升级时也可直接向 8300 上传。
	a.mux.HandleFunc(mvPublishPath, a.handleMVPublish)
	a.mux.HandleFunc(visualizerWebPublishPath, a.handleVisualizerWebPublish)
}

// serveDownload 直出安装包：只认 data/dl 下的 .apk，路径里不许带分隔符，
// 免得有人拿它当任意文件读取。http.ServeContent 会自己处理 Content-Length 与 Range。
func serveDownload(w http.ResponseWriter, r *http.Request, dataDir string) bool {
	name := strings.TrimPrefix(r.URL.Path, "/dl/")
	if name == "" || strings.ContainsAny(name, "/\\") || strings.Contains(name, "..") ||
		!strings.HasSuffix(strings.ToLower(name), ".apk") {
		return false
	}
	path := filepath.Join(dataDir, "dl", name)
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		return false
	}
	w.Header().Set("Content-Type", "application/vnd.android.package-archive")
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, st.Name(), st.ModTime(), f)
	return true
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

// isAccountsHost 判断请求是否来自账户服务域名（accounts.xiaorou.top 等）。
func isAccountsHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if i := strings.IndexByte(h, ':'); i >= 0 {
		h = h[:i]
	}
	return h == "accounts.xiaorou.top" || strings.HasPrefix(h, "accounts.")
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
	// 账户服务分流：主机名 accounts.* 或 /Accounts/ 前缀都交给账户 mux。
	if a.accMux != nil && (isAccountsHost(r.Host) || strings.HasPrefix(path, "/Accounts/")) {
		ar := r.Clone(r.Context())
		ar.URL.Path = path
		ar.URL.RawPath = ""
		a.accMux.ServeHTTP(w, ar)
		return
	}
	if deniedPath(path) {
		httpx.JSON(w, 403, map[string]any{"code": 403, "msg": "forbidden"})
		return
	}
	r = r.Clone(r.Context())
	r.URL.Path = path
	r.URL.RawPath = ""

	r = security.WithState(r)
	if r.Body != nil && (r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch) && path != "/Upload.php" && path != mvPublishPath && path != visualizerWebPublishPath {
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

// serveManifest 输出更新清单，并剥掉历史遗留的第三方仓库兜底地址。
// 这样即使发布端仍是旧版本写入了 fallback，客户端也永远看不到仓库地址。
func serveManifest(w http.ResponseWriter, r *http.Request, path string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		httpx.JSON(w, 404, map[string]any{"code": 404, "msg": "not found", "path": html.EscapeString(r.URL.Path)})
		return
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err == nil {
		stripManifestFallback(doc)
		if latest, ok := doc["latest"].(map[string]any); ok {
			if u, ok := latest["url"].(string); ok && strings.Contains(u, "github.com/") {
				asset, _ := latest["asset"].(string)
				if asset == "" {
					asset = "Nova-latest.apk"
				}
				latest["url"] = "https://music.xiaorou.top/dl/" + asset
			}
		}
		if out, err := json.MarshalIndent(doc, "", "  "); err == nil {
			raw = append(out, '\n')
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, "update.json", time.Now(), bytes.NewReader(raw))
}

func stripManifestFallback(v any) {
	switch x := v.(type) {
	case map[string]any:
		delete(x, "fallback")
		for _, val := range x {
			stripManifestFallback(val)
		}
	case []any:
		for _, val := range x {
			stripManifestFallback(val)
		}
	}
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
