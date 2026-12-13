package storypilot

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestArchiveResume(t *testing.T) {
	archiveFixture(t, func(ctx context.Context, pool *pgxpool.Pool, exec func(string)) {
		exec(`INSERT INTO story_archive(started_at,ends_at,total,approximate) VALUES(now()-interval '3 months',now()-interval '1 month',101,101);
INSERT INTO story_archive_items(seq,article_id,ready_at,approximate,title,summary,embedding,decision)
SELECT i,i,started_at+(i/2)*interval '1 minute',true,'fixture','summary',
CASE WHEN i<=99 THEN ARRAY[1::real] END,CASE WHEN i<=99 THEN '{"kind":"development","confidence":"reported","fact":"fixture"}'::jsonb END
FROM story_archive,generate_series(1,101)i`)
		a := &archiveRun{pass: &pass{pool: pool, check: func(context.Context) error { return nil }}}
		calls := 0
		api := &Provider{Key: func(context.Context) (string, error) { return "fixture", nil }, Reserve: a.reserve, Finish: a.finish, transport: pilotTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			defer r.Body.Close()
			w := httptest.NewRecorder()
			if strings.HasSuffix(r.URL.Path, "embeddings") {
				v := make([]float32, 1536)
				v[0] = 1
				json.NewEncoder(w).Encode(map[string]any{"model": vectorModel, "usage": map[string]int{"prompt_tokens": 17, "total_tokens": 17}, "data": []any{map[string]any{"index": 0, "embedding": v}}})
			} else {
				d, _ := json.Marshal(Decision{Fact: "Событие", Reason: "Новая история", Kind: "development", Confidence: "reported", Evidence: []int64{}})
				q, _ := json.Marshal(string(d))
				w.Write([]byte(strings.Replace(pilotResponse, `"{\"id\":7}"`, string(q), 1)))
			}
			return w.Result(), nil
		})}
		run := func() {
			t.Helper()
			if err := a.claim(ctx); err != nil {
				t.Fatal(err)
			}
			err := a.replay(ctx, api)
			a.releaseArchive(err)
			if err != nil {
				t.Fatal(err)
			}
		}
		run()
		if calls != 2 || a.processed != 100 || !errors.Is(a.claim(ctx), pgx.ErrNoRows) {
			t.Fatal("checkpoint missed", calls, a.processed)
		}
		exec("UPDATE story_archive SET checkpoint_ok=true,reason='' WHERE processed=100 AND reason<>'' AND lease_until IS NULL")
		a = &archiveRun{pass: &pass{pool: pool, check: a.check}}
		api.Reserve, api.Finish = a.reserve, a.finish
		run()
		if calls != 4 || a.processed != 101 || !errors.Is(a.claim(ctx), pgx.ErrNoRows) {
			t.Fatal("resume failed")
		}
		var finished bool
		if err := pool.QueryRow(ctx, "SELECT finished AND through_at=ends_at AND (SELECT count(*) FROM story_archive_calls WHERE NOT unknown)=4 FROM story_archive").Scan(&finished); err != nil || !finished {
			t.Fatal("did not finish")
		}
		at := a.start
		topic := Topic{ID: 1, State: "active", Versions: []Version{{}}, Events: []Article{{ID: 1, At: at, Kind: "development"}, {ID: 2, At: at, Kind: "development"}, {ID: 3, At: at, Kind: "development"}}}
		a.state.Topics = []Topic{topic}
		a.state.Pending = map[int64]pending{1: {Since: at, Count: 1}}
		a.through = &at
		exec("UPDATE story_archive SET finished=false,lease_until=now()+interval '2 minutes'")
		seen := 0
		err := a.advance(ctx, func(_ context.Context, _ string, input any, _ map[string]any, _ any, _ int) error {
			seen++
			if !input.(map[string]any)["as_of"].(time.Time).Equal(at.Add(24 * time.Hour)) {
				t.Fatal("wrong deadline")
			}
			return ErrHold
		}, a.end)
		if err != nil || seen != 1 {
			t.Fatal("missed deadline", err, seen)
		}
	})
}
