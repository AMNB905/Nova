// Package system implements the admin backend (PHP /Music/System/api.php and
// /Music/System/admin.php): notices, app release, source cookie management,
// user administration, account migration and the wallpaper (xk) snapshot.
package system

import (
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"ammusic/internal/deps"
	"ammusic/internal/httpx"
)

// shanghai is the timezone used for date('Y-m-d') and date('Y-m-d H:i:s').
var shanghai = time.FixedZone("CST", 8*3600)

type srv struct {
	d   *deps.Deps
	dir string // <DataDir>/system

	mu      sync.Mutex
	ready   bool
	lastErr error
	lastTry time.Time
}

func dataDir(d *deps.Deps) string {
	if d != nil && d.Cfg != nil && strings.TrimSpace(d.Cfg.DataDir) != "" {
		return d.Cfg.DataDir
	}
	return "data"
}

// Register mounts the JSON API and the admin page.
func Register(mux *http.ServeMux, d *deps.Deps) error {
	s := &srv{d: d, dir: filepath.Join(dataDir(d), "system")}
	if d != nil && d.DB != nil {
		_ = s.ensure(context.Background())
	}
	mux.HandleFunc("/System/api.php", s.apiHandler)
	mux.HandleFunc("/System/admin.php", s.adminPage)
	mux.HandleFunc("/System/performance.php", s.performancePage)
	return nil
}

func writeJSON(w http.ResponseWriter, status int, body map[string]any) {
	if body == nil {
		body = map[string]any{}
	}
	httpx.JSON(w, status, body)
}

func writeCode(w http.ResponseWriter, status, code int, message string) {
	writeJSON(w, status, map[string]any{"code": code, "message": message})
}

// dbUnavailable is the shared guard for admin handlers.
func (s *srv) dbUnavailable(w http.ResponseWriter) bool {
	if s.d.DB != nil {
		return false
	}
	writeCode(w, http.StatusInternalServerError, 500, "数据库未配置")
	return true
}

// ---------------------------------------------------------------- schema

const createNotices = `CREATE TABLE IF NOT EXISTS notices (
	id BIGINT NOT NULL PRIMARY KEY,
	title VARCHAR(255) NOT NULL DEFAULT '',
	content MEDIUMTEXT NULL,
	link VARCHAR(1024) NOT NULL DEFAULT '',
	type INT NOT NULL DEFAULT 1,
	enabled TINYINT(1) NOT NULL DEFAULT 1,
	start_at VARCHAR(64) NOT NULL DEFAULT '',
	end_at VARCHAR(64) NOT NULL DEFAULT '',
	sort_order INT NOT NULL DEFAULT 0,
	updated_at VARCHAR(32) NOT NULL DEFAULT ''
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`

const createReleases = `CREATE TABLE IF NOT EXISTS releases (
	id TINYINT NOT NULL PRIMARY KEY,
	version_code INT NOT NULL DEFAULT 1,
	version_name VARCHAR(64) NOT NULL DEFAULT '1.0',
	notes TEXT NULL,
	apk_url VARCHAR(1024) NOT NULL DEFAULT '',
	sha256 CHAR(64) NOT NULL DEFAULT '',
	` + "`force`" + ` TINYINT(1) NOT NULL DEFAULT 0,
	min_supported_version_code INT NOT NULL DEFAULT 1,
	updated_at VARCHAR(32) NOT NULL DEFAULT ''
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`

const createMeta = `CREATE TABLE IF NOT EXISTS system_meta (
	k VARCHAR(64) NOT NULL PRIMARY KEY,
	v VARCHAR(255) NOT NULL DEFAULT ''
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`

const createMigrateLog = `CREATE TABLE IF NOT EXISTS system_migrate_log (
	id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
	at VARCHAR(32) NOT NULL DEFAULT '',
	action VARCHAR(32) NOT NULL DEFAULT '',
	source_id VARCHAR(64) NOT NULL DEFAULT '',
	source_username VARCHAR(128) NOT NULL DEFAULT '',
	target_id VARCHAR(64) NOT NULL DEFAULT '',
	target_username VARCHAR(128) NOT NULL DEFAULT '',
	mode VARCHAR(16) NOT NULL DEFAULT '',
	stats_json TEXT NULL,
	source_deleted TINYINT(1) NOT NULL DEFAULT 0
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`

// seedReleaseSQL 与 upsertReleaseSQL 一样要给保留字 force 加反引号。
const seedReleaseSQL = "INSERT IGNORE INTO releases(id,version_code,version_name,notes,apk_url,sha256,`force`,min_supported_version_code,updated_at) " +
	"VALUES(1,?,?,?,?,?,?,?,?)"

