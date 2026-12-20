package storylibrary

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-domain/storypilot"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestLibraryReportPaging(t *testing.T) {
	var records []entry
	for id := int64(28); id > 0; id-- {
		records = append(records, entry{ID: id, Group: "single", Revived: id%2 == 0})
	}
	var p reportPage
	page := p.selectPage(records, Query{Offset: 25})
	if len(page) != 3 || page[0].ID != 3 || p.Counts["revived"] != 14 || p.Group != "single" || len(p.Counts) != 6 {
		t.Fatal("invalid second page")
	}
	page = p.selectPage(records, Query{Group: "revived", Offset: 999})
	if p.Offset != 0 || len(page) != 14 || page[0].ID != 28 || page[13].ID != 2 {
		t.Fatal("invalid revived page")
	}
}

func reportDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated loopback PostgreSQL")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil || cfg.ConnConfig.Host != "127.0.0.1" && cfg.ConnConfig.Host != "localhost" && cfg.ConnConfig.Host != "::1" {
		t.Fatal("loopback required")
	}
	schema := fmt.Sprintf("library_report_%d", time.Now().UnixNano())
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	ctx := t.Context()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("pool unavailable")
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatalf("isolated schema unavailable %T", err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error("cleanup failed")
		}
	})
	src, err := libraryDDL(t)
	if err != nil {
		t.Fatal("missing library schema")
	}
	ddl := string(src)
	if _, err := pool.Exec(ctx, strings.ReplaceAll(ddl, "__SCHEMA_Q__", schema)); err != nil {
		t.Fatalf("migration failed %T", err)
	}
	return pool
}

func TestStoredProposalFreshnessPostgres(t *testing.T) {
	pool := reportDB(t)
	ctx := t.Context()
	type proposal struct {
		ID, Target int64
		Stale      *bool
	}
	read := func() []proposal {
		t.Helper()
		var rows []proposal
		raw, err := Proposals(ctx, pool)
		if err != nil || json.Unmarshal(raw, &rows) != nil || rows == nil {
			t.Fatal("invalid proposal list")
		}
		return rows
	}
	if len(read()) != 0 {
		t.Fatal("unexpected proposals without a library")
	}
	if _, err := pool.Exec(ctx, `INSERT INTO story_library_runs(started_at,ends_at,total,approximate,processed,finished)
 VALUES ('2025-01-01','2025-06-01',2,0,2,true);
 INSERT INTO story_library_versions(run_id,story_id,revision,available_at,data)
 VALUES(1,1,1,now(),'{}'),(1,2,1,now(),'{}');
 INSERT INTO story_library_proposals(run_id,batch_id,story_id,revision,target_id,target_revision,payload)
 VALUES(1,1,1,1,2,1,'{"preview":{"action":"merge"}}')`); err != nil {
		t.Fatalf("proposal fixture failed %T", err)
	}
	check := func(stale bool) {
		t.Helper()
		rows := read()
		if len(rows) != 1 || rows[0].ID != 1 || rows[0].Target != 2 || rows[0].Stale == nil || *rows[0].Stale != stale {
			t.Fatalf("expected stored proposal with stale=%t", stale)
		}
	}
	check(false)
	if _, err := pool.Exec(ctx, `INSERT INTO story_library_versions(run_id,story_id,revision,available_at,data) VALUES(1,2,2,now(),'{}')`); err != nil {
		t.Fatalf("target revision failed %T", err)
	}
	check(true)
}

