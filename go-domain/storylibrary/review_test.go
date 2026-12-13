package storylibrary

import (
	"errors"
	"testing"

	"github.com/Dzarlax-AI/evening-news/go-domain/storypilot"
)

func TestLibraryReviewDependencies(t *testing.T) {
	req := ReviewRequest{RunID: 1, ArticleID: 2, Revision: 4, Action: "detach"}
	for name, alter := range map[string]func(*Card){
		"parent of another article":    func(c *Card) { c.Links = append(c.Links, Link{ArticleID: 3, Parent: 2}) },
		"corrected by another article": func(c *Card) { c.Events[1].SupersededBy = 3 },
		"corrects another article":     func(c *Card) { c.Events[0].SupersededBy = 2 },
		"missing parent":               func(c *Card) { c.Links[1].Parent = 3 },
		"stale":                        func(c *Card) { c.Revision++ },
		"merged":                       func(c *Card) { c.MergedInto = 3 },
		"receipt changed":              func(c *Card) { c.ReceiptChanged = true },
	} {
		t.Run(name, func(t *testing.T) {
			c := Card{Topic: storypilot.Topic{ID: 1, Events: []storypilot.Article{{ID: 1}, {ID: 2}}}, Revision: 4, Links: []Link{{ArticleID: 1}, {ArticleID: 2, Parent: 1}}}
			alter(&c)
			rev := c.Revision
			if _, err := applyReview(&c, req); !errors.Is(err, ErrConflict) || c.Revision != rev || len(c.Events) != 2 {
				t.Fatal("unsafe detach accepted")
			}
		})
	}
}

func TestLibraryReviewRelatedStory(t *testing.T) {
	c := Card{Topic: storypilot.Topic{ID: 7, Reason: "ambiguous", Events: []storypilot.Article{{ID: 7}}}, Revision: 1, Links: []Link{{ArticleID: 7, Related: 9, Reason: "ambiguous"}}}
	req := ReviewRequest{RunID: 1, ArticleID: 7, Revision: 1, Action: "confirm"}
	if _, err := applyReview(&c, req); !errors.Is(err, ErrConflict) {
		t.Fatal("confirmed an unrelated story")
	}
	req.Action = "detach"
	if split, err := applyReview(&c, req); err != nil || split != nil || c.Links[0].Related != 0 || len(c.Events) != 1 || c.Reason != "" || c.Revision != 2 {
		t.Fatal("related link removal changed membership")
	}
}

func TestLibraryReconcilePostgres(t *testing.T) {
	pool := reportDB(t)
	ctx := t.Context()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("fixture failed %T", err)
		}
	}
	exec(`INSERT INTO story_library_runs(started_at,ends_at,through_at,total,processed,approximate,finished,catchup_done)
		SELECT '2025-01-01','2025-02-01','2025-02-01',3,3,0,true,true FROM generate_series(1,4)`)
	c := Card{Topic: storypilot.Topic{ID: 10, Events: []storypilot.Article{{ID: 10}, {ID: 11}, {ID: 12}}}, Revision: 1,
		Links: []Link{{ArticleID: 10}, {ArticleID: 11, Parent: 10}, {ArticleID: 12, Parent: 10}}}
	insert := func(run int64, c Card) {
		t.Helper()
		exec(`INSERT INTO story_library_versions(run_id,story_id,revision,available_at,data) VALUES($1,10,$2,'2025-01-01',$3)`, run, c.Revision, c)
	}
	insert(1, c)
	c.Revision = 5
	insert(2, c)
	c.Links[2].Parent = 11
	insert(3, c)
	insert(4, c)
	if err := Reconcile(ctx, pool, 1); err != nil {
		t.Fatalf("initial run %T", err)
	}
	exec(`UPDATE story_library_runs SET current_run=true WHERE id=1`)
	exec(`UPDATE story_library_runs SET abandoned=true, stopped=true WHERE id=4`)
	exec(`UPDATE story_library_runs SET catchup_done=false WHERE id=2`)
	for _, id := range []int64{1, 2, 4} {
		if !errors.Is(Reconcile(ctx, pool, id), ErrConflict) {
			t.Fatalf("ineligible run %d", id)
		}
	}
	exec(`UPDATE story_library_runs SET catchup_done=true WHERE id=2`)
	review := func(id, revision int64, action string) {
		t.Helper()
		if err := Review(ctx, pool, 10, ReviewRequest{RunID: 1, Revision: revision, ArticleID: id, Action: action}); err != nil {
			t.Fatalf("review failed %T", err)
		}
	}
	check := func(run int, versions, reviews int) {
		t.Helper()
		var count, audits int
		if err := pool.QueryRow(ctx, `SELECT count(*),(SELECT count(*) FROM story_library_reviews WHERE run_id=$1) FROM story_library_versions WHERE run_id=$1`, run).Scan(&count, &audits); err != nil || count != versions || audits != reviews {
			t.Errorf("unexpected writes for run %d, versions %d, reviews %d", run, count, audits)
		}
	}
	review(11, 1, "confirm")
	if err := Reconcile(ctx, pool, 2); err != nil {
		t.Fatalf("initial reconciliation %T", err)
	}
	check(2, 2, 1)
	review(12, 2, "detach")
	if !errors.Is(Reconcile(ctx, pool, 3), ErrConflict) {
		t.Fatal("incompatible parent accepted")
	}
	check(3, 1, 0)
	for range 2 {
		if err := Reconcile(ctx, pool, 2); err != nil {
			t.Fatalf("incremental reconciliation %T", err)
		}
		check(1, 4, 2)
		check(2, 4, 2)
	}
	var ok bool
	if err := pool.QueryRow(ctx, `SELECT data->'links'->1->>'confirmed'='true' AND jsonb_array_length(data->'events')=2
		AND EXISTS(SELECT FROM story_library_versions WHERE run_id=2 AND story_id=12 AND revision=1)
		FROM story_library_versions WHERE run_id=2 AND story_id=10 AND revision=7`).Scan(&ok); err != nil || !ok {
		t.Fatal("replayed decisions missing")
	}
}