// ensure creates the System tables and seeds them from the legacy files. It is
// retried at most every 10 seconds after a failure.
func (s *srv) ensure(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ready {
		return nil
	}
	if s.lastErr != nil && time.Since(s.lastTry) < 10*time.Second {
		return s.lastErr
	}
	s.lastTry = time.Now()
	err := s.ensureSchema(ctx)
	if err != nil {
		slog.Warn("system: schema init failed", "err", err)
	}
	s.lastErr = err
	s.ready = err == nil
	return err
}

func (s *srv) ensureSchema(ctx context.Context) error {
	db := s.d.DB
	if db == nil {
		return errors.New("database not configured")
	}
	var errs []error
	for _, stmt := range []string{createNotices, createReleases, createMeta, createMigrateLog} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			// Keep going: one broken DDL must not hide the tables after it.
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	// Seeding is claimed through system_meta so restarts never resurrect
	// records an administrator deleted.
	res, err := db.ExecContext(ctx, "INSERT IGNORE INTO system_meta(k,v) VALUES('seeded','1')")
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		if err := s.seed(ctx); err != nil {
			return err
		}
	}
	return nil
}

// seed copies <DataDir>/system/notices.json / release.json (or the legacy
// guarded .php variants) into MySQL.
func (s *srv) seed(ctx context.Context) error {
	if data := readJSONFile(s.storeFile("notices.json")); data != nil {
		version := int64(toInt(data["version"]))
		if version > 0 {
			_, _ = s.d.DB.ExecContext(ctx, "INSERT INTO system_meta(k,v) VALUES('notices_version',?) "+
				"ON DUPLICATE KEY UPDATE v=GREATEST(v, VALUES(v))", int64ToString(version))
		}
		raw, _ := data["items"].([]any)
		for _, item := range raw {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			n := noticeFromMap(m)
			_, err := s.d.DB.ExecContext(ctx,
				"INSERT IGNORE INTO notices(id,title,content,link,type,enabled,start_at,end_at,sort_order,updated_at) "+
					"VALUES(?,?,?,?,?,?,?,?,?,?)",
				n.ID, n.Title, n.Content, n.Link, n.Type, boolToInt(n.Enabled), n.StartAt, n.EndAt, n.Sort, n.UpdatedAt)
			if err != nil {
				return err
			}
		}
	}
	if data := readJSONFile(s.storeFile("release.json")); data != nil {
		rel := releaseFromMap(data)
		_, err := s.d.DB.ExecContext(ctx, seedReleaseSQL,
			rel.VersionCode, rel.VersionName, rel.Notes, rel.APKURL, rel.SHA256, boolToInt(rel.Force),
			rel.MinSupportedVersionCode, nowString())
		if err != nil {
			return err
		}
	}
	return nil
}

// storeFile resolves "notices.json" to a guarded .php file when that is what
// the deployment still uses.
func (s *srv) storeFile(name string) string {
	jsonPath := filepath.Join(s.dir, name)
	phpPath := strings.TrimSuffix(jsonPath, ".json") + ".php"
	if _, err := os.Stat(phpPath); err == nil {
		return phpPath
	}
	return jsonPath
}

const storeGuard = "<?php exit; ?>\n"

// readJSONFile reads a JSON document, stripping the PHP guard prefix.
func readJSONFile(path string) map[string]any {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	text := string(raw)
	if strings.HasPrefix(text, storeGuard) {
		text = strings.TrimPrefix(text, storeGuard)
	} else if strings.HasPrefix(strings.TrimSpace(text), "<?php") {
		// Any other PHP wrapper means the file is not ours to parse.
		idx := strings.Index(text, "?>")
		if idx < 0 {
			return nil
		}
		text = text[idx+2:]
	}
	var out map[string]any
	if json.Unmarshal([]byte(strings.TrimSpace(text)), &out) != nil {
		return nil
	}
	return out
}

