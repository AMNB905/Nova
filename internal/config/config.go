package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config is the process-wide configuration. Values are loaded from an optional
// JSON file (AMMUSIC_CONFIG) and then overridden by environment variables.
type Config struct {
	Addr string `json:"addr"`

	Management      ManagementConfig `json:"management"`
	WindowsServices []string         `json:"windowsServices,omitempty"`

	// URLPrefixes are stripped from incoming paths before routing. Existing
	// clients use both "/Music/qq/api/..." and "/qq/api/...".
	URLPrefixes []string `json:"urlPrefixes"`

	// DataDir holds accounts data, xk snapshots and other runtime files.
	DataDir string `json:"dataDir"`

	MySQLDSN          string `json:"mysqlDsn"`
	MySQLMaxOpenConns int    `json:"mysqlMaxOpenConns"`
	MySQLMaxIdleConns int    `json:"mysqlMaxIdleConns"`

	RedisAddr     string `json:"redisAddr"`
	RedisPassword string `json:"redisPassword"`
	RedisDB       int    `json:"redisDb"`
	RedisPoolSize int    `json:"redisPoolSize"`

	// Low-resource deployment guardrails. Request, pool, and concurrency zero
	// values are replaced by defaults in Load; MemoryLimitMB may be 0 to disable
	// the Go runtime soft memory limit explicitly.
	MemoryLimitMB         int `json:"memoryLimitMb"`
	MaxConcurrentRequests int `json:"maxConcurrentRequests"`
	MaxConcurrentUploads  int `json:"maxConcurrentUploads"`

	// Security mirrors security/config.php.
	Security SecurityConfig `json:"security"`

	Upstream UpstreamConfig `json:"upstream"`

	Qishui QishuiConfig `json:"qishui"`
	Bodian BodianConfig `json:"bodian"`
	Kugou  KugouConfig  `json:"kugou"`

	// Rev 是逆向服务（netease-api / qqmusic-api）的地址。
	Rev RevConfig `json:"rev"`

	// Anich 是影视（AniCh 番剧）源的可选覆盖配置。
	Anich AnichConfig `json:"anich"`

	// MC 是网络小说/漫画抓取模块（/mc/api）的配置。
	MC MediaCrawlerConfig `json:"mc"`

	QQCookie string `json:"qqCookie"`
	WYCookie string `json:"wyCookie"`

	// SY mirrors sy/config.php (aggregated home feeds).
	SY SYConfig `json:"sy"`

	// Accounts mirrors Accounts/config.php (client bootstrap response).
	Accounts AccountsConfig `json:"accounts"`

	// System mirrors System/config.php.
	System SystemConfig `json:"system"`

	// XK holds the static snapshot settings.
	XK XKConfig `json:"xk"`

	FFmpegPath  string `json:"ffmpegPath"`
	UploadToken string `json:"uploadToken"`
	UploadDir   string `json:"uploadDir"`
	AdminToken  string `json:"adminToken"`

	// ShutdownGrace bounds graceful shutdown.
	ShutdownGrace time.Duration `json:"-"`
}

type ManagementConfig struct {
	Address       string `json:"address"`
	CertFile      string `json:"certFile"`
	KeyFile       string `json:"keyFile"`
	ClientCAFile  string `json:"clientCAFile"`
	ReleaseURL    string `json:"releaseURL"`
	PublicKeyFile string `json:"publicKeyFile"`

	// Token enables the public HMAC-authenticated management API. When set,
	// the management listener is plain HTTP for a local reverse proxy and all
	// endpoints require an X-Ops-Signature over the request. This is the
	// "deploy from anywhere" mode; keep the token a strong random secret.
	Token string `json:"token"`

	// SigningKeyFile is the Ed25519 private key used to sign uploaded release
	// bundles. ReleaseDir is where those signed bundles are published; it is
	// also served over /releases/ so deploy can fetch them back.
	SigningKeyFile string `json:"signingKeyFile"`
	ReleaseDir     string `json:"releaseDir"`
}

type SecurityConfig struct {
	AppID           string            `json:"appId"`
	Keyring         map[string]string `json:"keyring"`
	TicketTTL       int               `json:"ticketTtl"`
	SignSkew        int               `json:"signSkew"`
	NonceTTL        int               `json:"nonceTtl"`
	RateWindow      int               `json:"rateWindow"`
	RatePerDevice   int               `json:"ratePerDevice"`
	RatePerIP       int               `json:"ratePerIp"`
	RatePerWeb      int               `json:"ratePerWeb"`
	WebTicketTTL    int               `json:"webTicketTtl"`
	RateStrikes     int               `json:"rateStrikes"`
	BanSeconds      int               `json:"banSeconds"`
	Enforce         bool              `json:"enforce"`
	LegacyGraceUnix int64             `json:"legacyGraceUntil"`
	LegacyRatePerIP int               `json:"legacyRatePerIp"`
	ActKeyDaily     int               `json:"actKeyDaily"`
	ActIPDaily      int               `json:"actIpDaily"`
	ActFPDaily      int               `json:"actFpDaily"`
	AdminToken      string            `json:"adminToken"`
}