func TestLibraryReportAndReviewPostgres(t *testing.T) {
	pool := reportDB(t)
	ctx := t.Context()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("fixture failed %T", err)
		}
	}
	read := func(q Query) reportPage {
		t.Helper()
		raw, err := Report(ctx, pool, q)
		if err != nil || strings.Contains(string(raw), "secret") {
			t.Fatalf("invalid report %T", err)
		}
		var p reportPage
		if json.Unmarshal(raw, &p) != nil || p.Topics == nil || p.Links == nil {
			t.Fatal("invalid response")
		}
		return p
	}
	if p := read(Query{}); p.State != "off" || len(p.Counts) != 6 {
		t.Fatal("missing off state")
	}
	exec(`INSERT INTO story_library_runs(started_at,ends_at,total,approximate,processed) VALUES ('2025-01-01','2025-06-01',2,1,2)`)
	exec(`INSERT INTO story_library_calls(run_id,operation,kind,nano,unknown) VALUES(1,'a','edit',3000000,true),(1,'b','edit',7000000,false)`)
	exec(`INSERT INTO story_library_items(run_id,seq,article_id,ready_at,approximate,title,summary) VALUES
	(1,1,7,'2025-01-01',true,'old','secret'),(1,2,9,'2025-02-01',false,'later','secret')`)
	early, late := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2025, 2, 1, 0, 0, 0, 0, time.UTC)
	c := Card{Topic: storypilot.Topic{ID: 7, Title: "old", State: "candidate", Events: []storypilot.Article{{ID: 7, At: early, Title: "old", Summary: "secret"}}},
		Revision: 1, Aliases: []string{"БАРИЧ"}, Links: []Link{{ArticleID: 7, Anchors: []string{"БАРИЧ"}}}}
	insert := func(at time.Time) {
		t.Helper()
		exec(`INSERT INTO story_library_versions(run_id,story_id,revision,available_at,recorded_at,data) VALUES (1,7,$1,$2,$3,$4)`, c.Revision, at, at.Add(time.Hour), c)
	}
	insert(early)
	c.Revision++
	c.State = "active"
	c.Versions = []storypilot.Version{{At: early.Add(time.Hour), Members: []int64{7}, Title: "old edition"}}
	insert(early.Add(time.Hour))
	c.Revision++
	c.Revived = true
	c.Title = "future"
	c.Events = append(c.Events, storypilot.Article{ID: 9, At: late, Title: "future"})
	c.Links = append(c.Links, Link{ArticleID: 9, Parent: 7, Revived: true, Anchors: []string{"Новый"}})
	c.Aliases = LibraryAliases(c)
	c.Versions = append(c.Versions, storypilot.Version{At: late, Title: "future edition", Members: []int64{7, 9}})
	insert(late)
	if p := read(Query{ID: 7, Before: early.Add(time.Minute)}); len(p.Topics[0].Versions) != 0 || len(p.Topics[0].Events) != 1 || !p.Topics[0].Events[0].Approximate {
		t.Fatal("pre-edition reconstruction")
	}
	if p := read(Query{Search: "новый", Before: late}); len(p.Topics) != 0 || p.Counts["revived"] != 0 {
		t.Fatal("future alias in search")
	}
	if p := read(Query{Search: "барич", Before: late}); p.Topics[0].Title != "old" || len(p.Topics[0].Links) != 1 || p.Topics[0].Revision != 2 || p.Topics[0].Revived {
		t.Fatal("future revision leaked")
	}
	if p := read(Query{Group: "revived", From: late, Until: late.Add(time.Hour)}); len(p.Topics) != 1 || p.Topics[0].Links[1].CanConfirm || p.Current || p.CostUSD != 0.01 || p.Calls != 2 || p.ReservedUSD != 0.003 || p.ConfirmedUSD != 0.007 {
		t.Fatal("staging run")
	}
	if p := read(Query{From: early.Add(time.Minute), Until: late}); len(p.Topics) != 0 {
		t.Fatal("activity gap")
	}
	req := ReviewRequest{RunID: 1, Revision: 3, Action: "confirm", ArticleID: 9}
	if !errors.Is(Review(ctx, pool, 7, req), ErrConflict) {
		t.Fatal("unfinished run review accepted")
	}
	exec(`UPDATE story_library_runs SET finished=true`)
	if !errors.Is(Review(ctx, pool, 7, req), ErrConflict) || read(Query{ID: 7}).Topics[0].Links[1].CanDetach {
		t.Fatal("staging accepted review")
	}
	exec(`UPDATE story_library_runs SET current_run=true,live=true`)
	if !errors.Is(Review(ctx, pool, 7, req), ErrConflict) || read(Query{ID: 7}).Topics[0].Links[1].CanDetach {
		t.Fatal("live run accepted review")
	}
	exec(`UPDATE story_library_runs SET live=false`)
	stale := req
	stale.RunID++
	if !errors.Is(Review(ctx, pool, 7, stale), ErrConflict) {
		t.Fatal("stale run accepted review")
	}
	exec(`INSERT INTO story_library_runs(started_at,ends_at,total,approximate) VALUES ('2025-01-01','2025-03-01',1,1)`)
	if p := read(Query{ID: 7}); !p.Current || !p.Topics[0].Links[1].CanConfirm || !p.Topics[0].Versions[0].RecordedAt.Equal(early.Add(2*time.Hour)) {
		t.Fatal("current run, edition time or review")
	}
	res := make(chan error, 2)
	for range 2 {
		go func() { res <- Review(ctx, pool, 7, req) }()
	}
	first, second := <-res, <-res
	if first != nil {
		first, second = second, first
	}
	if first != nil || !errors.Is(second, ErrConflict) {
		t.Fatalf("concurrent review %T %T", first, second)
	}
	req.Action = "detach"
	req.Revision = 4
	if err := Review(ctx, pool, 7, req); err != nil {
		t.Fatalf("detach: %T", err)
	}
	got := read(Query{ID: 7}).Topics[0]
	if len(got.Events) != 1 || len(got.Versions) != 1 || len(got.Aliases) != 1 || got.Revived || got.Revision != 5 || got.Title != "old edition" {
		t.Fatal("invalid detached result")
	}
	if p := read(Query{ID: 9}); p.Topics[0].Links[0].Parent != 0 || p.Group != "single" {
		t.Fatal("missing split story")
	}
	if _, err := Report(ctx, pool, Query{ID: 9, Before: late.Add(time.Hour)}); !errors.Is(err, ErrMissing) {
		t.Fatal("future split leaked")
	}
	if p := read(Query{ID: 7, Before: late.Add(time.Hour)}); len(p.Topics[0].Events) != 2 || p.Topics[0].Links[1].CanDetach || p.Topics[0].Links[1].Confirmed {
		t.Fatal("prior history changed")
	}
	// A separate related story keeps the title that was visible on the selected day.
	other := Card{Topic: storypilot.Topic{ID: 12, Title: "separate", Events: []storypilot.Article{{ID: 12, At: early}}}, Revision: 1, Links: []Link{{ArticleID: 12, Related: 7}}}
	exec(`INSERT INTO story_library_versions(run_id,story_id,revision,available_at,data) VALUES(1,12,1,$1,$2)`, early, other)
	if p := read(Query{ID: 12, Before: late}); len(p.Links) != 1 || p.Links[0].Title != "old" {
		t.Fatal("future related story title leaked")
	}
	var count int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM story_library_reviews").Scan(&count); err != nil || count != 2 {
		t.Fatal("audit count")
	}
}

