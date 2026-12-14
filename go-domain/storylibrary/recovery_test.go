package storylibrary

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/Dzarlax-AI/evening-news/go-domain/storypilot"
)

func recoveryFixture(t *testing.T) *journal {
	t.Helper()
	ctx := t.Context()
	pool := reportDB(t)
	_, err := pool.Exec(ctx, `INSERT INTO story_library_runs(started_at,ends_at,total,approximate) VALUES(now()-interval '1 day',now(),1,0);
 INSERT INTO story_library_items(run_id,seq,article_id,ready_at,approximate,title,summary,embedding)
 VALUES(1,1,3477,now()-interval '1 hour',false,'fixture','summary',ARRAY[1]::real[])`)
	if err != nil {
		t.Fatal("fixture")
	}
	j := &journal{run: &run{pool: pool, guard: func(context.Context) error { return nil }}}
	if err = j.claim(ctx); err != nil {
		t.Fatal(err)
	}
	return j
}

func TestUncertainRestart(t *testing.T) {
	ctx := t.Context()
	j := recoveryFixture(t)
	j.op = "classify:3477"
	id, err := j.reserve(ctx, "responses", 2474375)
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(j.restore(ctx, &fakeIndex{}), errUnknown) {
		t.Fatal("active request skipped")
	}
	if !errors.Is(j.uncertain(ctx, id, "gateway"), errReview) {
		t.Fatal("missing review")
	}
	if !errors.Is(j.finish(ctx, id, 1, 1, 1, false), errFence) {
		t.Fatal("late write")
	}
	if _, err = j.reserve(ctx, "responses", 1); !errors.Is(err, errPrior) {
		t.Fatal("duplicate reservation")
	}
	j.op = "next"
	if _, err = j.reserve(ctx, "responses", BudgetNano-2474375+1); !errors.Is(err, errBudget) {
		t.Fatal("hold excluded")
	}
	j.release(nil)
	if err = j.claim(ctx); err != nil {
		t.Fatal(err)
	}
	idx := &fakeIndex{}
	if err = j.replay(ctx, idx, nil, j.ask); err != nil || idx.count != 1 || j.cards[3477].State != "review" {
		t.Fatal("restart", err)
	}
	body, err := Report(ctx, j.pool, Query{})
	var p reportPage
	if err != nil || json.Unmarshal(body, &p) != nil || p.Processed != 1 || p.Calls != 1 || p.ReservedUSD != 0.002474375 || p.ConfirmedUSD != 0 || p.CostUSD != p.ReservedUSD {
		t.Fatal("incorrect accounting", err)
	}
}

func TestUncertainLimits(t *testing.T) {
	ctx := t.Context()
	j := recoveryFixture(t)
	for i, op := range []string{"classify:1", "edit:2:1", "classify:3"} {
		j.op = op
		id, err := j.reserve(ctx, "responses", 20)
		if err != nil {
			t.Fatal(err)
		}
		err = j.uncertain(ctx, id, "timeout")
		if i == 0 && !errors.Is(err, errReview) || i == 1 && !storypilot.LibraryInvalid(err) || i == 2 && !errors.Is(err, errBurst) {
			t.Fatal(i, err)
		}
	}
	if !errors.Is(j.restore(ctx, &fakeIndex{}), errUnknown) {
		t.Fatal("burst bypassed")
	}
}

func TestUncertainBlocks(t *testing.T) {
	for _, code := range []string{"usage", "blocked", "lost_response"} {
		j := recoveryFixture(t)
		j.op = "classify:1"
		kind := "responses"
		if code == "lost_response" {
			j.op = "vector:1"
			kind = "embeddings"
		}
		id, err := j.reserve(t.Context(), kind, 100)
		if err != nil || !errors.Is(j.uncertain(t.Context(), id, code), errUnknown) {
			t.Fatal(code)
		}
		if !errors.Is(j.restore(t.Context(), &fakeIndex{}), errUnknown) {
			t.Fatal("unsafe restart")
		}
	}
}
