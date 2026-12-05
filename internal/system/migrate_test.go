package system

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ammusic/internal/accounts"
	"ammusic/internal/config"
	"ammusic/internal/deps"
	"ammusic/internal/testdb"
)

func systemBackup() map[string]any {
	return map[string]any{"schema": 1, "exportedAt": "2026-01-01T00:00:00Z", "profile": map[string]any{"username": "source"}, "library": map[string]any{"playlists": []any{}, "favorites": []any{}}, "history": map[string]any{"items": []any{}, "totals": map[string]any{"listenSec": 0, "playCount": 0}}, "social": map[string]any{"friendUids": []any{}, "likesReceived": []any{}, "visits": []any{}}}
}
func migrationServer(db *sql.DB) *srv {
	return &srv{ready: true, d: &deps.Deps{DB: db, Cfg: &config.Config{System: config.SystemConfig{AdminPassword: "synthetic-admin-password"}}}}
}
func TestMigrationLookupErrorIsNot404(t *testing.T) {
	db, _ := testdb.Open(func(e testdb.Event) (testdb.Reply, error) {
		if e.Kind == "close" {
			return testdb.Reply{}, nil
		}
		return testdb.Reply{}, errors.New("synthetic database failure")
	})
	defer db.Close()
	s := migrationServer(db)
	_, err := s.findMigrationUser(context.Background(), "source")
	if err == nil || errors.Is(err, accounts.ErrMigrationAccountNotFound) {
		t.Fatalf("lookup swallowed error: %v", err)
	}
	w := httptest.NewRecorder()
	s.migrationError(w, err)
	if w.Code != 500 {
		t.Fatalf("got %d", w.Code)
	}
}
func TestMigrationMethodsDoNotTouchDatabase(t *testing.T) {
	db, script := testdb.Open(nil)
	defer db.Close()
	s := migrationServer(db)
	for _, tc := range []struct {
		name, method string
		fn           http.HandlerFunc
	}{{"execute", http.MethodGet, s.actionMigrate}, {"json execute", http.MethodGet, s.actionMigrateJSON}, {"json preview", http.MethodGet, s.actionMigrateJSONPreview}, {"export", http.MethodPost, s.actionAdminExport}} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			tc.fn(w, httptest.NewRequest(tc.method, "/System/api.php", nil))
			if w.Code != 405 {
				t.Fatalf("got %d", w.Code)
			}
		})
	}
	if len(script.Events()) != 0 {
		t.Fatal("wrong-method request accessed database")
	}
}
func TestMigrationAdminActionsRequireAuthentication(t *testing.T) {
	db, script := testdb.Open(nil)
	defer db.Close()
	s := migrationServer(db)
	for _, action := range []string{"admin_user_migrate_preview", "admin_user_migrate", "admin_user_migrate_json_preview", "admin_user_migrate_json", "admin_user_export"} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/System/api.php?action="+action, nil)
		s.apiHandler(w, r)
		if w.Code != 401 {
			t.Fatalf("%s got %d %s", action, w.Code, w.Body.String())
		}
	}
	if len(script.Events()) != 0 {
		t.Fatal("unauthorized actions queried database")
	}
}
func TestJSONImportValidationAndDeleteSourceIdentity(t *testing.T) {
	db, script := testdb.Open(func(e testdb.Event) (testdb.Reply, error) {
		if e.Kind == "close" {
			return testdb.Reply{}, nil
		}
		if e.Kind == "query" && strings.HasPrefix(e.Query, "SELECT uid,username,") {
			key := e.Args[0].Value.(string)
			return testdb.Reply{Columns: []string{"uid", "username", "nickname", "banned", "netease", "qq"}, Rows: [][]driver.Value{{key, key, "Fixture", int64(0), "", ""}}}, nil
		}
		return testdb.Reply{}, errors.New("unexpected write or query")
	})
	defer db.Close()
	s := migrationServer(db)
	for _, preview := range []bool{false, true} {
		body, _ := json.Marshal(map[string]any{"targetUid": "target", "payload": map[string]any{"schema": 1}, "mode": "replace"})
		r := httptest.NewRequest(http.MethodPost, "/System/api.php", strings.NewReader(string(body)))
		w := httptest.NewRecorder()
		if preview {
			s.actionMigrateJSONPreview(w, r)
		} else {
			s.actionMigrateJSON(w, r)
		}
		if w.Code != 400 {
			t.Fatalf("preview=%v got %d: %s", preview, w.Code, w.Body.String())
		}
	}
	payload := systemBackup()
	_, err := s.jsonMigrationOptions(context.Background(), map[string]any{"targetUid": "target", "payload": payload, "deleteSource": true, "confirmUsername": "source"})
	if !errors.Is(err, accounts.ErrInvalidMigration) {
		t.Fatalf("same username without origin allowed deletion: %v", err)
	}
	payload["origin"] = map[string]any{"uid": "source"}
	opts, err := s.jsonMigrationOptions(context.Background(), map[string]any{"targetUid": "target", "payload": payload, "deleteSource": true, "confirmUsername": "source"})
	if err != nil || opts.SourceUID != "source" || !opts.AllowSocialImport {
		t.Fatalf("opts=%#v err=%v", opts, err)
	}
	for _, e := range script.Events() {
		if e.Kind == "exec" || e.Kind == "begin" {
			t.Fatalf("invalid request mutated database: %s", e.Query)
		}
	}
}
func TestMigrationAuditUsesCallerTransactionAndPropagatesFailure(t *testing.T) {
	sentinel := errors.New("synthetic audit error")
	var logged bool
	db, _ := testdb.Open(func(e testdb.Event) (testdb.Reply, error) {
		switch e.Kind {
		case "close", "begin", "rollback":
			return testdb.Reply{}, nil
		case "exec":
			logged = true
			if e.Args[4].Value != "target-id" || e.Args[6].Value != "replace" {
				t.Fatalf("wrong audit identity: %#v", e.Args)
			}
			return testdb.Reply{}, sentinel
		}
		return testdb.Reply{}, errors.New("unexpected operation")
	})
	defer db.Close()
	db.SetMaxOpenConns(1)
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	err = migrationServer(db).migrationAudit("migrate", "target-id", "replace")(context.Background(), tx, accounts.MigrationResult{SourceUID: "source-id", SourceUsername: "source", TargetUsername: "target", Stats: map[string]int{"playlists": 1}})
	if !logged || !errors.Is(err, sentinel) {
		t.Fatalf("logged=%v err=%v", logged, err)
	}
}
