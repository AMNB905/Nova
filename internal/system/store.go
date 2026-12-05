package system

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// notice is the admin representation of a System notice.
type notice struct {
	ID        int64  `json:"id"`
	Title     string `json:"title"`
	Content   string `json:"content"`
	Link      string `json:"link"`
	Type      int64  `json:"type"`
	Enabled   bool   `json:"enabled"`
	StartAt   string `json:"startAt"`
	EndAt     string `json:"endAt"`
	Sort      int64  `json:"sort"`
	UpdatedAt string `json:"updatedAt"`
}

type publicNotice struct {
	ID        int64  `json:"id"`
	Title     string `json:"title"`
	Content   string `json:"content"`
	Link      string `json:"link"`
	Type      int64  `json:"type"`
	UpdatedAt string `json:"updatedAt"`
}

type release struct {
	VersionCode             int64  `json:"versionCode"`
	VersionName             string `json:"versionName"`
	Notes                   string `json:"notes"`
	APKURL                  string `json:"apkUrl"`
	SHA256                  string `json:"sha256"`
	Force                   bool   `json:"force"`
	MinSupportedVersionCode int64  `json:"minSupportedVersionCode"`
}

func noticeFromMap(m map[string]any) notice {
	n := notice{
		ID:        toInt(m["id"]),
		Title:     strings.TrimSpace(toStr(m["title"])),
		Content:   toStr(m["content"]),
		Link:      strings.TrimSpace(toStr(m["link"])),
		Type:      toInt(m["type"]),
		Enabled:   true,
		StartAt:   strings.TrimSpace(toStr(m["startAt"])),
		EndAt:     strings.TrimSpace(toStr(m["endAt"])),
		Sort:      toInt(m["sort"]),
		UpdatedAt: strings.TrimSpace(toStr(m["updatedAt"])),
	}
	if v, ok := m["enabled"]; ok {
		n.Enabled = toBool(v)
	}
	if n.Type <= 0 {
		n.Type = 1
	}
	if n.UpdatedAt == "" {
		n.UpdatedAt = nowString()
	}
	return n
}

func releaseFromMap(m map[string]any) release {
	rel := release{
		VersionCode:             toInt(m["versionCode"]),
		VersionName:             strings.TrimSpace(toStr(m["versionName"])),
		Notes:                   toStr(m["notes"]),
		APKURL:                  strings.TrimSpace(toStr(m["apkUrl"])),
		SHA256:                  strings.TrimSpace(strings.ToLower(toStr(m["sha256"]))),
		Force:                   toBool(m["force"]),
		MinSupportedVersionCode: toInt(m["minSupportedVersionCode"]),
	}
	if rel.VersionCode <= 0 {
		rel.VersionCode = 1
	}
	if rel.VersionName == "" {
		rel.VersionName = int64ToString(rel.VersionCode)
	}
	if rel.MinSupportedVersionCode <= 0 {
		rel.MinSupportedVersionCode = 1
	}
	return rel
}

// ---------------------------------------------------------------- notices

// loadNotices returns the stored version plus every notice, newest sort last.
// Without a database it falls back to the seeded files so the public endpoint
// keeps working in a file-only deployment.
func (s *srv) loadNotices(ctx context.Context) (int64, []notice, error) {
	if s.d.DB == nil {
		version, items := s.noticesFromFile()
		return version, items, nil
	}
	rows, err := s.d.DB.QueryContext(ctx,
		"SELECT id,title,COALESCE(content,''),link,type,enabled,start_at,end_at,sort_order,updated_at "+
			"FROM notices ORDER BY sort_order ASC, id ASC")
	if err != nil {
		return 0, nil, err
	}
	defer rows.Close()
	items := make([]notice, 0, 8)
	for rows.Next() {
		var n notice
		var enabled int
		if err := rows.Scan(&n.ID, &n.Title, &n.Content, &n.Link, &n.Type, &enabled,
			&n.StartAt, &n.EndAt, &n.Sort, &n.UpdatedAt); err != nil {
			return 0, nil, err
		}
		n.Enabled = enabled != 0
		items = append(items, n)
	}
	if err := rows.Err(); err != nil {
		return 0, nil, err
	}
	version, err := s.metaInt(ctx, "notices_version")
	if err != nil {
		return 0, nil, err
	}
	return version, items, nil
}

func (s *srv) noticesFromFile() (int64, []notice) {
	data := readJSONFile(s.storeFile("notices.json"))
	if data == nil {
		return 0, []notice{}
	}
	version := toInt(data["version"])
	raw, _ := data["items"].([]any)
	items := make([]notice, 0, len(raw))
	for _, it := range raw {
		if m, ok := it.(map[string]any); ok {
			items = append(items, noticeFromMap(m))
		}
	}
	return version, items
}

