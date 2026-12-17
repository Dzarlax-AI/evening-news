package storykeys

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Requires an isolated loopback TEST_DATABASE_URL; it creates and drops its own schema.
func testPool(t *testing.T) (*pgxpool.Pool, context.Context) {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("isolated TEST_DATABASE_URL not configured")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1" && u.Hostname() != "::1") {
		t.Fatal("TEST_DATABASE_URL must be loopback")
	}
	ctx := context.Background()
	root, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("story_keys_test_%d", time.Now().UnixNano())
	if _, err = root.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Exec(ctx, `DROP SCHEMA `+schema+` CASCADE`); root.Close() })
	cfg, _ := pgxpool.ParseConfig(dsn)
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	prelude := `CREATE TABLE story_editions(revision text primary key, active boolean not null default false);
CREATE TABLE story_assignments(revision text not null references story_editions, seq integer not null, article_id bigint not null,
 story_id bigint not null, primary key(revision,article_id), unique(revision,seq),
 foreign key(revision,story_id) references story_assignments(revision,article_id));
CREATE TABLE story_exclusions(revision text not null, story_id bigint not null, primary key(revision,story_id));`
	var ddl strings.Builder
	for _, f := range []string{"038", "039"} {
		b, err := os.ReadFile("../migration/sql/" + f + ".sql")
		if err != nil {
			t.Fatal(err)
		}
		ddl.Write(b)
	}
	if _, err = pool.Exec(ctx, prelude+strings.NewReplacer("__SCHEMA_Q__", schema, "__SCHEMA_LITERAL__", "'"+schema+"'").Replace(ddl.String())); err != nil {
		t.Fatal(err)
	}
	return pool, ctx
}

// addEdition inserts an edition; each story is {root, members...}. Roots are inserted first.
func addEdition(t *testing.T, p *pgxpool.Pool, ctx context.Context, rev string, active bool, stories Stories) {
	t.Helper()
	if _, err := p.Exec(ctx, `INSERT INTO story_editions VALUES($1,$2)`, rev, active); err != nil {
		t.Fatal(err)
	}
	seq := 0
	for _, root := range sortedKeys(stories) {
		for _, a := range stories[root] {
			seq++
			// a root is its own story_id; the deferred FK order is fine because the root comes first.
			if _, err := p.Exec(ctx, `INSERT INTO story_assignments VALUES($1,$2,$3,$4)`, rev, seq, a, root); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestLoadMapApply(t *testing.T) {
	p, ctx := testPool(t)
	addEdition(t, p, ctx, "r1", true, Stories{1: {1, 2, 3}, 4: {4, 5}, 6: {6}})
	addEdition(t, p, ctx, "r2", false, Stories{1: {1, 2, 3, 4, 5}, 7: {7, 6}})
	in, err := Load(ctx, p, "r1", "r2")
	if err != nil {
		t.Fatal(err)
	}
	res, err := Map(in)
	if err != nil {
		t.Fatal(err)
	}
	// r2 story 7 holds old story 6 (key 6, root 6 is not a root there), so it inherits key 6.
	if res.Keys[1] != 1 || res.Keys[7] != 6 || res.Aliases[4] != 1 {
		t.Fatalf("unexpected mapping: %+v", res)
	}
	if err = Apply(ctx, p, "r1", res); err == nil {
		t.Fatal("applying to an active edition must fail")
	}
	if err = Apply(ctx, p, "r2", res); err != nil {
		t.Fatal(err)
	}
	var keys, nonIdentity, aliases int
	p.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE key<>story_id) FROM story_keys`).Scan(&keys, &nonIdentity)
	p.QueryRow(ctx, `SELECT count(*) FROM story_key_aliases WHERE alias=4 AND key=1 AND revision='r2'`).Scan(&aliases)
	if keys != 1 || nonIdentity != 1 || aliases != 1 {
		t.Fatalf("keys=%d nonIdentity=%d aliases=%d", keys, nonIdentity, aliases)
	}
	if err = Apply(ctx, p, "r2", res); err == nil {
		t.Fatal("second apply must be refused")
	}
	// The next edition builds on the keys just written.
	addEdition(t, p, ctx, "r3", false, Stories{1: {1, 2, 3, 4, 5}, 6: {6, 7}})
	in, err = Load(ctx, p, "r2", "r3")
	if err != nil {
		t.Fatal(err)
	}
	if in.OldKeys[7] != 6 || !in.Used[4] || in.Aliases[4] != 1 {
		t.Fatalf("unexpected load: %+v", in)
	}
	res, err = Map(in)
	if err != nil {
		t.Fatal(err)
	}
	if res.Keys[6] != 6 || res.Keys[1] != 1 || len(res.Aliases) != 0 {
		t.Fatalf("unexpected second mapping: %+v", res)
	}
	if err = Apply(ctx, p, "r3", res); err != nil {
		t.Fatal(err)
	}
	if _, err = Load(ctx, p, "r3", "r3"); err == nil {
		t.Fatal("same edition must be refused")
	}
	if _, err = Load(ctx, p, "r3", "missing"); err == nil {
		t.Fatal("missing edition must be refused")
	}
}
