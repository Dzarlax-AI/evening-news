package migration

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestStoryKeysMigrationRekeysNames(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not configured")
	}
	verifyLoopback(t, dsn)
	ctx := context.Background()
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("fixture connection failed")
	}
	defer db.Close(ctx)
	schema := fmt.Sprintf("keys_test_%d", time.Now().UnixNano())
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, e := db.Exec(ctx, sql, args...); e != nil {
			t.Fatalf("fixture SQL failed: %v", e)
		}
	}
	exec("CREATE SCHEMA " + schema)
	defer db.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
	exec("SET search_path=" + schema + ",pg_catalog")
	apply := func(sql string) {
		t.Helper()
		exec(strings.NewReplacer("__SCHEMA_Q__", schema, "__SCHEMA_LITERAL__", "'"+schema+"'").Replace(sql))
	}
	exec(`CREATE TABLE story_editions(revision text primary key, active boolean not null default false);
CREATE TABLE story_assignments(revision text not null references story_editions, seq integer not null, article_id bigint not null,
 story_id bigint not null, primary key(revision,article_id), unique(revision,seq),
 foreign key(revision,story_id) references story_assignments(revision,article_id));
CREATE TABLE story_exclusions(revision text not null, story_id bigint not null, primary key(revision,story_id));
INSERT INTO story_editions VALUES('r1',true);
INSERT INTO story_assignments VALUES('r1',1,10,10),('r1',2,11,10),('r1',3,20,20)`)
	apply(storyNamesSQL)
	exec(`INSERT INTO story_names(revision,story_id,locale,name,basis) VALUES('r1',10,'ru','Первый',2),('r1',10,'sr-Latn','Prvi',2),('r1',20,'ru','Второй',1)`)

	needed := func() bool {
		t.Helper()
		tx, e := db.Begin(ctx)
		if e != nil {
			t.Fatal(e)
		}
		defer tx.Rollback(ctx)
		ok, e := storyKeysMigration().Needed(ctx, tx)
		if e != nil {
			t.Fatal(e)
		}
		return ok
	}
	if !needed() {
		t.Fatal("039 must be needed before it is applied")
	}
	apply(storyKeysSQL)
	if needed() {
		t.Fatal("039 must not be needed after it is applied")
	}
	apply(storyKeysSQL) // idempotent on rerun
	var rows, cols int
	var pk string
	db.QueryRow(ctx, `SELECT count(*) FROM story_names WHERE (key,locale,name) IN ((10,'ru','Первый'),(10,'sr-Latn','Prvi'),(20,'ru','Второй'))`).Scan(&rows)
	db.QueryRow(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_schema=$1 AND table_name='story_names' AND column_name IN ('revision','story_id')`, schema).Scan(&cols)
	db.QueryRow(ctx, `SELECT string_agg(a.attname,',' ORDER BY k.ord) FROM pg_constraint c
		CROSS JOIN LATERAL unnest(c.conkey) WITH ORDINALITY k(attnum,ord) JOIN pg_attribute a ON a.attrelid=c.conrelid AND a.attnum=k.attnum
		WHERE c.conrelid=to_regclass($1||'.story_names') AND c.contype='p'`, schema).Scan(&pk)
	if rows != 3 || cols != 0 || pk != "key,locale" {
		t.Fatalf("rows=%d old columns=%d pk=%q", rows, cols, pk)
	}
	if _, e := db.Exec(ctx, `INSERT INTO story_names(key,locale,name,basis) VALUES(10,'ru','Дубль',1)`); e == nil {
		t.Fatal("duplicate (key, locale) must fail")
	}
	if _, e := db.Exec(ctx, `INSERT INTO story_names(key,locale,name,basis) VALUES(0,'ru','Ноль',1)`); e == nil {
		t.Fatal("key 0 must fail")
	}
	if _, e := db.Exec(ctx, `INSERT INTO story_key_aliases(alias,key,revision) VALUES(5,5,'r1')`); e == nil {
		t.Fatal("alias equal to key must fail")
	}
	exec(`INSERT INTO story_editions VALUES('r2',false)`)
	if _, e := db.Exec(ctx, `INSERT INTO story_key_aliases(alias,key,revision) VALUES(5,1,'r1'),(5,1,'r2')`); e != nil {
		t.Fatal("the same alias in two editions must be allowed:", e)
	}
	if _, e := db.Exec(ctx, `INSERT INTO story_key_aliases(alias,key,revision) VALUES(5,2,'r1')`); e == nil {
		t.Fatal("duplicate (alias, revision) must fail")
	}
	if _, e := db.Exec(ctx, `INSERT INTO story_key_aliases(alias,key,revision) VALUES(0,2,'r1')`); e == nil {
		t.Fatal("alias 0 must fail")
	}
	if _, e := db.Exec(ctx, `INSERT INTO story_key_aliases(alias,key,revision) VALUES(6,2,'nope')`); e == nil {
		t.Fatal("alias for an unknown edition must fail")
	}
	if _, e := db.Exec(ctx, `INSERT INTO story_keys(revision,story_id,key) VALUES('r1',10,20)`); e != nil {
		t.Fatal(e)
	}
	if _, e := db.Exec(ctx, `INSERT INTO story_keys(revision,story_id,key) VALUES('r1',20,20)`); e == nil {
		t.Fatal("duplicate key in one edition must fail")
	}
	if _, e := db.Exec(ctx, `INSERT INTO story_keys(revision,story_id,key) VALUES('r1',99,99)`); e == nil {
		t.Fatal("key for a story outside the edition must fail")
	}
}

func TestStoryKeysMigrationFreshInstall(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not configured")
	}
	verifyLoopback(t, dsn)
	ctx := context.Background()
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("fixture connection failed")
	}
	defer db.Close(ctx)
	schema := fmt.Sprintf("keys_fresh_%d", time.Now().UnixNano())
	exec := func(sql string) {
		t.Helper()
		if _, e := db.Exec(ctx, sql); e != nil {
			t.Fatalf("fixture SQL failed: %v", e)
		}
	}
	exec("CREATE SCHEMA " + schema)
	defer db.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
	exec("SET search_path=" + schema + ",pg_catalog")
	exec(`CREATE TABLE story_editions(revision text primary key);
CREATE TABLE story_assignments(revision text not null, article_id bigint not null, primary key(revision,article_id));
CREATE TABLE story_exclusions(revision text not null, story_id bigint not null);`)
	exec(strings.NewReplacer("__SCHEMA_Q__", schema, "__SCHEMA_LITERAL__", "'"+schema+"'").Replace(storyNamesSQL + storyKeysSQL))
	exec(`INSERT INTO story_names(key,locale,name,basis) VALUES(1,'ru','Название',1)`)
}
