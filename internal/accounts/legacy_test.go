package accounts

import (
	"ammusic/internal/testdb"
	"context"
	"database/sql/driver"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestImportLegacyPinnedConnection(t *testing.T) {
	for _, fail := range []string{"", "write", "commit", "release", "acquire"} {
		t.Run(fail, func(t *testing.T) {
			dir := t.TempDir()
			if e := os.WriteFile(filepath.Join(dir, "users.php"), []byte(`{"items":{}}`), 0600); e != nil {
				t.Fatal(e)
			}
			if fail == "write" {
				if e := os.WriteFile(filepath.Join(dir, "users.php"), []byte(`<?php exit; ?>
{"items":{"synthetic":{"username":"fixture","passwordHash":"not-a-real-credential","listenId":"TEST000001"}}}`), 0600); e != nil {
					t.Fatal(e)
				}
			}
			lockConn := 0
			released := false
			rolledBack := false
			committed := false
			sentinel := errors.New("synthetic " + fail + " failure")
			db, script := testdb.Open(func(e testdb.Event) (testdb.Reply, error) {
				switch e.Kind {
				case "close":
					return testdb.Reply{}, nil
				case "begin":
					if e.Conn != lockConn {
						t.Errorf("transaction on %d, lock on %d", e.Conn, lockConn)
					}
					return testdb.Reply{}, nil
				case "rollback":
					rolledBack = true
					return testdb.Reply{}, nil
				case "commit":
					committed = true
					if fail == "commit" {
						return testdb.Reply{}, sentinel
					}
					return testdb.Reply{}, nil
				}
				if strings.Contains(e.Query, "GET_LOCK") {
					lockConn = e.Conn
					if fail == "acquire" {
						return testdb.Reply{}, sentinel
					}
					return testdb.Reply{Columns: []string{"lock"}, Rows: [][]driver.Value{{int64(1)}}}, nil
				}
				if strings.Contains(e.Query, "RELEASE_LOCK") {
					released = true
					if e.Conn != lockConn {
						t.Errorf("release on %d, lock on %d", e.Conn, lockConn)
					}
					if fail == "release" {
						return testdb.Reply{}, sentinel
					}
					return testdb.Reply{Columns: []string{"release"}, Rows: [][]driver.Value{{int64(1)}}}, nil
				}
				if strings.Contains(e.Query, "COUNT(*) FROM users") {
					return testdb.Reply{Columns: []string{"n"}, Rows: [][]driver.Value{{int64(0)}}}, nil
				}
				if e.Kind == "exec" && strings.Contains(e.Query, "INSERT INTO users") {
					return testdb.Reply{}, sentinel
				}
				t.Errorf("unexpected SQL: %s %s", e.Kind, e.Query)
				return testdb.Reply{}, errors.New("unexpected SQL")
			})
			defer db.Close()
			db.SetMaxOpenConns(1)
			db.SetMaxIdleConns(0)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			err := ImportLegacy(ctx, db, dir)
			if fail == "" {
				if err != nil {
					t.Fatal(err)
				}
				if !committed || !released {
					t.Fatalf("commit=%v release=%v", committed, released)
				}
			} else {
				if !errors.Is(err, sentinel) {
					t.Fatalf("got %v, want injected error", err)
				}
				if fail != "acquire" && !released {
					t.Fatal("lock was not released after failure")
				}
				if fail == "write" && !rolledBack {
					t.Fatal("write failure did not roll back")
				}
			}
			if fail == "release" {
				closed := false
				for _, e := range script.Events() {
					if e.Kind == "close" && e.Conn == lockConn {
						closed = true
					}
				}
				if !closed {
					t.Fatal("unsafe locked connection returned to pool")
				}
			}
		})
	}
}

func TestReadLegacyJSONRejectsMalformedStores(t *testing.T) {
	for _, raw := range []string{`{"items":`, `null`, `{"items":{}} trailing`, `<?php exit;`, `[1]`} {
		dir := t.TempDir()
		path := filepath.Join(dir, "fixture.php")
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readLegacyJSON(path); err == nil {
			t.Fatalf("accepted malformed store: %q", raw)
		}
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "fixture.php")
	if err := os.WriteFile(path, []byte("\ufeff<?php exit; ?>\n{\"items\":{}}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readLegacyJSON(path); err != nil {
		t.Fatal(err)
	}
}
func TestCorruptLegacyLibraryRollsBackAndCanRetry(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "users.php"), []byte(`{"items":{"fixture":{"username":"fixture","passwordHash":"synthetic-hash","listenId":"TEST000001"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(dir, "libraries")
	if err := os.Mkdir(base, 0700); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(base, "fixture.php")
	if err := os.WriteFile(bad, []byte(`{"playlists":`), 0600); err != nil {
		t.Fatal(err)
	}
	commits, rollbacks := 0, 0
	db, _ := testdb.Open(func(e testdb.Event) (testdb.Reply, error) {
		switch e.Kind {
		case "close", "begin":
			return testdb.Reply{}, nil
		case "commit":
			commits++
			return testdb.Reply{}, nil
		case "rollback":
			rollbacks++
			return testdb.Reply{}, nil
		case "exec":
			if strings.Contains(e.Query, "INSERT INTO users") {
				return testdb.Reply{Affected: 1}, nil
			}
		}
		if strings.Contains(e.Query, "COUNT(*) FROM users") {
			return testdb.Reply{Columns: []string{"n"}, Rows: [][]driver.Value{{int64(0)}}}, nil
		}
		if strings.Contains(e.Query, "GET_LOCK") || strings.Contains(e.Query, "RELEASE_LOCK") {
			return testdb.Reply{Columns: []string{"lock"}, Rows: [][]driver.Value{{int64(1)}}}, nil
		}
		return testdb.Reply{}, errors.New("unexpected SQL")
	})
	defer db.Close()
	db.SetMaxOpenConns(1)
	if err := ImportLegacy(context.Background(), db, dir); err == nil || commits != 0 || rollbacks != 1 {
		t.Fatalf("err=%v commits=%d rollbacks=%d", err, commits, rollbacks)
	}
	// The resolved path is the synthetic file created above inside this TempDir.
	if err := os.Remove(bad); err != nil {
		t.Fatal(err)
	}
	if err := ImportLegacy(context.Background(), db, dir); err != nil {
		t.Fatal(err)
	}
	if commits != 1 {
		t.Fatal("fixed input was not safely retryable")
	}
}