func (s *srv) metaInt(ctx context.Context, key string) (int64, error) {
	var v string
	err := s.d.DB.QueryRowContext(ctx, "SELECT v FROM system_meta WHERE k=?", key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n, _ := parseInt64(strings.TrimSpace(v))
	return n, nil
}

// bumpNoticesVersion increments the change counter inside tx and returns the
// new value.
func bumpNoticesVersion(ctx context.Context, tx *sql.Tx) (int64, error) {
	res, err := tx.ExecContext(ctx,
		"INSERT INTO system_meta(k,v) VALUES('notices_version','1') ON DUPLICATE KEY UPDATE v=CAST(CAST(v AS UNSIGNED)+1 AS CHAR)")
	if err != nil {
		return 0, err
	}
	if _, err := res.RowsAffected(); err != nil {
		return 0, err
	}
	var v string
	if err := tx.QueryRowContext(ctx, "SELECT v FROM system_meta WHERE k='notices_version'").Scan(&v); err != nil {
		return 0, err
	}
	n, _ := parseInt64(strings.TrimSpace(v))
	return n, nil
}

// saveNotice writes one item inside a transaction and bumps the version.
func (s *srv) saveNotice(ctx context.Context, n notice) (int64, error) {
	tx, err := s.d.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	// Lock the version row first so concurrent administrators serialise.
	if _, err := tx.ExecContext(ctx,
		"INSERT IGNORE INTO system_meta(k,v) VALUES('notices_version','0')"); err != nil {
		return 0, err
	}
	var ignored string
	if err := tx.QueryRowContext(ctx,
		"SELECT v FROM system_meta WHERE k='notices_version' FOR UPDATE").Scan(&ignored); err != nil {
		return 0, err
	}
	n.UpdatedAt = nowString()
	insert := n.ID == 0
	if n.ID > 0 {
		res, err := tx.ExecContext(ctx,
			"UPDATE notices SET title=?,content=?,link=?,type=?,enabled=?,start_at=?,end_at=?,sort_order=?,updated_at=? WHERE id=?",
			n.Title, n.Content, n.Link, n.Type, boolToInt(n.Enabled), n.StartAt, n.EndAt, n.Sort, n.UpdatedAt, n.ID)
		if err != nil {
			return 0, err
		}
		// PHP replaces the matching item; a stale id becomes a new item with
		// the next free id.
		insert = false
		if affected, _ := res.RowsAffected(); affected == 0 {
			insert = true
		}
	}
	if insert {
		var maxID sql.NullInt64
		if err := tx.QueryRowContext(ctx, "SELECT MAX(id) FROM notices").Scan(&maxID); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO notices(id,title,content,link,type,enabled,start_at,end_at,sort_order,updated_at) "+
				"VALUES(?,?,?,?,?,?,?,?,?,?)",
			maxID.Int64+1, n.Title, n.Content, n.Link, n.Type, boolToInt(n.Enabled), n.StartAt, n.EndAt, n.Sort, n.UpdatedAt); err != nil {
			return 0, err
		}
	}
	version, err := bumpNoticesVersion(ctx, tx)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return version, nil
}

// toggleNotice stores the requested enabled flag and bumps the version;
// ok=false when the notice is missing.
func (s *srv) toggleNotice(ctx context.Context, id int64, enabled bool) (int64, bool, error) {
	tx, err := s.d.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx,
		"UPDATE notices SET enabled=?, updated_at=? WHERE id=?", boolToInt(enabled), nowString(), id)
	if err != nil {
		return 0, false, err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return 0, false, nil
	}
	version, err := bumpNoticesVersion(ctx, tx)
	if err != nil {
		return 0, false, err
	}
	if err := tx.Commit(); err != nil {
		return 0, false, err
	}
	return version, true, nil
}

func (s *srv) deleteNotice(ctx context.Context, id int64) (int64, bool, error) {
	tx, err := s.d.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, "DELETE FROM notices WHERE id=?", id)
	if err != nil {
		return 0, false, err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return 0, false, nil
	}
	version, err := bumpNoticesVersion(ctx, tx)
	if err != nil {
		return 0, false, err
	}
	if err := tx.Commit(); err != nil {
		return 0, false, err
	}
	return version, true, nil
}

// reorderNotice swaps one position and rewrites sort_order = 1..n.
func (s *srv) reorderNotice(ctx context.Context, id int64, dir string) (int64, string, error) {
	tx, err := s.d.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, "SELECT id FROM notices ORDER BY sort_order ASC, id ASC FOR UPDATE")
	if err != nil {
		return 0, "", err
	}
	ids := make([]int64, 0, 16)
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			rows.Close()
			return 0, "", err
		}
		ids = append(ids, v)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, "", err
	}
	idx := -1
	for i, v := range ids {
		if v == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return 0, "", errors.New("not found")
	}
	target := idx - 1
	if dir != "up" {
		target = idx + 1
	}
	if target < 0 || target >= len(ids) {
		return 0, "已在边界", nil
	}
	ids[idx], ids[target] = ids[target], ids[idx]
	now := nowString()
	for i, v := range ids {
		if _, err := tx.ExecContext(ctx, "UPDATE notices SET sort_order=?, updated_at=? WHERE id=?", i+1, now, v); err != nil {
			return 0, "", err
		}
	}
	version, err := bumpNoticesVersion(ctx, tx)
	if err != nil {
		return 0, "", err
	}
	if err := tx.Commit(); err != nil {
		return 0, "", err
	}
	return version, "", nil
}

