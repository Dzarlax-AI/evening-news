package storypilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestBranchPreservesHistory(t *testing.T) {
	now := time.Now().UTC()
	s := snapshot{Pending: map[int64]pending{}}
	add := func(id, ref, merge int64) {
		s.apply(input{Article: Article{ID: id, At: now.Add(time.Duration(id) * time.Minute)}, Decision: Decision{Parent: ref, Merge: merge, Kind: "development", Confidence: "reported", Reason: "same election"}})
	}
	add(1, 0, 0)
	add(2, 0, 0)
	add(3, 2, 0)
	add(4, 1, 0)
	add(5, 1, 0)
	if !s.due(s.Topics[0], now.Add(time.Hour)) || s.due(s.Topics[1], now.Add(time.Hour)) {
		t.Fatal("opening threshold")
	}
	s.Topics[0].Versions = []Version{{Members: []int64{1, 4, 5}}}
	delete(s.Pending, 1)
	issue := Issue{Name: "Investigation", Text: "Pending", Source: 3}
	s.Topics[1].Versions = []Version{{Issues: []Issue{issue}}}
	add(6, 1, 2)
	if len(s.Topics[0].Inherited) != 1 || s.Topics[0].Inherited[0] != issue || len(s.Topics[0].Versions[0].Issues) != 0 || s.Topics[1].Versions[0].Issues[0] != issue {
		t.Fatal("lost branch issue or rewrote history")
	}
	if len(s.Topics) != 2 || s.Topics[1].MergedInto != 1 || len(s.Topics[1].Events) != 2 || len(s.Topics[0].Events) != 6 || len(s.Topics[0].Versions[0].Members) != 3 || !s.due(s.Topics[0], now.Add(time.Hour)) {
		t.Fatal("merge lost history")
	}
	changed := s.Topics[0]
	changed.ReceiptChanged = true
	if s.due(changed, now.Add(48*time.Hour)) {
		t.Fatal("replacement review cleared")
	}
	delete(s.Pending, 1)
	add(7, 2, 0)
	if len(s.Topics[0].Events) != 7 || s.due(s.Topics[0], now.Add(time.Hour)) || !s.due(s.Topics[0], now.Add(25*time.Hour)) {
		t.Fatal("canonical timeline or timer")
	}
	s.detach(2)
	s.detach(2)
	if len(s.Topics[0].Inherited) != 0 || len(s.Topics[0].Events) != 5 || s.Topics[1].MergedInto != 0 || s.Topics[0].State != "review" {
		t.Fatal("undo did not recover branch")
	}
}

func TestPilotWindowAndBudget(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated loopback PostgreSQL")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil || cfg.ConnConfig.Host != "127.0.0.1" && cfg.ConnConfig.Host != "localhost" && cfg.ConnConfig.Host != "::1" {
		t.Fatal("loopback required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	schema := fmt.Sprintf("story_test_%d", time.Now().UnixNano())
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("pool")
	}
	defer pool.Close()
	exec := func(s string) {
		t.Helper()
		if _, e := pool.Exec(ctx, s); e != nil {
			t.Fatalf("fixture failed: %T", e)
		}
	}
	exec("create schema " + schema)
	defer exec("drop schema " + schema + " cascade")
	raw, err := os.ReadFile("../migration/sql/032.sql")
	if err != nil {
		t.Fatal(err)
	}
	exec(strings.ReplaceAll(string(raw), "__SCHEMA_Q__", schema))
	exec("create table topic_shadow_inputs(article_id integer,claim_token uuid,ready_at timestamptz,title text,summary text)")
	report := func(state string, n int) {
		t.Helper()
		body, e := Report(ctx, pool)
		var response struct {
			State     string
			Processed int
		}
		if e != nil || json.Unmarshal(body, &response) != nil || response.State != state || response.Processed != n || strings.Contains(string(body), "secret-text") {
			t.Fatal("invalid admin projection")
		}
	}
	report("off", 0)
	exec("insert into story_pilot default values")
	exec("insert into topic_shadow_inputs values(1,gen_random_uuid(),now()-interval '1 day','old','old'),(2,gen_random_uuid(),now(),'news','secret-text')")
	p := pass{pool: pool, check: func(context.Context) error { return nil }}
	if err = p.acquire(ctx); err != nil {
		t.Fatal("lease")
	}
	other := pass{pool: pool, check: p.check}
	if e := other.acquire(ctx); !errors.Is(e, pgx.ErrNoRows) {
		t.Fatal("double lease")
	}
	rows, e := p.load(ctx, time.Now().Add(time.Second))
	if e != nil || len(rows) != 1 || rows[0].ID != 2 {
		t.Fatal("window selection")
	}
	a := rows[0]
	a.Vector = []float32{1, 0}
	a.Decision = Decision{Kind: "development", Fact: "test"}
	p.state.apply(a)
	if e = p.save(ctx, &a); e != nil {
		t.Fatalf("save %T", e)
	}
	report("running", 1)
	exec("update topic_shadow_inputs set claim_token=gen_random_uuid() where article_id=2")
	fresh, err := p.load(ctx, time.Now().Add(time.Second))
	if err != nil || len(fresh) != 1 {
		t.Fatal("new receipt skipped")
	}
	if e = p.ingest(ctx, nil, fresh[0]); e != nil || p.state.Topics[0].State != "review" {
		t.Fatal("changed claim not flagged")
	}
	report("running", 2)
	rows, e = p.load(ctx, time.Now().Add(time.Second))
	if e != nil || len(rows) != 0 {
		t.Fatal("replayed receipt")
	}
	p.operation = "one"
	id, e := p.reserve(ctx, "responses", 5000)
	if e != nil {
		t.Fatal("reserve")
	}
	if _, e = p.reserve(ctx, "responses", 5000); !errors.Is(e, errPrior) {
		t.Fatal("ambiguous send repeated")
	}
	p.operation = "unrelated"
	if _, e = p.reserve(ctx, "responses", 1); !errors.Is(e, errUnknown) {
		t.Fatal("unresolved cost ignored")
	}
	if e = p.finish(ctx, id, 3000, 10, 4, false); e != nil {
		t.Fatal("settlement")
	}
	p.operation = "two"
	if _, e = p.reserve(ctx, "responses", maxNano); !errors.Is(e, errLimit) {
		t.Fatal("budget exceeded")
	}
	exec("insert into story_pilot_calls(operation,kind,nano,unknown) select 'fake'||i,'responses',1,false from generate_series(1,249) i")
	if _, e = p.reserve(ctx, "responses", 10); !errors.Is(e, errLimit) {
		t.Fatal("daily cap")
	}
	exec("update story_pilot set lease_until=now()-interval '1 second'")
	if e = other.acquire(ctx); e != nil || len(other.state.Topics) != 1 {
		t.Fatal("restart did not restore")
	}
	if !errors.Is(p.save(ctx, nil), errFenced) {
		t.Fatal("old owner wrote")
	}
	exec("update story_pilot set stopped=true")
	report("stopped", 2)
	if !errors.Is(other.save(ctx, nil), errFenced) {
		t.Fatal("manual stop")
	}
	exec("update story_pilot set stopped=false,started_at=now()-interval '168 hours',ends_at=now()")
	report("finished", 2)
	if !errors.Is(other.save(ctx, nil), errFenced) {
		t.Fatal("late write")
	}
	if _, e = other.reserve(ctx, "responses", 1); !errors.Is(e, errFenced) {
		t.Fatal("late charge")
	}
	if !errors.Is(p.acquire(ctx), pgx.ErrNoRows) {
		t.Fatal("restart extended pilot")
	}
}