// writeJSONFile writes atomically with the PHP guard prefix (never directly
// readable over HTTP).
func (s *srv) writeJSONFile(name string, v any) error {
	if err := os.MkdirAll(s.dir, 0o775); err != nil {
		return err
	}
	encoded, err := json.MarshalIndent(v, "", "    ")
	if err != nil {
		return err
	}
	dest := s.storeFile(name)
	tmp := dest + "." + randomHex(6) + ".tmp"
	if err := os.WriteFile(tmp, append([]byte(storeGuard), encoded...), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// ---------------------------------------------------------------- auth

func (s *srv) adminPassword() string {
	if s.d != nil && s.d.Cfg != nil {
		return s.d.Cfg.System.AdminPassword
	}
	return ""
}

// sessionToken mirrors PHP: sha256(ADMIN_PASSWORD . date('Y-m-d')).
func (s *srv) sessionToken() string {
	if strings.TrimSpace(s.adminPassword()) == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(s.adminPassword() + time.Now().In(shanghai).Format("2006-01-02")))
	return hex.EncodeToString(sum[:])
}

func (s *srv) requireAdmin(w http.ResponseWriter, r *http.Request) bool {
	given := r.Header.Get("X-Token")
	if strings.TrimSpace(s.adminPassword()) != "" && given != "" && subtle.ConstantTimeCompare([]byte(given), []byte(s.sessionToken())) == 1 {
		return true
	}
	writeCode(w, http.StatusUnauthorized, 401, "未授权，请先登录")
	return false
}

// ---------------------------------------------------------------- helpers

func toInt(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return i
		}
	case string:
		var out int64
		for _, c := range n {
			if c < '0' || c > '9' {
				continue
			}
			out = out*10 + int64(c-'0')
		}
		return out
	}
	return 0
}

func toBool(v any) bool {
	switch b := v.(type) {
	case bool:
		return b
	case float64:
		return b != 0
	case string:
		s := strings.ToLower(strings.TrimSpace(b))
		return s == "1" || s == "true" || s == "yes" || s == "on"
	}
	return false
}

func toStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func int64ToString(n int64) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func nowString() string { return time.Now().In(shanghai).Format("2006-01-02 15:04:05") }

func nowTime() time.Time { return time.Now() }

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		for i := range b {
			b[i] = byte(time.Now().UnixNano() >> uint((i%8)*8))
		}
	}
	return hex.EncodeToString(b)
}

// md5hex8 mirrors substr(md5($s), 0, 8) used for import namespaces.
func md5hex8(s string) string {
	sum := md5.Sum([]byte(s))
	return hex.EncodeToString(sum[:])[:8]
}

func parseTimeFlexible(v string) (time.Time, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return time.Time{}, false
	}
	layouts := []string{
		"2006-01-02 15:04:05",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05.000",
		time.RFC3339,
		time.RFC3339Nano,
		"2006-01-02T15:04:05",
		"2006-01-02",
	}
	for _, l := range layouts {
		if t, err := time.Parse(l, v); err == nil {
			return t, true
		}
	}
	if n, err := parseInt64(v); err == nil {
		return time.Unix(n, 0), true
	}
	return time.Time{}, false
}

func parseInt64(v string) (int64, error) {
	var out int64
	if v == "" {
		return 0, errors.New("empty")
	}
	neg := false
	for i, c := range v {
		if i == 0 && (c == '-' || c == '+') {
			neg = c == '-'
			continue
		}
		if c < '0' || c > '9' {
			return 0, errors.New("not a number")
		}
		out = out*10 + int64(c-'0')
	}
	if neg {
		out = -out
	}
	return out, nil
}

// isoUTC mirrors PHP's gmdate('c').
func isoUTC(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05+00:00") }

// tableExists / tableColumns support defensive queries against tables owned by
// the Accounts module (authored in parallel, schema not fixed here).
func (s *srv) tableExists(ctx context.Context, name string) bool {
	var n int
	err := s.d.DB.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME=?", name).Scan(&n)
	return err == nil && n > 0
}

func (s *srv) tableColumns(ctx context.Context, name string) map[string]string {
	out := map[string]string{}
	rows, err := s.d.DB.QueryContext(ctx,
		"SELECT COLUMN_NAME, DATA_TYPE FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME=?", name)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var col, typ string
		if rows.Scan(&col, &typ) == nil {
			out[strings.ToLower(col)] = strings.ToLower(typ)
		}
	}
	return out
}

// queryRows returns every row as a lowercase column -> string map.
func (s *srv) queryRows(ctx context.Context, query string, args ...any) ([]map[string]string, error) {
	rows, err := s.d.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := make([]map[string]string, 0, 16)
	for rows.Next() {
		vals := make([]sql.NullString, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		m := make(map[string]string, len(cols))
		for i, c := range cols {
			m[strings.ToLower(c)] = vals[i].String
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func pick(m map[string]string, names ...string) string {
	for _, n := range names {
		if v, ok := m[n]; ok && strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func hasAny(columns map[string]string, names ...string) string {
	for _, n := range names {
		if _, ok := columns[n]; ok {
			return n
		}
	}
	return ""
}