type UpstreamConfig struct {
	ConnectTimeout   time.Duration `json:"-"`
	RequestTimeout   time.Duration `json:"-"`
	MaxIdlePerHost   int           `json:"maxIdlePerHost"`
	MaxConnsPerHost  int           `json:"maxConnsPerHost"`
	MaxResponseBytes int64         `json:"maxResponseBytes"`
}

type QishuiConfig struct {
	SignerURL     string `json:"signerUrl"`
	SignerToken   string `json:"signerToken"`
	DeviceID      string `json:"deviceId"`
	StreamToken   string `json:"streamToken"`
	CacheDir      string `json:"cacheDir"`
	MaxAudioBytes int64  `json:"maxAudioBytes"`
	DeviceIDAlt   string `json:"deviceIdAlt"`
}

type BodianConfig struct {
	CredentialsFile string `json:"credentialsFile"`
	AdminTokenFile  string `json:"adminTokenFile"`
	UpstreamBase    string `json:"upstreamBase"`
}

// KugouConfig 是酷狗模块（/kg 概念版、/kugou 酷狗音乐）的本地凭证配置。
// CookieFile 保存酷狗概念版登录 cookie；StandardCookieFile 保存酷狗音乐
// 登录 cookie，留空时与概念版 cookie 同目录下的 cookie_standard.txt。
type KugouConfig struct {
	CookieFile         string `json:"cookieFile"`
	StandardCookieFile string `json:"standardCookieFile"`
	AdminTokenFile     string `json:"adminTokenFile"`
}

// RevConfig 指向 C:\逆向 下两台 Go 逆向服务。
// 留空即视为未启用（转发接口回 503），也可用 REV_NETEASE_BASE /
// REV_QQMUSIC_BASE 环境变量临时覆盖，方便换机器部署。
type RevConfig struct {
	Netease string `json:"netease"` // 例 http://127.0.0.1:18090
	QQMusic string `json:"qqmusic"` // 例 http://127.0.0.1:8080
}

// AnichConfig 是影视（AniCh）模块的可选配置。baseUrl 留空时使用内置上游
// https://anich.sends.eu.org，并通过 GET /check/api 自动发现备用线路。
type AnichConfig struct {
	BaseURL string `json:"baseUrl"`
}

// MediaCrawlerConfig 是网络小说/漫画抓取模块（/mc/api）的配置。
// 内置来源：MangaDex（漫画）、CopyManga（漫画）、Project Gutenberg（公版小说）、
// 笔趣阁345 / 书海阁 / 笔趣阁5 / 书趣阁 / 速读谷（网络小说）；RulesFile 可额外加载 JSON 规则源。
type MediaCrawlerConfig struct {
	// MangaDexLanguages 如 ["en","zh-hk"] 或 ["all"]；空数组关闭 MangaDex。
	MangaDexLanguages      []string `json:"mangadexLanguages"`
	MangaDexDataSaver      bool     `json:"mangadexDataSaver"`
	Mangacopy              bool     `json:"mangacopy"`
	Bzmh                   bool     `json:"bzmh"`
	Mangaread              bool     `json:"mangaread"`
	Biquge345              bool     `json:"biquge345"`
	Shuhaige               bool     `json:"shuhaige"`
	Biquge5                bool     `json:"biquge5"`
	Xshuquge               bool     `json:"xshuquge"`
	Sudugu                 bool     `json:"sudugu"`
	QueryAlias             bool     `json:"queryAlias"`
	Gutenberg              bool     `json:"gutenberg"`
	GutenbergSplitChapters bool     `json:"gutenbergSplitChapters"`
	Demo                   bool     `json:"demo"`
	RulesFile              string   `json:"rulesFile"`
	// DownloadDir 留空时使用 <dataDir>/mc/downloads。
	DownloadDir string `json:"downloadDir"`
}

type SYConfig struct {
	QQCookie string `json:"qqCookie"`
	WYCookie string `json:"wyCookie"`
}