// ---------------------------------------------------------------- release

// "force" 是 MySQL 保留字，SQL 里必须加反引号，否则 1064 语法错误。
const selectReleaseSQL = "SELECT version_code,version_name,COALESCE(notes,''),apk_url,sha256,`force`,min_supported_version_code " +
	"FROM releases WHERE id=1"

const upsertReleaseSQL = "INSERT INTO releases(id,version_code,version_name,notes,apk_url,sha256,`force`,min_supported_version_code,updated_at) " +
	"VALUES(1,?,?,?,?,?,?,?,?) ON DUPLICATE KEY UPDATE version_code=VALUES(version_code)," +
	"version_name=VALUES(version_name),notes=VALUES(notes),apk_url=VALUES(apk_url),sha256=VALUES(sha256)," +
	"`force`=VALUES(`force`),min_supported_version_code=VALUES(min_supported_version_code),updated_at=VALUES(updated_at)"

func (s *srv) loadRelease(ctx context.Context) (release, error) {
	if s.d.DB == nil {
		return s.releaseFromFile(), nil
	}
	var rel release
	var force int
	err := s.d.DB.QueryRowContext(ctx, selectReleaseSQL).Scan(&rel.VersionCode, &rel.VersionName, &rel.Notes, &rel.APKURL,
		&rel.SHA256, &force, &rel.MinSupportedVersionCode)
	if errors.Is(err, sql.ErrNoRows) {
		fallback := s.releaseFromFile()
		if fallback.VersionCode <= 0 {
			fallback = release{VersionCode: 1, VersionName: "1.0", MinSupportedVersionCode: 1}
		}
		return fallback, nil
	}
	if err != nil {
		return release{}, err
	}
	rel.Force = force != 0
	if rel.VersionName == "" {
		rel.VersionName = int64ToString(rel.VersionCode)
	}
	if rel.MinSupportedVersionCode <= 0 {
		rel.MinSupportedVersionCode = 1
	}
	return rel, nil
}

func (s *srv) releaseFromFile() release {
	data := readJSONFile(s.storeFile("release.json"))
	if data == nil {
		return release{VersionCode: 1, VersionName: "1.0", MinSupportedVersionCode: 1}
	}
	return releaseFromMap(data)
}

func (s *srv) saveRelease(ctx context.Context, rel release) error {
	tx, err := s.d.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(ctx, upsertReleaseSQL,
		rel.VersionCode, rel.VersionName, rel.Notes, rel.APKURL, rel.SHA256, boolToInt(rel.Force),
		rel.MinSupportedVersionCode, nowString())
	if err != nil {
		return err
	}
	return tx.Commit()
}

// ---------------------------------------------------------------- migrate log

type migrateLogEntry struct {
	At            string
	Action        string
	SourceID      string
	SourceName    string
	TargetID      string
	TargetName    string
	Mode          string
	Stats         map[string]any
	SourceDeleted bool
}

func (s *srv) appendMigrateLog(ctx context.Context, e migrateLogEntry) {
	if s.d.DB == nil {
		return
	}
	stats, _ := marshalJSON(e.Stats)
	_, _ = s.d.DB.ExecContext(ctx,
		"INSERT INTO system_migrate_log(at,action,source_id,source_username,target_id,target_username,mode,stats_json,source_deleted) "+
			"VALUES(?,?,?,?,?,?,?,?,?)",
		time.Now().In(shanghai).Format("2006-01-02 15:04:05"), e.Action, e.SourceID, e.SourceName,
		e.TargetID, e.TargetName, e.Mode, stats, boolToInt(e.SourceDeleted))
}

func (s *srv) loadMigrateLog(ctx context.Context, limit int) ([]map[string]any, error) {
	if s.d.DB == nil {
		return []map[string]any{}, nil
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.d.DB.QueryContext(ctx,
		"SELECT at,action,source_id,source_username,target_id,target_username,mode,COALESCE(stats_json,'{}'),source_deleted "+
			"FROM system_migrate_log ORDER BY id DESC LIMIT ?", limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]map[string]any, 0, limit)
	for rows.Next() {
		var at, action, srcID, srcName, dstID, dstName, mode, stats string
		var deleted int
		if err := rows.Scan(&at, &action, &srcID, &srcName, &dstID, &dstName, &mode, &stats, &deleted); err != nil {
			return nil, err
		}
		var statsMap map[string]any
		if unmarshalJSON(stats, &statsMap) != nil || statsMap == nil {
			statsMap = map[string]any{}
		}
		out = append(out, map[string]any{
			"at":            at,
			"action":        action,
			"source":        map[string]any{"id": srcID, "username": srcName},
			"target":        map[string]any{"id": dstID, "username": dstName},
			"mode":          mode,
			"stats":         statsMap,
			"sourceDeleted": deleted != 0,
		})
	}
	return out, rows.Err()
}
