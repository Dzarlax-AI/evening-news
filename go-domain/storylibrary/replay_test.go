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
	"github.com/Dzarlax-AI/evening-news/go-domain/topicshadow"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestLibraryContinuity(t *testing.T) {
	at := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	if supported(storypilot.Article{Title: "One two", Summary: "three four"}, "two three four") {
		t.Fatal("invented quote")
	}
	m := newMemory()
	add := func(id int64, when time.Time, parent int64, kind string) Card {
		v := verdict{Decision: storypilot.Decision{Parent: parent, Kind: kind, Fact: "Событие", Confidence: "reported"}, Anchors: []string{"Барич", "Barič"}}
		c := m.apply(storypilot.Article{ID: id, At: when}, v)
		m.remember(c)
		return c
	}
	add(1, at, 0, "development")
	if c := add(2, at.AddDate(1, 0, 0), 1, "context"); c.Revived {
		t.Fatal("anniversary revived story")
	}
	a := storypilot.Article{ID: 3, At: at.AddDate(3, 0, 0), Title: "Barič", Summary: "Суд рассмотрел дело о взрыве на заводе"}
	near, _, _ := m.candidates(a, nil)
	if len(near) != 1 {
		t.Fatal("lost alias")
	}
	ask := func(_ context.Context, _ string, _ any, spec map[string]any, out any, _ int) error {
		if spec["properties"].(map[string]any)["bridge"] == nil {
			t.Fatal("missing evidence requirement")
		}
		*out.(*verdict) = verdict{Decision: storypilot.Decision{Parent: near[0].ID, Fact: "Суд рассмотрел дело", Confidence: "reported", Kind: "development"}, Bridge: "дело о взрыве на заводе"}
		return nil
	}
	v, err := m.classify(t.Context(), ask, a, nil)
	if err != nil || v.Review {
		t.Fatal(err)
	}
	c := m.apply(a, v)
	if !c.Revived || c.ID != 1 || len(c.Events) != 3 {
		t.Fatal("continuation lost")
	}
	a.Summary = "Другой взрыв на том же заводе"
	v, err = m.classify(t.Context(), ask, a, nil)
	if err != nil || !v.Review || v.Parent != 0 || m.apply(a, v).ID != 3 {
		t.Fatal("unverified bridge admitted")
	}
	m.remember(c)
	if past, _, _ := m.candidates(a, []int64{1, 2, 3}); len(past) != 0 {
		t.Fatal("tie leaked")
	}
}

type fakeIndex struct {
	count int
	fail  bool
	lost  func(context.Context, []topicshadow.LibraryPoint) error
}

