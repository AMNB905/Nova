package accounts

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"ammusic/internal/testdb"
)

func migrationPayload(name string) map[string]any {
	return map[string]any{"schema": 1, "exportedAt": "2026-01-01T00:00:00Z", "profile": map[string]any{"username": name}, "library": map[string]any{"playlists": []any{map[string]any{"id": "p1", "name": "Fixture", "public": true, "songs": []any{map[string]any{"id": 123, "source": "qq"}}}}, "favorites": []any{map[string]any{"id": 123, "source": "qq"}}}, "history": map[string]any{"totals": map[string]any{"listenSec": 60, "playCount": 1}, "items": []any{map[string]any{"source": "qq", "id": 123, "count": 1, "listenSec": 60, "lastAt": 1}}}, "social": map[string]any{"friendUids": []any{}, "likesReceived": []any{}, "visits": []any{}}}
}
func validPayload(t *testing.T, name string) map[string]any {
	t.Helper()
	d, e := ValidateMigrationPayload(migrationPayload(name))
	if e != nil {
		t.Fatal(e)
	}
	return d
}
func TestMigrationPayloadValidation(t *testing.T) {
	d := validPayload(t, "source")
	if got := str(asMap(asSlice(asMap(d["library"])["favorites"])[0]), "id"); got != "123" {
		t.Fatalf("numeric ID became %q", got)
	}
	cases := []struct {
		name   string
		change func(map[string]any)
	}{
		{"string schema", func(d map[string]any) { d["schema"] = "schema1" }},
		{"missing library", func(d map[string]any) { delete(d, "library") }},
		{"null array", func(d map[string]any) { asMap(d["library"])["favorites"] = nil }},
		{"wrong playlists", func(d map[string]any) { asMap(d["library"])["playlists"] = map[string]any{} }},
		{"empty song", func(d map[string]any) { asMap(d["library"])["favorites"] = []any{map[string]any{}} }},
		{"negative count", func(d map[string]any) { asMap(asSlice(asMap(d["history"])["items"])[0])["count"] = -1 }},
		{"fraction", func(d map[string]any) { asMap(asSlice(asMap(d["history"])["items"])[0])["listenSec"] = 1.5 }},
		{"overflow", func(d map[string]any) { asMap(asSlice(asMap(d["history"])["items"])[0])["count"] = int64(1) << 40 }},
		{"long profile", func(d map[string]any) { asMap(d["profile"])["nickname"] = strings.Repeat("字", 65) }},
		{"social type", func(d map[string]any) { asMap(d["social"])["visits"] = map[string]any{} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := migrationPayload("source")
			tc.change(d)
			if _, e := ValidateMigrationPayload(d); !errors.Is(e, ErrInvalidMigration) {
				t.Fatalf("got %v", e)
			}
		})
	}
	if _, e := ValidateMigrationPayload(map[string]any{"schema": 1}); !errors.Is(e, ErrInvalidMigration) {
		t.Fatal("empty backup accepted")
	}
	if _, e := ValidateMigrationPayload(map[string]any{"data": migrationPayload("wrapped")}); e != nil {
		t.Fatal(e)
	}
}
func TestMigrationNamespaceAndIncrementalLibrary(t *testing.T) {
	a, b := validPayload(t, "first"), validPayload(t, "second")
	oa, ob := migrationOrigin(a, ""), migrationOrigin(b, "")
	if MigrationNamespace(oa) == MigrationNamespace(ob) {
		t.Fatal("different backups share namespace")
	}
	if migrationPlaylistID("uid:abcdef01", "long!") == migrationPlaylistID("uid:abcdef02", "long!") {
		t.Fatal("UID prefix collision")
	}
	if migrationPlaylistID(oa, strings.Repeat("a", 24)+"x") == migrationPlaylistID(oa, strings.Repeat("a", 24)+"y") {
		t.Fatal("truncated ID collision")
	}
	if len(migrationPlaylistID(oa, strings.Repeat("字", 64))) > 64 {
		t.Fatal("mapped ID exceeds SQL limit")
	}
	lib, stats := migrationLibrary(defaultLibrary(), a, oa, "merge")
	if stats["playlists"] != 1 || str(lib.playlists[0].raw, "id") == "p1" || boolVal(lib.playlists[0].raw["public"]) {
		t.Fatalf("bad mapping/private state: %#v", lib.toMap())
	}
	lib2, stats := migrationLibrary(lib, a, oa, "merge")
	if stats["playlists"] != 0 || stats["favorites"] != 0 || !sameMigrationJSON(lib.toMap(), lib2.toMap()) {
		t.Fatalf("repeat import changed data: %#v", stats)
	}
	p := asMap(asSlice(asMap(a["library"])["playlists"])[0])
	p["songs"] = append(asSlice(p["songs"]), map[string]any{"source": "qq", "id": "new"})
	lib3, stats := migrationLibrary(lib2, a, oa, "merge")
	if len(lib3.playlists[0].songs) != 2 || stats["playlists"] != 1 {
		t.Fatal("incremental song was skipped")
	}
	lib4, _ := migrationLibrary(lib3, b, ob, "merge")
	if len(lib4.playlists) != 2 {
		t.Fatal("different backup swallowed")
	}
}
func TestMigrationReplaceTombstones(t *testing.T) {
	d := validPayload(t, "source")
	origin := migrationOrigin(d, "")
	id := migrationPlaylistID(origin, "p1")
	lib := defaultLibrary()
	lib.playlists = []*Playlist{newPlaylist(map[string]any{"id": "old", "name": "old"}, nil)}
	lib.favorites = []Song{{"source": "qq", "id": "old"}}
	lib.deletedPlaylists = []*Tombstone{{raw: map[string]any{"id": id, "deletedAt": "2025-01-01"}}}
	lib.deletedFavorites = []*Tombstone{{raw: map[string]any{"key": "qq:123", "deletedAt": "2025-01-01"}}}
	next, _ := migrationLibrary(lib, d, origin, "replace")
	if len(next.deletedPlaylists) != 1 || str(next.deletedPlaylists[0].raw, "id") != "old" {
		t.Fatal("replace tombstone missing or restored item remains deleted")
	}
	if len(next.deletedFavorites) != 1 || str(next.deletedFavorites[0].raw, "key") != "qq:old" {
		t.Fatal("favorites tombstones incorrect")
	}
}
func TestMergeLibrariesKeepsNewestSameName(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		old := newPlaylist(map[string]any{"id": "old", "name": "same", "updatedAt": "2025-01-01T00:00:00Z"}, nil)
		newer := newPlaylist(map[string]any{"id": "new", "name": "same", "updatedAt": "2026-01-01T00:00:00Z"}, nil)
		a, b := defaultLibrary(), defaultLibrary()
		a.playlists = []*Playlist{old}
		b.playlists = []*Playlist{newer}
		if reverse {
			a, b = b, a
		}
		out := mergeLibraries(a, b)
		if len(out.playlists) != 1 || out.playlists[0].id() != "new" {
			t.Fatalf("reverse=%v kept %#v", reverse, out.toMap())
		}
	}
}