func TestLibraryReportEqualEditionTimes(t *testing.T) {
	pool := reportDB(t)
	ctx := t.Context()
	if _, err := pool.Exec(ctx, `INSERT INTO story_library_runs(started_at,ends_at,total,approximate) VALUES ('2025-01-01','2025-02-01',2,0)`); err != nil {
		t.Fatalf("run fixture failed %T", err)
	}
	at := time.Date(2025, 1, 5, 0, 0, 0, 0, time.UTC)
	c := Card{Topic: storypilot.Topic{ID: 1}}
	for i := 1; i <= 3; i++ {
		if i <= 2 {
			c.Versions = append(c.Versions, storypilot.Version{At: at, Title: fmt.Sprint(i)})
		}
		c.Revision = int64(i)
		if _, err := pool.Exec(ctx, `INSERT INTO story_library_versions(run_id,story_id,revision,available_at,recorded_at,data)
			VALUES(1,1,$1,$2,$3,$4)`, i, at, at.Add(time.Duration(i)*time.Hour), c); err != nil {
			t.Fatalf("edition fixture failed %T", err)
		}
	}
	raw, err := Report(ctx, pool, Query{ID: 1})
	var p reportPage
	if err != nil || json.Unmarshal(raw, &p) != nil || len(p.Topics) != 1 || len(p.Topics[0].Versions) != 2 {
		t.Fatalf("edition report failed %T", err)
	}
	for i, v := range p.Topics[0].Versions {
		if !v.RecordedAt.Equal(at.Add(time.Duration(i+1) * time.Hour)) {
			t.Errorf("incorrect creation time for edition %d", i+1)
		}
	}
}

func libraryDDL(t *testing.T) ([]byte, error) {
	t.Helper()
	var ddl []byte
	for _, name := range []string{"034", "035", "036"} {
		raw, e := os.ReadFile("../migration/sql/" + name + ".sql")
		if e != nil {
			return nil, e
		}
		ddl = append(ddl, raw...)
	}
	return ddl, nil
}
