package storynames

import (
	"context"
	"errors"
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
	schema := fmt.Sprintf("story_names_test_%d", time.Now().UnixNano())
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
	prelude := `CREATE TABLE articles(id bigint primary key, title text not null);
CREATE TABLE article_localizations(article_id bigint, locale text, title text, status text, primary key(article_id,locale));
CREATE TABLE story_editions(revision text primary key, active boolean not null default false);
CREATE TABLE story_assignments(revision text not null references story_editions, seq integer not null, article_id bigint not null,
 story_id bigint not null, ready_at timestamptz not null, primary key(revision,article_id), unique(revision,seq),
 foreign key(revision,story_id) references story_assignments(revision,article_id));
CREATE TABLE story_exclusions(revision text not null, story_id bigint not null, primary key(revision,story_id));`
	ddl, err := os.ReadFile("../migration/sql/038.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, prelude+strings.ReplaceAll(string(ddl), "__SCHEMA_Q__", schema)); err != nil {
		t.Fatal(err)
	}
	return pool, ctx
}

// story inserts members whose ready times are hoursAgo[i] hours back; the first is the root.
func addStory(t *testing.T, p *pgxpool.Pool, ctx context.Context, root int64, hoursAgo ...int) {
	t.Helper()
	for i, h := range hoursAgo {
		id := root + int64(i)
		seq := int(root)*100 + i + 1
		p.Exec(ctx, `INSERT INTO articles VALUES($1,$2)`, id, fmt.Sprintf("title %d", id))
		if i%2 == 0 {
			p.Exec(ctx, `INSERT INTO article_localizations VALUES($1,'sr-Latn',$2,'completed')`, id, fmt.Sprintf("naslov %d", id))
		}
		if _, err := p.Exec(ctx, `INSERT INTO story_assignments VALUES('r1',$1,$2,$3,now()-make_interval(hours=>$4))`, seq, id, root, h); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSelectionSQL(t *testing.T) {
	p, ctx := testPool(t)
	p.Exec(ctx, `INSERT INTO story_editions VALUES('r1',true),('r0',false)`)
	addStory(t, p, ctx, 10, 3, 2)                   // new, 2 members, newest at 2h
	addStory(t, p, ctx, 20, 1)                      // single member: skipped
	addStory(t, p, ctx, 30, 24*20, 24*15)           // old: still named, after fresher ones
	addStory(t, p, ctx, 40, 9, 8, 7, 6, 5)          // named long ago with basis 2, grew by 3
	addStory(t, p, ctx, 50, 9, 8, 7, 6, 5)          // grew but named 1h ago
	addStory(t, p, ctx, 60, 9, 8, 7)                // unchanged since naming: skipped
	addStory(t, p, ctx, 70, 5, 4, 3, 2, 1)          // excluded
	addStory(t, p, ctx, 80, 5, 4, 3, 2, 1, 1, 1, 1) // 8 members, basis 5 (x1.5=7.5) named long ago
	st := &pgStore{p}
	name := func(id int64, basis int, age string, locales ...string) {
		for _, l := range locales {
			if _, err := p.Exec(ctx, `INSERT INTO story_names VALUES('r1',$1,$2,'Название',$3,now()-$4::interval)`, id, l, basis, age); err != nil {
				t.Fatal(err)
			}
		}
	}
	name(40, 2, "10 hours", "ru", "sr-Latn")
	name(50, 2, "1 hour", "ru", "sr-Latn")
	name(60, 3, "10 hours", "ru", "sr-Latn")
	name(70, 2, "10 hours", "ru")
	name(80, 5, "10 hours", "ru", "sr-Latn")
	p.Exec(ctx, `INSERT INTO story_exclusions VALUES('r1',70)`)
	rev, err := st.Active(ctx)
	if err != nil || rev != "r1" {
		t.Fatalf("active %q %v", rev, err)
	}
	got, err := st.Candidates(ctx, "r1", 40)
	if err != nil {
		t.Fatal(err)
	}
	// freshest first: story 80 (1h), 70 excluded, 10 (2h), 40 (5h), 30 (15 days)
	want := []candidate{{80, 8}, {10, 2}, {40, 5}, {30, 2}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	if one, _ := st.Candidates(ctx, "r1", 1); len(one) != 1 || one[0].ID != 80 {
		t.Fatalf("limit: %v", one)
	}
	// Half-named stories (one locale) count as unnamed.
	p.Exec(ctx, `DELETE FROM story_names WHERE story_id=60 AND locale='sr-Latn'`)
	got, _ = st.Candidates(ctx, "r1", 40)
	if fmt.Sprint(got) != fmt.Sprint([]candidate{{80, 8}, {10, 2}, {40, 5}, {60, 3}, {30, 2}}) {
		t.Fatalf("half-named: %v", got)
	}
}

func TestInputAndSave(t *testing.T) {
	p, ctx := testPool(t)
	p.Exec(ctx, `INSERT INTO story_editions VALUES('r1',true)`)
	hours := make([]int, 30)
	for i := range hours {
		hours[i] = 40 - i
	}
	addStory(t, p, ctx, 10, hours...)
	st := &pgStore{p}
	in, err := st.Input(ctx, "r1", candidate{10, 30})
	if err != nil {
		t.Fatal(err)
	}
	if in.First.Ru != "title 10" || in.First.Sr == nil || *in.First.Sr != "naslov 10" || len(in.Latest) != latestTitles {
		t.Fatalf("input %+v", in)
	}
	if in.Latest[0].At >= in.Latest[len(in.Latest)-1].At || in.Latest[len(in.Latest)-1].Ru != "title 39" || in.Latest[1].Sr != nil {
		t.Fatalf("order/localization wrong: %+v", in.Latest)
	}
	if err := st.Save(ctx, "r1", candidate{10, 30}, "Название", "Naziv"); err != nil {
		t.Fatal(err)
	}
	if err := st.Save(ctx, "r1", candidate{10, 40}, "Новое название", "Novi naziv"); err != nil {
		t.Fatal(err)
	}
	var n, basis int
	p.QueryRow(ctx, `SELECT count(*),max(basis) FROM story_names`).Scan(&n, &basis)
	if n != 2 || basis != 40 {
		t.Fatalf("n=%d basis=%d", n, basis)
	}
	if err := st.Save(ctx, "r1", candidate{999, 2}, "Название", "Naziv"); err == nil {
		t.Fatal("name for unknown story must violate the foreign key")
	}
}

func TestLedgerSQL(t *testing.T) {
	p, ctx := testPool(t)
	l := &ledger{pool: p, op: "name:test"}
	id, err := l.reserve(ctx, "responses", 1000)
	if err != nil {
		t.Fatal(err)
	}
	if err = l.finish(ctx, id, 400, 10, 5, false); err != nil {
		t.Fatal(err)
	}
	if err = l.finish(ctx, id, 400, 10, 5, false); !errors.Is(err, errLedger) {
		t.Fatalf("double settle: %v", err)
	}
	var spent int64
	p.QueryRow(ctx, `SELECT sum(nano) FROM story_name_calls`).Scan(&spent)
	if spent != 400 {
		t.Fatalf("spent %d", spent)
	}
	// An uncertain call keeps its whole hold in today's total.
	id, _ = l.reserve(ctx, "responses", 5000)
	if err = l.finish(ctx, id, 5000, 0, 0, true); err != nil {
		t.Fatal(err)
	}
	p.QueryRow(ctx, `SELECT sum(nano) FROM story_name_calls`).Scan(&spent)
	if spent != 5400 {
		t.Fatalf("spent %d", spent)
	}
	if _, err = l.reserve(ctx, "responses", dailyNano); !errors.Is(err, errLimit) {
		t.Fatalf("budget: %v", err)
	}
	// Yesterday does not count.
	p.Exec(ctx, `UPDATE story_name_calls SET sent_at = now() - interval '2 days'`)
	if _, err = l.reserve(ctx, "responses", dailyNano); err != nil {
		t.Fatalf("new day: %v", err)
	}
	p.Exec(ctx, `DELETE FROM story_name_calls`)
	p.Exec(ctx, `INSERT INTO story_name_calls(operation,kind,nano,unknown) SELECT 'x','responses',1,false FROM generate_series(1,$1)`, dailyCalls)
	if _, err = l.reserve(ctx, "responses", 1); !errors.Is(err, errLimit) {
		t.Fatalf("call count: %v", err)
	}
}