type AccountsConfig struct {
	APIBaseURL                 string `json:"apiBaseUrl"`
	AnnouncementRefreshMinutes int    `json:"announcementRefreshMinutes"`
	CloudLibrary               bool   `json:"cloudLibrary"`
	Downloads                  bool   `json:"downloads"`
	// LegacyDir is the PHP Accounts/data directory imported into MySQL once,
	// when the users table is still empty.
	LegacyDir string `json:"legacyDir"`
}

type SystemConfig struct {
	AdminPassword string `json:"adminPassword"`
}

type XKConfig struct {
	DataDir    string `json:"dataDir"`
	RefreshKey string `json:"refreshKey"`
}

func Default() *Config {
	return &Config{
		Addr:                  "0.0.0.0:8300",
		URLPrefixes:           []string{"/Music"},
		DataDir:               "data",
		RedisAddr:             "",
		RedisPoolSize:         4,
		MySQLMaxOpenConns:     4,
		MySQLMaxIdleConns:     1,
		MemoryLimitMB:         768,
		MaxConcurrentRequests: 16,
		MaxConcurrentUploads:  1,
		Security: SecurityConfig{
			AppID: "am",
			Keyring: map[string]string{
				"k1": "9f2c7a41d8e35b60c1f4a7d92e6b8035f1c8a4d7e2b9063f5a8c1d4e7b2093f6",
			},
			TicketTTL:       604800,
			SignSkew:        300,
			NonceTTL:        600,
			RateWindow:      10,
			RatePerDevice:   60,
			RatePerIP:       150,
			RatePerWeb:      30,
			WebTicketTTL:    43200,
			RateStrikes:     5,
			BanSeconds:      900,
			Enforce:         true,
			LegacyRatePerIP: 30,
			ActKeyDaily:     600,
			ActIPDaily:      8,
			ActFPDaily:      3,
		},
		Upstream: UpstreamConfig{
			ConnectTimeout:   5 * time.Second,
			RequestTimeout:   25 * time.Second,
			MaxIdlePerHost:   4,
			MaxConnsPerHost:  8,
			MaxResponseBytes: 16 << 20,
		},
		Qishui: QishuiConfig{
			SignerURL:     "http://127.0.0.1:8899",
			DeviceID:      "7232527872133272040",
			MaxAudioBytes: 64 << 20,
		},
		Bodian: BodianConfig{
			CredentialsFile: "data/bodian/credentials.json",
			AdminTokenFile:  "data/bodian/admin_token.txt",
			UpstreamBase:    "https://bd-api.kuwo.cn/api/",
		},
		Kugou: KugouConfig{
			CookieFile:     "data/kugou/cookie.txt",
			AdminTokenFile: "data/kugou/admin_token.txt",
		},
		Accounts: AccountsConfig{
			AnnouncementRefreshMinutes: 10,
			CloudLibrary:               true,
			Downloads:                  true,
		},
		MC: MediaCrawlerConfig{
			MangaDexLanguages: []string{"en", "zh-hk"},
			MangaDexDataSaver: true,
			Mangacopy:         true,
			Bzmh:              true,
			Mangaread:         true,
			Biquge345:         true,
			Shuhaige:          true,
			Biquge5:           true,
			Xshuquge:          true,
			Sudugu:            true,
			QueryAlias:        true,
			Gutenberg:         true,
		},
		System: SystemConfig{AdminPassword: ""},
		XK: XKConfig{
			DataDir:    "data/xk",
			RefreshKey: "",
		},
		ShutdownGrace: 20 * time.Second,
	}
}

// Load reads the JSON config file pointed to by AMMUSIC_CONFIG (if any) and
// applies environment overrides.
func Load() (*Config, error) {
	return LoadFile(os.Getenv("AMMUSIC_CONFIG"), "config.json")
}

