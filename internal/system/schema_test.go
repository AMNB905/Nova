package system

import (
	"context"
	"errors"
	"strings"
	"testing"

	"ammusic/internal/config"
	"ammusic/internal/deps"
	"ammusic/internal/testdb"
)

// force 是 MySQL 保留字，未加反引号时 CREATE TABLE / SELECT / INSERT 全部报
// 1064，ensureSchema 会在建 releases 时中断，system_meta 等后续表永远建不出来。
func TestSystemSchemaQuotesReservedColumnNames(t *testing.T) {
	if !strings.Contains(createReleases, "`force`") {
		t.Fatalf("releases DDL must quote force:\n%s", createReleases)
	}
	for _, sql := range []string{selectReleaseSQL, upsertReleaseSQL, seedReleaseSQL} {
		if !strings.Contains(sql, "`force`") {
			t.Fatalf("release statement must quote force: %s", sql)
		}
	}
}

// 单条 DDL 失败不能挡住后面的表：曾经一条 releases 报错就让 system_meta 永远缺失。
func TestEnsureSchemaKeepsGoingAfterFailedStatement(t *testing.T) {
	db, script := testdb.Open(func(e testdb.Event) (testdb.Reply, error) {
		if strings.Contains(e.Query, "CREATE TABLE IF NOT EXISTS releases") {
			return testdb.Reply{}, errors.New("Error 1064 (42000): syntax error")
		}
		return testdb.Reply{}, nil
	})
	s := &srv{d: &deps.Deps{Cfg: config.Default(), DB: db}}
	err := s.ensure(context.Background())
	if err == nil || !strings.Contains(err.Error(), "1064") {
		t.Fatalf("ensure error = %v; want the DDL failure surfaced", err)
	}
	var created []string
	for _, e := range script.Events() {
		if strings.HasPrefix(e.Query, "CREATE TABLE IF NOT EXISTS ") {
			created = append(created, strings.Fields(e.Query)[5])
		}
	}
	want := []string{"notices", "releases", "system_meta", "system_migrate_log"}
	if strings.Join(created, ",") != strings.Join(want, ",") {
		t.Fatalf("executed DDL = %v; want %v", created, want)
	}
	if s.ready {
		t.Fatal("s.ready must stay false after a failed schema init")
	}
}