func (i *fakeIndex) Ready(context.Context) (int, error)                            { return i.count, nil }
func (i *fakeIndex) Before(context.Context, []float32, time.Time) ([]int64, error) { return nil, nil }
func (i *fakeIndex) Put(ctx context.Context, p []topicshadow.LibraryPoint) error {
	if i.fail {
		return errIndex
	}
	if i.lost != nil && p[0].ID == 2 {
		if err := i.lost(ctx, p); err != nil {
			return err
		}
		i.lost = nil
	}
	i.count += len(p)
	return nil
}
func TestLibraryCheckpoint(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires loopback postgres")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil || cfg.ConnConfig.Host != "127.0.0.1" && cfg.ConnConfig.Host != "localhost" && cfg.ConnConfig.Host != "::1" {
		t.Fatal("loopback required")
	}
	ctx := t.Context()
	schema := fmt.Sprintf("lib_replay_%d", time.Now().UnixNano())
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	exec := func(q string) {
		t.Helper()
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE SCHEMA " + schema)
	defer exec("DROP SCHEMA " + schema + " CASCADE")
	raw, err := libraryDDL(t)
	if err != nil {
		t.Fatal(err)
	}
	exec(strings.ReplaceAll(string(raw), "__SCHEMA_Q__", schema))
	exec(`INSERT INTO story_library_runs(started_at,ends_at,total,approximate) VALUES(now()-interval '3 years',now(),101,101);
 INSERT INTO story_library_items(run_id,seq,article_id,ready_at,approximate,title,summary)
 SELECT id,i,i,started_at+i*interval '1 hour',true,'fixture','summary' FROM story_library_runs,generate_series(1,101)i`)
	r := &run{pool: pool, guard: func(context.Context) error { return nil }}
	idx := &fakeIndex{fail: true}
	charge := func(kind string) {
		id, e := r.reserve(ctx, kind, 10)
		if e != nil {
			t.Fatal(e)
		}
		if e = r.finish(ctx, id, 5, 1, 1, false); e != nil {
			t.Fatal(e)
		}
	}
	embed := func(context.Context, []string) ([][]float32, error) {
		charge("embeddings")
		return [][]float32{{1}}, nil
	}
	ask := func(_ context.Context, _ string, _ any, _ map[string]any, out any, _ int) error {
		charge("responses")
		*out.(*verdict) = verdict{Decision: storypilot.Decision{Kind: "development", Fact: "test", Confidence: "reported"}}
		return nil
	}
	runPass := func(want error) {
		t.Helper()
		if e := r.claim(ctx); e != nil {
			t.Fatal(e)
		}
		e := r.replay(ctx, idx, embed, ask)
		r.release(e)
		if !errors.Is(e, want) {
			t.Fatal(e)
		}
	}
	runPass(errIndex)
	exec("UPDATE story_library_runs SET reason=''")
	idx.fail = false
	idx.lost = lostAck(t)
	runPass(nil)
	if r.processed != 100 || r.claim(ctx) == nil {
		t.Fatal("checkpoint ignored")
	}
	exec("UPDATE story_library_runs SET checkpoint_ok=true,reason='' WHERE processed=100 AND reason<>''")
	idx.count = 0
	runPass(nil)
	if r.processed != 101 || idx.count != 101 || r.claim(ctx) == nil {
		t.Fatal("restore failed")
	}
	var ok bool
	if err = pool.QueryRow(ctx, `SELECT finished AND processed=total AND (SELECT count(*) FROM story_library_calls)=202 AND (SELECT count(*) FROM story_library_versions)=101 FROM story_library_runs`).Scan(&ok); err != nil || !ok {
		t.Fatal("duplicate or missing operation", err)
	}
	body, err := Report(ctx, pool, Query{ID: 1})
	if err != nil || !json.Valid(body) {
		t.Fatal("unreadable result", err)
	}
	checkProposal := func(want string) {
		t.Helper()
		result, e := Proposals(ctx, pool)
		if e != nil || !strings.Contains(string(result), want) {
			t.Fatal(string(result), e)
		}
	}
	checkProposal("[]")
	exec(`INSERT INTO story_library_proposals(run_id,batch_id,story_id,revision,target_id,target_revision,payload)
 VALUES(1,1,1,1,2,1,'{"preview":{"action":"merge"}}')`)
	checkProposal(`"stale": false`)
	exec(`INSERT INTO story_library_versions(run_id,story_id,revision,available_at,data) VALUES(1,2,2,now(),'{}')`)
	checkProposal(`"stale": true`)
	exec("UPDATE story_library_runs SET finished=false")
	if err = r.claim(ctx); err != nil {
		t.Fatal(err)
	}
	r.op = "charged"
	j := &journal{run: r}
	if id, e := r.reserve(ctx, "responses", 30); e != nil || r.finish(ctx, id, 0, 0, 0, false) != nil {
		t.Fatal("rejection not recorded")
	}
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	var value []int
	if e := j.record(child, "fixture", &value, func(p *storypilot.Provider) error {
		id, e := p.Reserve(child, "responses", 30)
		if e != nil {
			return e
		}
		if e = p.Finish(child, id, 7, 1, 1, false); e != nil {
			return e
		}
		cancel()
		value = []int{7}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	value = nil
	if e := j.record(ctx, "fixture", &value, func(*storypilot.Provider) error { t.Fatal("charged twice"); return nil }); e != nil || len(value) != 1 || value[0] != 7 {
		t.Fatal("settled result lost", e)
	}
	if !errors.Is(j.record(ctx, "different", &value, nil), errPrior) {
		t.Fatal("wrong input reused")
	}
	r.op = "cap"
	if _, err = r.reserve(ctx, "responses", BudgetNano); !errors.Is(err, errBudget) {
		t.Fatal("budget bypass")
	}
	id, err := r.reserve(ctx, "responses", 15)
	if err != nil || !errors.Is(r.finish(ctx, id, 15, 0, 0, true), errUnknown) {
		t.Fatal("unknown not held")
	}
	r.op = "other"
	if _, err = r.reserve(ctx, "responses", 1); !errors.Is(err, errUnknown) {
		t.Fatal("continued after unknown")
	}
}

func TestFourStoryRecallAcrossYears(t *testing.T) {
	now := time.Date(2025, 12, 2, 0, 0, 0, 0, time.UTC)
	names := []string{"ALTA Banka", "IPO Anthropic", "Выборы", "Прва искра Барич"}
	m := newMemory()
	for i, name := range names {
		id := int64(i + 1)
		c := m.apply(storypilot.Article{ID: id, At: now, Title: name}, verdict{Decision: storypilot.Decision{Kind: "development", Confidence: "reported", Fact: name}, Anchors: []string{name}})
		m.remember(c)
	}
	for i, name := range names {
		a := storypilot.Article{ID: int64(i + 10), Title: "Продолжение истории " + name, At: now.AddDate(4, 0, 0)}
		near, _, _ := m.candidates(a, nil)
		if len(near) != 1 || near[0].ID != int64(i+1) {
			t.Errorf("missed isolated story %d", i)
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