// LoadFile requires an explicit path to exist. The default file is optional.
func LoadFile(path, defaultPath string) (*Config, error) {
	cfg := Default()
	explicit := path != ""
	if !explicit {
		path = defaultPath
	}
	raw, err := os.ReadFile(path)
	if err == nil {
		if err := json.Unmarshal(raw, cfg); err != nil {
			return nil, fmt.Errorf("parse config %q: %w", path, err)
		}
	} else if explicit || !os.IsNotExist(err) {
		return nil, fmt.Errorf("read config: %w", err)
	}

	env(&cfg.Addr, "AM_ADDR")
	env(&cfg.MySQLDSN, "AM_MYSQL_DSN", "ROOM_DB_DSN")
	env(&cfg.RedisAddr, "AM_REDIS_ADDR")
	env(&cfg.RedisPassword, "AM_REDIS_PASSWORD")
	envInt(&cfg.RedisDB, "AM_REDIS_DB")
	envInt(&cfg.RedisPoolSize, "AM_REDIS_POOL")
	envInt(&cfg.MySQLMaxOpenConns, "AM_MYSQL_MAX_OPEN")
	envInt(&cfg.MySQLMaxIdleConns, "AM_MYSQL_MAX_IDLE")
	envInt(&cfg.MemoryLimitMB, "AM_MEMORY_LIMIT_MB")
	envInt(&cfg.MaxConcurrentRequests, "AM_MAX_CONCURRENT_REQUESTS")
	envInt(&cfg.MaxConcurrentUploads, "AM_MAX_CONCURRENT_UPLOADS")
	env(&cfg.DataDir, "AM_DATA_DIR")
	env(&cfg.QQCookie, "AM_QQ_COOKIE")
	env(&cfg.WYCookie, "AM_WY_COOKIE")
	env(&cfg.FFmpegPath, "AM_FFMPEG")
	env(&cfg.UploadToken, "AM_UPLOAD_TOKEN")
	env(&cfg.UploadDir, "AM_UPLOAD_DIR")
	env(&cfg.AdminToken, "AM_ADMIN_TOKEN")

	env(&cfg.SY.QQCookie, "SY_QQ_COOKIE")
	env(&cfg.SY.WYCookie, "SY_WY_COOKIE")
	env(&cfg.System.AdminPassword, "SYSTEM_ADMIN_PASSWORD")
	env(&cfg.XK.DataDir, "XK_DATA_DIR")
	env(&cfg.XK.RefreshKey, "XK_REFRESH_KEY")
	env(&cfg.Accounts.APIBaseURL, "ACCOUNTS_API_BASE_URL")
	env(&cfg.Accounts.LegacyDir, "AM_LEGACY_ACCOUNTS_DIR")
	env(&cfg.Anich.BaseURL, "ANICH_BASE_URL")

	if v := os.Getenv("MC_MANGADEX_LANGUAGES"); v != "" {
		cfg.MC.MangaDexLanguages = splitCSV(v)
	}
	envBool(&cfg.MC.MangaDexDataSaver, "MC_MANGADEX_DATA_SAVER")
	envBool(&cfg.MC.Mangacopy, "MC_MANGACOPY")
	envBool(&cfg.MC.Bzmh, "MC_BZMH")
	envBool(&cfg.MC.Mangaread, "MC_MANGAREAD")
	envBool(&cfg.MC.Biquge345, "MC_BIQUGE345")
	envBool(&cfg.MC.Shuhaige, "MC_SHUHAIGE")
	envBool(&cfg.MC.Biquge5, "MC_BIQUGE5")
	envBool(&cfg.MC.Xshuquge, "MC_XSHUQUGE")
	envBool(&cfg.MC.Sudugu, "MC_SUDUGU")
	envBool(&cfg.MC.QueryAlias, "MC_QUERY_ALIAS")
	envBool(&cfg.MC.Gutenberg, "MC_GUTENBERG")
	envBool(&cfg.MC.GutenbergSplitChapters, "MC_GUTENBERG_SPLIT")
	envBool(&cfg.MC.Demo, "MC_DEMO")
	env(&cfg.MC.RulesFile, "MC_RULES_FILE")
	env(&cfg.MC.DownloadDir, "MC_DOWNLOAD_DIR")
	cfg.MC.MangaDexLanguages = NormalizeLanguages(cfg.MC.MangaDexLanguages)

	env(&cfg.Qishui.SignerURL, "QISHUI_SIGNER_URL")
	env(&cfg.Qishui.SignerToken, "QISHUI_SIGNER_TOKEN")
	env(&cfg.Qishui.DeviceID, "QISHUI_DEVICE_ID")
	env(&cfg.Qishui.StreamToken, "QISHUI_STREAM_TOKEN")
	env(&cfg.Qishui.CacheDir, "QISHUI_CACHE_DIR")
	envInt64(&cfg.Qishui.MaxAudioBytes, "QISHUI_MAX_AUDIO_BYTES")

	env(&cfg.Bodian.CredentialsFile, "BD_CREDENTIALS_FILE")
	env(&cfg.Bodian.AdminTokenFile, "BD_ADMIN_TOKEN_FILE")

	env(&cfg.Kugou.CookieFile, "KG_COOKIE_FILE")
	env(&cfg.Kugou.StandardCookieFile, "KG_STANDARD_COOKIE_FILE")
	env(&cfg.Kugou.AdminTokenFile, "KG_ADMIN_TOKEN_FILE")

	if p := os.Getenv("AM_URL_PREFIXES"); p != "" {
		cfg.URLPrefixes = splitCSV(p)
	}
	for i := range cfg.URLPrefixes {
		cfg.URLPrefixes[i] = strings.TrimRight(cfg.URLPrefixes[i], "/")
	}
	if cfg.DataDir == "" {
		cfg.DataDir = "data"
	}
	if cfg.MySQLMaxOpenConns <= 0 {
		cfg.MySQLMaxOpenConns = 4
	}
	if cfg.MySQLMaxOpenConns > 64 {
		cfg.MySQLMaxOpenConns = 64
	}
	if cfg.MySQLMaxIdleConns < 0 {
		cfg.MySQLMaxIdleConns = 0
	}
	if cfg.MySQLMaxIdleConns > cfg.MySQLMaxOpenConns {
		cfg.MySQLMaxIdleConns = cfg.MySQLMaxOpenConns
	}
	if cfg.RedisPoolSize <= 0 {
		cfg.RedisPoolSize = 4
	}
	if cfg.RedisPoolSize > 64 {
		cfg.RedisPoolSize = 64
	}
	if cfg.MemoryLimitMB < 0 {
		cfg.MemoryLimitMB = 768
	}
	if cfg.MaxConcurrentRequests <= 0 {
		cfg.MaxConcurrentRequests = 16
	}
	if cfg.MaxConcurrentRequests > 256 {
		cfg.MaxConcurrentRequests = 256
	}
	if cfg.MaxConcurrentUploads <= 0 {
		cfg.MaxConcurrentUploads = 1
	}
	if cfg.MaxConcurrentUploads > 16 {
		cfg.MaxConcurrentUploads = 16
	}
	if cfg.Upstream.MaxIdlePerHost <= 0 {
		cfg.Upstream.MaxIdlePerHost = 4
	}
	if cfg.Upstream.MaxIdlePerHost > 64 {
		cfg.Upstream.MaxIdlePerHost = 64
	}
	if cfg.Upstream.MaxConnsPerHost <= 0 {
		cfg.Upstream.MaxConnsPerHost = 8
	}
	if cfg.Upstream.MaxConnsPerHost > 128 {
		cfg.Upstream.MaxConnsPerHost = 128
	}
	if cfg.Upstream.MaxIdlePerHost > cfg.Upstream.MaxConnsPerHost {
		cfg.Upstream.MaxIdlePerHost = cfg.Upstream.MaxConnsPerHost
	}
	if cfg.Upstream.MaxResponseBytes <= 0 {
		cfg.Upstream.MaxResponseBytes = 16 << 20
	}
	if cfg.Upstream.MaxResponseBytes > 128<<20 {
		cfg.Upstream.MaxResponseBytes = 128 << 20
	}
	if cfg.Qishui.MaxAudioBytes <= 0 {
		cfg.Qishui.MaxAudioBytes = 64 << 20
	}
	if cfg.Qishui.MaxAudioBytes > 256<<20 {
		cfg.Qishui.MaxAudioBytes = 256 << 20
	}
	return cfg, nil
}

