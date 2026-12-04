// Command amconfig migrates the PHP deployment configuration into config.json.
// Run it once after extracting the legacy AMmusic docroot:
//
//	go run ./cmd/amconfig -legacy C:/后端go/_src/backend/docroot/AMmusic
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

func main() {
	legacy := flag.String("legacy", "", "legacy AMmusic docroot")
	out := flag.String("out", "config.json", "output file")
	bodian := flag.String("bodian", "", "legacy bodian data directory")
	flag.Parse()
	if *legacy == "" {
		fmt.Fprintln(os.Stderr, "-legacy is required")
		os.Exit(2)
	}
	cfg, err := build(*legacy, *bodian)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := os.WriteFile(*out, raw, 0o600); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("wrote", *out)
}

func build(root, bodian string) (map[string]any, error) {
	read := func(rel string) string {
		b, _ := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		return string(b)
	}
	sec := read("security/config.php")
	keyring := map[string]string{}
	for _, m := range regexp.MustCompile(`'([^']+)'\s*=>\s*'([0-9a-fA-F]{32,})'`).FindAllStringSubmatch(section(sec, "keyring"), -1) {
		keyring[m[1]] = m[2]
	}
	settings := map[string]any{}
	for _, m := range regexp.MustCompile(`(?m)^\s*'([^']+)'\s*=>\s*([^,\n]+),`).FindAllStringSubmatch(section(sec, "settings"), -1) {
		settings[m[1]] = phpValue(m[2])
	}
	sy := read("sy/config.php")
	syConst := map[string]string{}
	for _, m := range regexp.MustCompile(`const\s+(MUSIC_[A-Z_]+)\s*=\s*'([^']*)'`).FindAllStringSubmatch(sy, -1) {
		syConst[m[1]] = m[2]
	}
	qs := map[string]string{}
	for _, m := range regexp.MustCompile(`'([A-Z_]+)'\s*=>\s*'([^']*)'`).FindAllStringSubmatch(read("qs/qs_config.php"), -1) {
		qs[m[1]] = m[2]
	}
	adminPwd := firstGroup(read("System/config.php"), `const\s+ADMIN_PASSWORD\s*=\s*'([^']*)'`)
	uploadTok := firstGroup(read("Upload.php"), `const\s+UPLOAD_TOKEN\s*=\s*'([^']*)'`)
	xkKey := firstGroup(read("xk/data/refresh_key.php"), `return\s+'([^']*)'`)
	roomCfg := read("src/config.php")
	dbUser := firstGroup(roomCfg, `'room_db_user'\]\s*=\s*getenv\('ROOM_DB_USER'\)\s*\?:\s*'([^']*)'`)
	dbPass := firstGroup(roomCfg, `'room_db_password'\]\s*=\s*getenv\('ROOM_DB_PASSWORD'\)\s*\?:\s*'([^']*)'`)
	dbName := firstGroup(roomCfg, `dbname=([^;']+)`)

	n := func(key string, def int) int {
		if v, ok := settings[key]; ok {
			switch t := v.(type) {
			case int:
				return t
			case string:
				if i, err := strconv.Atoi(t); err == nil {
					return i
				}
			}
		}
		return def
	}
	b := func(key string, def bool) bool {
		if v, ok := settings[key]; ok {
			if t, ok := v.(bool); ok {
				return t
			}
		}
		return def
	}

	cfg := map[string]any{
		"addr":          "0.0.0.0:8300",
		"urlPrefixes":   []string{"/Music"},
		"dataDir":       "data",
		"mysqlDsn":      fmt.Sprintf("%s:%s@tcp(127.0.0.1:3306)/%s?parseTime=true&loc=UTC&charset=utf8mb4", dbUser, dbPass, dbName),
		"redisAddr":     "127.0.0.1:6379",
		"redisPassword": "",
		"redisDb":       0,
		"redisPoolSize": 32,
		"security": map[string]any{
			"appId":            "am",
			"keyring":          keyring,
			"ticketTtl":        n("ticket_ttl", 604800),
			"signSkew":         n("sign_skew", 300),
			"nonceTtl":         n("nonce_ttl", 600),
			"rateWindow":       n("rate_window", 10),
			"ratePerDevice":    n("rate_per_device", 60),
			"ratePerIp":        n("rate_per_ip", 150),
			"ratePerWeb":       n("rate_per_web", 30),
			"webTicketTtl":     n("web_ticket_ttl", 43200),
			"rateStrikes":      n("rate_strikes", 5),
			"banSeconds":       n("ban_seconds", 900),
			"enforce":          b("enforce", true),
			"legacyGraceUntil": n("legacy_grace_until", 0),
			"legacyRatePerIp":  n("legacy_rate_per_ip", 30),
			"actKeyDaily":      n("act_key_daily", 600),
			"actIpDaily":       n("act_ip_daily", 8),
			"actFpDaily":       n("act_fp_daily", 3),
			"adminToken":       str(settings["admin_token"]),
		},
		"upstream": map[string]any{"maxIdlePerHost": 128},
		"qishui": map[string]any{
			"signerUrl":   strDefault(qs["SIGNER_URL"], "http://127.0.0.1:8899"),
			"signerToken": qs["SIGNER_TOKEN"],
			"deviceId":    strDefault(qs["DEVICE_ID"], "7232527872133272040"),
			"streamToken": qs["STREAM_TOKEN"],
			"cacheDir":    "data/qishui/cache",
		},
		"bodian": map[string]any{
			"credentialsFile": "data/bodian/credentials.json",
			"adminTokenFile":  "data/bodian/admin_token.txt",
			"upstreamBase":    "https://bd-api.kuwo.cn/api/",
		},
		"qqCookie": "",
		"wyCookie": "",
		"sy": map[string]any{
			"qqCookie": syConst["MUSIC_QQ_COOKIE"],
			"wyCookie": syConst["MUSIC_NETEASE_COOKIE"],
		},
		"accounts": map[string]any{
			"apiBaseUrl":                 "",
			"announcementRefreshMinutes": 10,
			"cloudLibrary":               true,
			"downloads":                  true,
			"legacyDir":                  legacyAccountsDir(root),
		},
		"system":      map[string]any{"adminPassword": adminPwd},
		"xk":          map[string]any{"dataDir": "data/xk", "refreshKey": xkKey},
		"ffmpegPath":  "ffmpeg",
		"uploadToken": uploadTok,
		"uploadDir":   "data/uploads",
		"adminToken":  str(settings["admin_token"]),
	}

	_ = copyDir(filepath.Join(root, "qq/cookies.txt"), "data/cookies/qqCookie.txt")
	_ = copyDir(filepath.Join(root, "wy/cookie.txt"), "data/cookies/wyCookie.txt")
	_ = copyDir(filepath.Join(root, "wy/cookie_qr.txt"), "data/cookies/wyQrCookie.txt")
	// System/data/cookies.php is the authoritative override store; migrate its
	// values over the placeholder txt files.
	overrides := map[string]string{"qq": "qqCookie", "wy": "wyCookie", "wy_qr": "wyQrCookie"}
	store := read("System/data/cookies.php")
	for _, m := range regexp.MustCompile(`(?s)'(qq|wy|wy_qr)'\s*=>\s*array\s*\([^)]*?'value'\s*=>\s*'([^']*)'`).FindAllStringSubmatch(store, -1) {
		if m[2] != "" {
			_ = os.MkdirAll("data/cookies", 0o755)
			_ = os.WriteFile(filepath.Join("data/cookies", overrides[m[1]]+".txt"), []byte(strings.ReplaceAll(m[2], `\'`, `'`)), 0o600)
		}
	}
	_ = copyDir(filepath.Join(root, "qs/qs_cookie.php"), "data/qishui/cookie.txt")
	if bodian != "" {
		_ = copyDir(filepath.Join(bodian, "data/credentials.json"), "data/bodian/credentials.json")
		_ = copyDir(filepath.Join(bodian, "data/admin_token.txt"), "data/bodian/admin_token.txt")
	}
	return cfg, nil
}

func section(src, name string) string {
	re := regexp.MustCompile(`(?s)'` + regexp.QuoteMeta(name) + `'\s*=>\s*\[(.*?)\n\s*\]`)
	if m := re.FindStringSubmatch(src); m != nil {
		return m[1]
	}
	return ""
}

func phpValue(raw string) any {
	v := strings.TrimSpace(raw)
	if i := strings.Index(v, "//"); i >= 0 {
		v = strings.TrimSpace(v[:i])
	}
	switch v {
	case "true":
		return true
	case "false":
		return false
	}
	if n, err := strconv.Atoi(v); err == nil {
		return n
	}
	return strings.Trim(v, `'"`)
}

func firstGroup(src, pattern string) string {
	if m := regexp.MustCompile(pattern).FindStringSubmatch(src); m != nil {
		return m[1]
	}
	return ""
}

func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func strDefault(v, def string) string {
	if v != "" {
		return v
	}
	return def
}

func copyDir(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0o600)
}

// legacyAccountsDir returns the absolute path of the PHP Accounts/data store so
// the server can import it once into MySQL.
func legacyAccountsDir(root string) string {
	dir := filepath.Join(root, "Accounts", "data")
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return ""
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return dir
	}
	return abs
}