type fakePL struct {
	ID, Meta string
	Public   int64
}
type migrationFake struct {
	t                       *testing.T
	users                   map[string]bool
	avatars                 map[string]string
	meta                    map[string]int64
	pls                     map[string][]fakePL
	songs                   map[string]map[string][]string
	fav                     map[string][]string
	hist                    map[string]map[string][]driver.Value
	totals                  map[string][2]int64
	failDelete, failAudit   bool
	inTx, committed, rolled bool
	txConn                  int
}

func newMigrationFake(t *testing.T) (*sql.DB, *migrationFake, *testdb.Script) {
	t.Helper()
	f := &migrationFake{t: t, users: map[string]bool{"source": false, "target": false}, avatars: map[string]string{"source": "/Accounts/avatars/source-fixture.png"}, meta: map[string]int64{}, pls: map[string][]fakePL{}, songs: map[string]map[string][]string{}, fav: map[string][]string{}, hist: map[string]map[string][]driver.Value{}, totals: map[string][2]int64{}}
	db, s := testdb.Open(f.handle)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db, f, s
}
func arg(e testdb.Event, i int) string { return fmt.Sprint(e.Args[i].Value) }
func intarg(e testdb.Event, i int) int64 {
	switch v := e.Args[i].Value.(type) {
	case int64:
		return v
	case int:
		return int64(v)
	}
	return 0
}
func reply(cols string, rows ...[]driver.Value) testdb.Reply {
	return testdb.Reply{Columns: strings.Split(cols, ","), Rows: rows}
}
func (f *migrationFake) user(uid string) []driver.Value {
	row := make([]driver.Value, 30)
	for i := range row {
		row[i] = ""
	}
	row[0], row[1], row[2] = uid, uid, "display-"+uid
	row[3] = f.avatars[uid]
	row[5], row[6] = "aurora", "🎧"
	row[13] = "SYNTHETIC1"
	row[14] = "synthetic-not-a-password"
	row[15] = "2026-01-01T00:00:00Z"
	row[16] = int64(1)
	row[23], row[24] = nil, nil
	row[25] = int64(0)
	if f.users[uid] {
		row[25] = int64(1)
	}
	// 第 27 列是 last_active_at（NULL 表示从未上线），最后三列是主页隐私开关，默认全开。
	row[26] = nil
	row[27], row[28], row[29] = int64(1), int64(1), int64(1)
	return row
}
func (f *migrationFake) handle(e testdb.Event) (testdb.Reply, error) {
	q := strings.Join(strings.Fields(e.Query), " ")
	switch e.Kind {
	case "close":
		return testdb.Reply{}, nil
	case "begin":
		f.inTx = true
		f.txConn = e.Conn
		f.committed, f.rolled = false, false
		return testdb.Reply{}, nil
	case "commit":
		f.inTx = false
		f.committed = true
		return testdb.Reply{}, nil
	case "rollback":
		f.inTx = false
		f.rolled = true
		return testdb.Reply{}, nil
	}
	if f.inTx && e.Conn != f.txConn {
		return testdb.Reply{}, fmt.Errorf("pool re-entry: %d != %d", e.Conn, f.txConn)
	}
	if e.Kind == "query" {
		switch {
		case strings.HasPrefix(q, "SELECT user_id, (expires_at"):
			return reply("id,valid", []driver.Value{"target", int64(1)}), nil
		case strings.HasPrefix(q, "SELECT user_id FROM sessions"):
			return reply("id", []driver.Value{"source"}), nil
		case strings.Contains(q, "password_hash") && strings.Contains(q, "FROM users WHERE uid = ?"):
			uid := arg(e, 0)
			if _, ok := f.users[uid]; !ok {
				return reply(strings.Repeat("x,", 26) + "x"), nil
			}
			return reply(strings.Repeat("x,", 29)+"x", f.user(uid)), nil
		case strings.HasPrefix(q, "SELECT uid FROM users"):
			uid := arg(e, 0)
			if _, ok := f.users[uid]; !ok {
				return reply("uid"), nil
			}
			return reply("uid", []driver.Value{uid}), nil
		case strings.HasPrefix(q, "SELECT revision FROM library_meta"):
			return reply("revision", []driver.Value{f.meta[arg(e, 0)]}), nil
		case strings.HasPrefix(q, "SELECT revision, updated_at"):
			if n, ok := f.meta[arg(e, 0)]; ok {
				return reply("revision,at", []driver.Value{n, "2026-01-01T00:00:00Z"}), nil
			}
			return reply("revision,at"), nil
		case strings.HasPrefix(q, "SELECT playlist_id, song FROM playlist_songs"):
			out := reply("id,song")
			uid := arg(e, 0)
			ids := []string{}
			for id := range f.songs[uid] {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			for _, id := range ids {
				for _, song := range f.songs[uid][id] {
					out.Rows = append(out.Rows, []driver.Value{id, song})
				}
			}
			return out, nil
		case strings.HasPrefix(q, "SELECT id, meta, is_public FROM playlists"):
			out := reply("id,meta,public")
			for _, p := range f.pls[arg(e, 0)] {
				out.Rows = append(out.Rows, []driver.Value{p.ID, p.Meta, p.Public})
			}
			return out, nil
		case strings.HasPrefix(q, "SELECT song FROM favorites"):
			out := reply("song")
			for _, s := range f.fav[arg(e, 0)] {
				out.Rows = append(out.Rows, []driver.Value{s})
			}
			return out, nil
		case strings.HasPrefix(q, "SELECT kind, meta FROM library_tombstones"):
			return reply("kind,meta"), nil
		case strings.HasPrefix(q, "SELECT listen_sec, play_count FROM history_totals"):
			if v, ok := f.totals[arg(e, 0)]; ok {
				return reply("sec,plays", []driver.Value{v[0], v[1]}), nil
			}
			return reply("sec,plays"), nil
		case strings.HasPrefix(q, "SELECT COALESCE(SUM(listen_sec)"):
			var sec, plays int64
			for _, row := range f.hist[arg(e, 0)] {
				plays += row[7].(int64)
				sec += row[8].(int64)
			}
			return reply("sec,plays", []driver.Value{sec, plays}), nil
		case strings.HasPrefix(q, "SELECT source, song_id, name"):
			out := reply("source,id,name,artist,album,cover,duration,count,sec,last")
			for _, row := range f.hist[arg(e, 0)] {
				out.Rows = append(out.Rows, row)
			}
			return out, nil
		case strings.HasPrefix(q, "SELECT play_count,listen_sec,last_at"):
			if row, ok := f.hist[arg(e, 0)][arg(e, 1)+":"+arg(e, 2)]; ok {
				return reply("count,sec,last", []driver.Value{row[7], row[8], row[9]}), nil
			}
			return reply("count,sec,last"), nil
		case strings.HasPrefix(q, "SELECT friend_uid FROM"):
			return reply("friend"), nil
		case strings.HasPrefix(q, "SELECT liker_uid FROM"):
			return reply("liker"), nil
		case strings.HasPrefix(q, "SELECT visitor_id"):
			return reply("id,name,avatar,time"), nil
		case strings.HasPrefix(q, "SELECT provider FROM source_cookies"):
			return reply("provider"), nil
		case strings.HasPrefix(q, "SELECT COUNT(*) FROM users"):
			n := int64(0)
			if _, ok := f.users[arg(e, 0)]; ok {
				n = 1
			}
			return reply("n", []driver.Value{n}), nil
		case strings.HasPrefix(q, "SELECT COUNT(*) FROM friendships"):
			return reply("n", []driver.Value{int64(0)}), nil
		}
	}
	if e.Kind == "exec" {
		uid := ""
		if len(e.Args) > 0 {
			uid = arg(e, 0)
		}
		switch {
		case strings.HasPrefix(q, "INSERT IGNORE INTO library_meta"):
			if _, ok := f.meta[uid]; !ok {
				f.meta[uid] = 0
			}
		case strings.HasPrefix(q, "INSERT INTO library_meta"):
			f.meta[uid] = intarg(e, 1)
		case strings.HasPrefix(q, "DELETE FROM playlist_songs"):
			delete(f.songs, uid)
		case strings.HasPrefix(q, "DELETE FROM playlists"):
			delete(f.pls, uid)
		case strings.HasPrefix(q, "DELETE FROM favorites"):
			delete(f.fav, uid)
		case strings.HasPrefix(q, "INSERT INTO playlists"):
			f.pls[uid] = append(f.pls[uid], fakePL{ID: arg(e, 1), Meta: arg(e, 11), Public: intarg(e, 5)})
		case strings.HasPrefix(q, "INSERT INTO playlist_songs"):
			if f.songs[uid] == nil {
				f.songs[uid] = map[string][]string{}
			}
			id := arg(e, 1)
			f.songs[uid][id] = append(f.songs[uid][id], arg(e, 5))
		case strings.HasPrefix(q, "INSERT INTO favorites"):
			f.fav[uid] = append(f.fav[uid], arg(e, 4))
		case strings.HasPrefix(q, "INSERT INTO history_totals"):
			v := f.totals[uid]
			if n := intarg(e, 1); n > v[0] {
				v[0] = n
			}
			if n := intarg(e, 2); n > v[1] {
				v[1] = n
			}
			f.totals[uid] = v
		case strings.HasPrefix(q, "INSERT INTO history("):
			if f.hist[uid] == nil {
				f.hist[uid] = map[string][]driver.Value{}
			}
			f.hist[uid][arg(e, 1)+":"+arg(e, 2)] = []driver.Value{arg(e, 1), arg(e, 2), arg(e, 3), arg(e, 4), arg(e, 5), arg(e, 6), intarg(e, 7), intarg(e, 8), intarg(e, 9), intarg(e, 10)}
		case strings.HasPrefix(q, "UPDATE users SET"):
			uid = arg(e, len(e.Args)-1)
			fields := strings.Split(strings.Split(strings.TrimPrefix(q, "UPDATE users SET "), " WHERE ")[0], ",")
			for i, field := range fields {
				if strings.TrimSpace(strings.Split(field, "=")[0]) == "avatar" {
					f.avatars[uid] = arg(e, i)
				}
			}
		case strings.HasPrefix(q, "INSERT INTO system_migrate_log"):
			if f.failAudit {
				return testdb.Reply{}, errors.New("synthetic audit failure")
			}
		case strings.HasPrefix(q, "DELETE FROM"):
			if f.failDelete && uid == "source" {
				return testdb.Reply{}, errors.New("synthetic purge failure")
			}
			if strings.HasPrefix(q, "DELETE FROM users") {
				delete(f.users, uid)
			}
		case strings.HasPrefix(q, "INSERT INTO library_tombstones"), strings.HasPrefix(q, "INSERT IGNORE INTO friendships"), strings.HasPrefix(q, "INSERT IGNORE INTO likes"), strings.HasPrefix(q, "INSERT INTO visits"):
		default:
			return testdb.Reply{}, fmt.Errorf("unexpected exec: %s", q)
		}
		return testdb.Reply{Affected: 1}, nil
	}
	return testdb.Reply{}, fmt.Errorf("unexpected %s: %s", e.Kind, q)
}
func TestRunMigrationRoundTripAndRepeat(t *testing.T) {
	db, f, _ := newMigrationFake(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	data := migrationPayload("remote")
	result, err := RunMigration(ctx, db, MigrationOptions{TargetUID: "target", Payload: data, Mode: "merge"})
	if err != nil {
		t.Fatal(err)
	}
	if !f.committed || f.meta["target"] != 1 || result.Stats["history"] != 1 {
		t.Fatalf("state=%#v result=%#v", f.meta, result)
	}
	exported, err := ExportAccountData(ctx, db, "target")
	if err != nil {
		t.Fatal(err)
	}
	p := asMap(asSlice(asMap(exported["library"])["playlists"])[0])
	if str(p, "id") == "p1" || boolVal(p["public"]) || len(asSlice(p["songs"])) != 1 {
		t.Fatalf("bad round trip: %#v", p)
	}
	bytes, _ := json.Marshal(exported)
	if strings.Contains(string(bytes), "synthetic-not-a-password") {
		t.Fatal("export leaked hash")
	}
	result, err = RunMigration(ctx, db, MigrationOptions{TargetUID: "target", Payload: data})
	if err != nil {
		t.Fatal(err)
	}
	for key, n := range result.Stats {
		if n != 0 {
			t.Fatalf("repeat %s=%d", key, n)
		}
	}
	if f.meta["target"] != 1 {
		t.Fatal("unchanged import increased revision")
	}
}
func TestMigrationInvalidPayloadDoesNotTouchDatabase(t *testing.T) {
	db, _, script := newMigrationFake(t)
	_, err := RunMigration(context.Background(), db, MigrationOptions{TargetUID: "target", Payload: map[string]any{"schema": 1}, Mode: "replace"})
	if !errors.Is(err, ErrInvalidMigration) || len(script.Events()) != 0 {
		t.Fatalf("err=%v events=%v", err, script.Events())
	}
}
func TestMigrationDeleteAndAuditAreAtomic(t *testing.T) {
	for _, fail := range []string{"", "delete", "audit"} {
		t.Run(fail, func(t *testing.T) {
			db, f, script := newMigrationFake(t)
			f.failDelete = fail == "delete"
			f.failAudit = fail == "audit"
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			result, err := RunMigration(ctx, db, MigrationOptions{SourceUID: "source", TargetUID: "target", DeleteSource: true, ConfirmUsername: "source", Audit: func(ctx context.Context, tx *sql.Tx, r MigrationResult) error {
				_, e := tx.ExecContext(ctx, "INSERT INTO system_migrate_log(dummy) VALUES(?)", "fixture")
				return e
			}})
			if fail == "" {
				if err != nil || result.Purged == nil || !f.committed {
					t.Fatalf("result=%#v err=%v", result, err)
				}
				if f.avatars["target"] != "/Accounts/avatars/source-fixture.png" {
					t.Fatal("shared avatar reference lost")
				}
			} else if err == nil || f.committed || !f.rolled {
				t.Fatalf("err=%v commit=%v rollback=%v", err, f.committed, f.rolled)
			}
			if fail == "" {
				seen := map[string]bool{}
				for _, e := range script.Events() {
					for _, table := range []string{"friendships", "conversations", "visits"} {
						if strings.HasPrefix(e.Query, "DELETE FROM "+table) {
							seen[table] = strings.Contains(e.Query, " OR ")
						}
					}
				}
				for table, ok := range seen {
					if !ok {
						t.Fatalf("%s lacks reverse cleanup", table)
					}
				}
			}
		})
	}
}
func TestPreviewMigrationHasNoWrites(t *testing.T) {
	db, _, script := newMigrationFake(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	plan, err := PreviewMigration(ctx, db, MigrationOptions{TargetUID: "target", Payload: migrationPayload("remote")})
	if err != nil {
		t.Fatal(err)
	}
	stats := plan["willCopy"].(map[string]int)
	if stats["playlists"] != 1 || stats["history"] != 1 {
		t.Fatalf("bad stats %#v", stats)
	}
	for _, e := range script.Events() {
		if e.Kind == "exec" {
			t.Fatalf("preview wrote: %s", e.Query)
		}
	}
}
func TestAccountMigrationRejectsBannedSourceToken(t *testing.T) {
	db, f, _ := newMigrationFake(t)
	f.users["source"] = true
	h := &handler{db: db}
	r := httptest.NewRequest(http.MethodPost, "/Accounts/api.php?action=account-migrate", strings.NewReader(`{"sourceToken":"synthetic-source-token"}`))
	r.Header.Set("Authorization", "Bearer synthetic-target-token")
	w := httptest.NewRecorder()
	h.handleAccountMigrate(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
}
func TestExportDoesNotSilentlyTruncateHistory(t *testing.T) {
	db, f, _ := newMigrationFake(t)
	f.hist["target"] = map[string][]driver.Value{}
	for i := 0; i < 5001; i++ {
		id := fmt.Sprint(i)
		f.hist["target"]["qq:"+id] = []driver.Value{"qq", id, "", "", "", "", int64(0), int64(1), int64(1), int64(1)}
	}
	data, err := ExportAccountData(context.Background(), db, "target")
	if err != nil {
		t.Fatal(err)
	}
	if len(asSlice(asMap(data["history"])["items"])) != 5001 {
		t.Fatal("history was truncated")
	}
}

func TestUserBackupCannotForgeSocialRelationships(t *testing.T) {
	for _, trusted := range []bool{false, true} {
		t.Run(fmt.Sprint(trusted), func(t *testing.T) {
			db, f, script := newMigrationFake(t)
			f.users["peer"] = false
			payload := migrationPayload("remote")
			payload["social"] = map[string]any{"friendUids": []any{"peer"}, "likesReceived": []any{"peer"}, "visits": []any{map[string]any{"visitorId": "peer", "visitorName": "Peer", "time": "2026-01-01"}}}
			result, err := RunMigration(context.Background(), db, MigrationOptions{TargetUID: "target", Payload: payload, AllowSocialImport: trusted})
			if err != nil {
				t.Fatal(err)
			}
			friendWrites, likeWrites, visitWrites := 0, 0, 0
			for _, e := range script.Events() {
				if e.Kind != "exec" {
					continue
				}
				if strings.HasPrefix(e.Query, "INSERT IGNORE INTO friendships") {
					friendWrites++
				}
				if strings.HasPrefix(e.Query, "INSERT IGNORE INTO likes") {
					likeWrites++
				}
				if strings.HasPrefix(e.Query, "INSERT INTO visits") {
					visitWrites++
				}
			}
			if trusted {
				if friendWrites != 1 || likeWrites != 1 || result.Stats["friends"] != 1 {
					t.Fatalf("trusted imports lost social data: %d %d %#v", friendWrites, likeWrites, result.Stats)
				}
			} else {
				if friendWrites != 0 || likeWrites != 0 || result.Stats["friends"] != 0 || len(result.Warnings) == 0 {
					t.Fatalf("untrusted social import: %d %d %#v", friendWrites, likeWrites, result)
				}
			}
			if visitWrites != 1 {
				t.Fatal("historical visits should remain recoverable")
			}
		})
	}
}
func TestAuthenticatedSourceMayTransferSocialData(t *testing.T) {
	db, f, script := newMigrationFake(t)
	f.users["peer"] = false
	d := validPayload(t, "source")
	d["social"] = map[string]any{"friendUids": []any{"peer"}, "likesReceived": []any{"peer"}}
	safe, warnings := permittedMigrationSocial(d, MigrationOptions{SourceUID: "source", TargetUID: "target", AllowSocialImport: true})
	if len(warnings) != 0 || len(asSlice(asMap(safe["social"])["friendUids"])) != 1 {
		t.Fatal("authenticated source data filtered")
	}
	result, err := RunMigration(context.Background(), db, MigrationOptions{SourceUID: "source", TargetUID: "target", Payload: d, AllowSocialImport: true})
	if err != nil {
		t.Fatal(err)
	}
	if result.Stats["friends"] != 1 {
		t.Fatal("authenticated migration did not add friend")
	}
	_ = script
}
func TestOwnBackupRestorePreservesPlaylistIDs(t *testing.T) {
	db, _, _ := newMigrationFake(t)
	_, err := RunMigration(context.Background(), db, MigrationOptions{TargetUID: "target", Payload: migrationPayload("remote")})
	if err != nil {
		t.Fatal(err)
	}
	before, err := ExportAccountData(context.Background(), db, "target")
	if err != nil {
		t.Fatal(err)
	}
	result, err := RunMigration(context.Background(), db, MigrationOptions{TargetUID: "target", Payload: before})
	if err != nil {
		t.Fatal(err)
	}
	after, err := ExportAccountData(context.Background(), db, "target")
	if err != nil {
		t.Fatal(err)
	}
	a, b := asSlice(asMap(before["library"])["playlists"]), asSlice(asMap(after["library"])["playlists"])
	if len(b) != 1 || str(asMap(a[0]), "id") != str(asMap(b[0]), "id") || result.Stats["playlists"] != 0 {
		t.Fatalf("own restore duplicated or changed IDs: %#v", result)
	}
}
func TestLibraryReadsAuthoritativeIDAndPrivacyWithoutMetaRow(t *testing.T) {
	db, f, _ := newMigrationFake(t)
	f.pls["target"] = []fakePL{{ID: "canonical", Meta: `{"id":"stale","name":"Fixture","public":true}`, Public: 0}}
	lib, err := (&handler{db: db}).loadLibrary(context.Background(), db, "target")
	if err != nil {
		t.Fatal(err)
	}
	if len(lib.playlists) != 1 || lib.playlists[0].id() != "canonical" || boolVal(lib.playlists[0].raw["public"]) {
		t.Fatalf("inconsistent old migration metadata: %#v", lib.toMap())
	}
}

func TestMalformedStoredLibraryIsNotSilentlySkipped(t *testing.T) {
	for _, raw := range []string{`null`, `[]`, `{`} {
		db, f, _ := newMigrationFake(t)
		f.pls["target"] = []fakePL{{ID: "fixture", Meta: raw}}
		if _, err := (&handler{db: db}).loadLibrary(context.Background(), db, "target"); err == nil {
			t.Fatalf("accepted bad metadata: %s", raw)
		}
	}
}
func TestMigrationRejectsInvalidSocialMembers(t *testing.T) {
	for _, field := range []string{"friendUids", "likesReceived", "visits"} {
		d := migrationPayload("remote")
		asMap(d["social"])[field] = []any{map[string]any{"wrong": "shape"}}
		if _, err := ValidateMigrationPayload(d); !errors.Is(err, ErrInvalidMigration) {
			t.Fatalf("%s got %v", field, err)
		}
	}
}
