package repositories

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func TestEditionRoundTrip(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("loopback PostgreSQL required")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost" {
		t.Fatal("loopback only")
	}
	ctx := context.Background()
	schema := fmt.Sprintf("edition_%d", time.Now().UnixNano())
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	exec := func(sql string) {
		if _, e := pool.Exec(ctx, sql); e != nil {
			t.Fatal(e)
		}
	}
	exec("create schema " + schema)
	defer exec("drop schema " + schema + " cascade")
	exec(`create table story_library_runs(id bigint primary key);insert into story_library_runs values(1);
 create table articles(id bigint primary key,title text,processing_state text,is_advertisement boolean);
 insert into articles values(1,'First','completed',false),(2,'Second','completed',false),(3,'Ad','completed',true)`)
	b, err := os.ReadFile("../../../go-domain/migration/sql/037.sql")
	if err != nil {
		t.Fatal(err)
	}
	exec(strings.ReplaceAll(string(b), "__SCHEMA_Q__", schema))
	exec(`create table story_names(key bigint not null, locale text not null, name text not null, basis jsonb, named_at timestamptz not null default now(), primary key(key, locale))`)
	keys, err := os.ReadFile("../../../go-domain/migration/sql/039.sql")
	if err != nil {
		t.Fatal(err)
	}
	exec(strings.ReplaceAll(strings.ReplaceAll(string(keys), "__SCHEMA_Q__", schema), "__SCHEMA_LITERAL__", "'"+schema+"'"))
	exec(`insert into story_editions(revision,run_id,source_run,digest,active) values('demo',1,1,'fixture',true);
 insert into story_assignments values('demo',1,1,1,1,'initial','2026-03-01T21:00:00Z',true),('demo',2,2,1,2,'follow','2026-03-01T23:30:00Z',false),('demo',3,3,1,3,'hidden','2026-03-02T12:00:00Z',false)`)
	p := &Postgres{pool: pool}
	if _, err = p.ReadEdition(ctx, "", 0, 0, 0, 0); err == nil {
		t.Fatal("private edition exposed")
	}
	exec("update story_editions set published=true,feedback=true")
	for _, n := range []int64{0, 30} {
		d, e := p.ReadEdition(ctx, "", 0, 0, n, 0)
		if e != nil || len(d.Rows) != 2 || d.Day != "2026-03-02" || d.Total != 1 {
			t.Fatalf("read: %v %v", d, e)
		}
	}
	d, e := p.ReadEdition(ctx, "2026-03-01", 0, 0, 0, 0)
	if e != nil || len(d.Rows) != 1 {
		t.Fatal("future article", e)
	}
	matches, e := p.EditionMatches(ctx, []int64{2, 3})
	if e != nil || len(matches) != 1 || matches[2] != 1 {
		t.Fatal(e)
	}
	// Serbian links and texts appear only once enough of the story is translated.
	sr := WithPublicLocale(ctx, "sr-Latn")
	exec(`create table article_localizations(article_id bigint,locale text,status text,title text,summary text);
 insert into article_localizations values(2,'sr-Latn','completed','Drugi','Rezime')`)
	if matches, e = p.EditionMatches(sr, []int64{2}); e != nil || len(matches) != 0 {
		t.Fatal("serbian link without a translated companion", matches, e)
	}
	exec(`insert into article_localizations values(1,'sr-Latn','completed','Prvi','Uvod')`)
	if matches, e = p.EditionMatches(sr, []int64{2}); e != nil || matches[2] != 1 {
		t.Fatal("serbian link", matches, e)
	}
	if d, e := p.ReadEdition(sr, "", 0, 0, 30, 0); e != nil || d.Total != 1 || len(d.Rows) != 2 {
		t.Fatal("serbian page", d, e)
	}
	// A single translated member is not a story, so it neither counts nor pages.
	exec(`delete from article_localizations where article_id=1`)
	if d, e := p.ReadEdition(sr, "", 0, 0, 30, 0); e != nil || d.Total != 0 || len(d.Rows) != 0 {
		t.Fatal("serbian page with one translation", d, e)
	}
	exec(`insert into article_localizations values(1,'sr-Latn','completed','Prvi','Uvod')`)
	vote := -1
	v := Rating{Installation: "test", Story: 1, Article: 2, Vote: &vote, Platform: "web", Client: "2", Revision: "demo", Reason: "duplicate"}
	for range 2 {
		if err = p.RateEdition(ctx, v); err != nil {
			t.Fatal(err)
		}
	}
	// Upgrade with a web rating already stored under the original constraint.
	android, err := os.ReadFile("../../../go-domain/migration/sql/042.sql")
	if err != nil {
		t.Fatal(err)
	}
	exec(strings.ReplaceAll(string(android), "__SCHEMA_Q__", schema))
	stats := func(id int64, ratings bool) string {
		raw, err := p.EditionReport(ctx, url.Values{}, id, 0, ratings)
		if err != nil || !json.Valid(raw) {
			t.Fatal(err)
		}
		return strings.ReplaceAll(string(raw), " ", "")
	}
	if !strings.Contains(stats(0, true), `"no":1`) || !strings.Contains(stats(0, false), `"complaints":1`) || !strings.Contains(stats(1, false), `"complaints":1`) {
		t.Fatal("rating mismatch")
	}
	v.Article = 3
	if p.RateEdition(ctx, v) == nil {
		t.Fatal("advertisement")
	}
	v.Article = 0
	vote = 1
	v.Reason = ""
	v.Platform = "unknown"
	var pgErr *pgconn.PgError
	if err = p.RateEdition(ctx, v); !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != "story_ratings_platform_check" {
		t.Fatal("unknown platform must fail the platform check")
	}
	v.Platform = "android"
	if err = p.RateEdition(ctx, v); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		platform string
		yes, no  int
	}{{"", 1, 1}, {"android", 1, 0}, {"web", 0, 1}, {"ios", 0, 0}} {
		raw, err := p.EditionReport(ctx, url.Values{"platform": {tc.platform}}, 0, 0, true)
		var report struct {
			Stories  struct{ Yes int }
			Articles struct{ No int }
		}
		if err != nil || json.Unmarshal(raw, &report) != nil || report.Stories.Yes != tc.yes || report.Articles.No != tc.no {
			t.Fatalf("incorrect ratings for platform %q", tc.platform)
		}
	}
	vote = 0
	if err = p.RateEdition(ctx, v); err != nil || strings.Contains(stats(0, true), `"yes":1`) {
		t.Fatal("undo", err)
	}
	// The feed's top stories put the busiest story first; the catalog keeps latest update first.
	exec(`insert into articles values(10,'Big','completed',false),(11,'Big 2','completed',false),(12,'Big 3','completed',false),(20,'Small','completed',false),(21,'Small 2','completed',false);
 insert into story_assignments values('demo',10,10,10,10,'initial','2026-03-02T08:00:00Z',true),('demo',11,11,10,11,'follow','2026-03-02T09:00:00Z',false),('demo',12,12,10,12,'follow','2026-03-02T10:00:00Z',false),
 ('demo',20,20,20,20,'initial','2026-03-02T11:00:00Z',true),('demo',21,21,20,21,'follow','2026-03-02T12:00:00Z',false)`)
	order := func(ctx context.Context) []int64 {
		d, e := p.ReadEdition(ctx, "", 0, 0, 3, 0)
		if e != nil {
			t.Fatal(e)
		}
		var ids []int64
		for _, r := range d.Rows {
			if len(ids) == 0 || ids[len(ids)-1] != r.Story {
				ids = append(ids, r.Story)
			}
		}
		return ids
	}
	if got := fmt.Sprint(order(ctx)); got != "[20 10 1]" {
		t.Fatal("latest order", got)
	}
	// Within 24 hours of the newest publication story 10 has three entries and
	// stories 1 and 20 two each; the earlier story 1 wins the tie.
	if got := fmt.Sprint(order(WithTopStories(ctx))); got != "[10 1 20]" {
		t.Fatal("top order", got)
	}
	// Copies of one event count once, so story 10 drops to a single entry.
	exec(`update story_assignments set event_id=10 where article_id in (11,12)`)
	if got := fmt.Sprint(order(WithTopStories(ctx))); got != "[1 20 10]" {
		t.Fatal("top order by entries", got)
	}
	// Story 20 keeps key 5, story 10 has key 10 and the retired keys 7 and 3 lead to 5.
	exec(`insert into story_keys values('demo',20,5);
 insert into story_key_aliases values(7,5,'demo'),(3,5,'demo');
 insert into story_names(key,locale,name) values(5,'ru','Named by key'),(20,'ru','Stale name of the root'),(1,'sr-Latn','Ime')`)
	d, e = p.ReadEdition(ctx, "", 0, 0, 3, 0)
	if e != nil || d.Keys[20] != 5 || d.Keys[10] != 10 || d.Keys[1] != 1 {
		t.Fatal("keys", d.Keys, e)
	}
	if fmt.Sprint(d.Aliases[5]) != "[3 7]" || len(d.Aliases[10]) != 0 {
		t.Fatal("aliases", d.Aliases)
	}
	if len(d.Names) != 1 || d.Names[20] != "Named by key" {
		t.Fatal("names by key", d.Names)
	}
	if d, e = p.ReadEdition(WithPublicLocale(ctx, "sr-Latn"), "", 0, 0, 3, 0); e != nil || d.Names[1] != "Ime" || len(d.Names) != 1 {
		t.Fatal("serbian names", d.Names, e)
	}
	for _, c := range []struct{ key, root int64 }{{5, 20}, {7, 20}, {3, 20}, {10, 10}, {1, 1}, {20, 0}, {99, 0}} {
		root, e := p.ResolveStoryKey(ctx, c.key)
		if c.root == 0 && e == nil || c.root != 0 && (e != nil || root != c.root) {
			t.Fatal("resolve", c.key, root, e)
		}
	}
	// Without the key tables (older schema) every story keeps key = root and the edition is served.
	exec(`drop table story_key_aliases; drop table story_keys; drop table story_names`)
	d, e = p.ReadEdition(ctx, "", 0, 0, 3, 0)
	if e != nil || len(d.Rows) == 0 || d.Keys[20] != 20 || len(d.Aliases) != 0 || len(d.Names) != 0 {
		t.Fatal("fallback", d.Keys, d.Aliases, d.Names, e)
	}
	if root, e := p.ResolveStoryKey(ctx, 20); e != nil || root != 20 {
		t.Fatal("fallback resolve", root, e)
	}
}