func (c *Config) Keyring() map[string]string { return c.Security.Keyring }

func (c *Config) SecretFor(keyID string) (string, bool) {
	s, ok := c.Security.Keyring[keyID]
	return s, ok
}

func env(dst *string, names ...string) {
	for _, n := range names {
		if v := os.Getenv(n); v != "" {
			*dst = v
			return
		}
	}
}

func envInt(dst *int, name string) {
	if v := os.Getenv(name); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			*dst = n
		}
	}
}

func envInt64(dst *int64, name string) {
	if v := os.Getenv(name); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			*dst = n
		}
	}
}

func envBool(dst *bool, name string) {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(name)))
	if v == "" {
		return
	}
	switch v {
	case "1", "true", "yes", "on":
		*dst = true
	case "0", "false", "no", "off":
		*dst = false
	}
}

// NormalizeLanguages cleans MangaDex language codes; "all" expands to every
// hosted language, "none"/"off" disables the source.
func NormalizeLanguages(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, raw := range values {
		lang := strings.ToLower(strings.TrimSpace(raw))
		if lang == "" {
			continue
		}
		if lang == "none" || lang == "off" || lang == "disabled" {
			return nil
		}
		if lang == "all" {
			return []string{"all"}
		}
		if _, ok := seen[lang]; ok {
			continue
		}
		seen[lang] = struct{}{}
		out = append(out, lang)
	}
	return out
}

func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}
