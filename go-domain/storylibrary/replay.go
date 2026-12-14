package storylibrary

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-domain/storypilot"
	"github.com/Dzarlax-AI/evening-news/go-domain/topicshadow"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type index interface {
	Ready(context.Context) (int, error)
	Put(context.Context, []topicshadow.LibraryPoint) error
	Before(context.Context, []float32, time.Time) ([]int64, error)
}

func Run(ctx context.Context, pool *pgxpool.Pool, guard func(context.Context) error, key func(context.Context) (string, error), open func(int64) (*topicshadow.LibraryIndex, error)) {
	for ctx.Err() == nil {
		r := &run{pool: pool, guard: guard}
		if err := r.claim(ctx); err == nil {
			idx, err := open(r.id)
			if err != nil {
				err = errIndex
			} else {
				p := &journal{run: r, key: key}
				err = r.replay(ctx, idx, p.embed, p.ask)
				if err == nil && r.processed == r.total {
					var done bool
					if err = pool.QueryRow(ctx, "SELECT catchup_done AND finished FROM story_library_runs WHERE id=$1", r.id).Scan(&done); err == nil && done {
						err = Reconcile(ctx, pool, r.id)
					}
				}
			}
			r.release(err)
			if err != nil && ctx.Err() == nil {
				log.Print("library replay paused")
			}
		} else if !errors.Is(err, pgx.ErrNoRows) && ctx.Err() == nil {
			log.Print("library claim deferred")
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Second):
		}
	}
}

func point(a storypilot.Article, v []float32) topicshadow.LibraryPoint {
	return topicshadow.LibraryPoint{ID: a.ID, Vector: v, Payload: map[string]int64{"ready": a.At.UnixMicro()}}
}

func (r *run) restore(ctx context.Context, idx index) error {
	var unknown bool
	if err := r.pool.QueryRow(ctx, "SELECT EXISTS(SELECT FROM story_library_calls WHERE run_id=$1 AND unknown AND "+unresolved+")", r.id).Scan(&unknown); err != nil {
		return err
	}
	if unknown {
		return errUnknown
	}
	// Ready checks existence first, including after a lost create response.
	var count int
	err := r.indexCall(ctx, "ready", func(attempt context.Context) error {
		var e error
		count, e = idx.Ready(attempt)
		return e
	})
	if err != nil {
		return err
	}
	if count != r.processed {
		// Reconstruct a lost collection entirely from durable vectors. The next
		// item may already have been upserted before an interrupted SQL commit.
		for off := 0; off < r.processed; off += 64 {
			if err = r.renewIndexLease(ctx); err != nil {
				return err
			}
			rows, e := r.pool.Query(ctx, `SELECT article_id,ready_at,embedding FROM story_library_items WHERE run_id=$1 AND seq>$2 AND seq<=$3 ORDER BY seq`, r.id, off, min(off+64, r.processed))
			if e != nil {
				return e
			}
			var pts []topicshadow.LibraryPoint
			var a storypilot.Article
			var v []float32
			_, e = pgx.ForEachRow(rows, []any{&a.ID, &a.At, &v}, func() error {
				pts = append(pts, point(a, append([]float32(nil), v...)))
				return nil
			})
			if e != nil {
				return e
			}
			if len(pts) != min(64, r.processed-off) {
				return errIndex
			}
			if err = r.indexCall(ctx, "rebuild", func(attempt context.Context) error { return idx.Put(attempt, pts) }); err != nil {
				return err
			}
		}
	}
	r.memory = newMemory()
	rows, err := r.pool.Query(ctx, `SELECT DISTINCT ON(story_id) data FROM story_library_versions WHERE run_id=$1 ORDER BY story_id,revision DESC`, r.id)
	if err != nil {
		return err
	}
	var data []byte
	_, err = pgx.ForEachRow(rows, []any{&data}, func() error {
		var c Card
		if e := json.Unmarshal(data, &c); e != nil {
			return e
		}
		r.remember(c)
		return nil
	})
	return err
}

// Each revision and cursor advance commit together. Between articles the
// historical clock may produce an edition without consuming another input.
func (r *run) save(ctx context.Context, c Card, at time.Time, seq int) error {
	if err := r.guard(ctx); err != nil {
		return err
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = r.lock(ctx, tx); err != nil {
		return err
	}
	c.Revision++
	if _, err = tx.Exec(ctx, `INSERT INTO story_library_versions(run_id,story_id,revision,available_at,data) VALUES($1,$2,$3,$4,$5)`, r.id, c.ID, c.Revision, at, c); err != nil {
		return err
	}
	if seq != r.processed {
		tag, e := tx.Exec(ctx, `UPDATE story_library_items SET indexed=true WHERE run_id=$1 AND seq=$2 AND decision IS NOT NULL AND embedding IS NOT NULL`, r.id, seq)
		if e != nil {
			return e
		}
		if tag.RowsAffected() != 1 {
			return errFence
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE story_library_runs SET processed=$2,through_at=$3 WHERE id=$1`, r.id, seq, at); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	r.remember(c)
	r.processed = seq
	r.through = &at
	return nil
}

func (r *run) publish(ctx context.Context, c Card, at time.Time, seq int, ask storypilot.Ask) error {
	if storypilot.LibraryDue(c.Topic, c.Pending, at) {
		r.op = fmt.Sprintf("edit:%d:%d", c.ID, c.Revision+1)
		updated, err := storypilot.LibraryPublish(ctx, ask, c.Topic, c.Pending, at)
		if err != nil {
			return err
		}
		c.Topic = updated
		c.Pending = storypilot.LibraryPending{}
	}
	return r.save(ctx, c, at, seq)
}
func (r *run) advance(ctx context.Context, until time.Time, ask storypilot.Ask) error {
	for {
		var next int64
		var at time.Time
		for id, when := range r.timers {
			if !when.After(until) && (next == 0 || when.Before(at) || when.Equal(at) && id < next) {
				next, at = id, when
			}
		}
		if next == 0 {
			return nil
		}
		if err := r.publish(ctx, r.cards[next], at, r.processed, ask); err != nil {
			return err
		}
	}
}

type embedFunc func(context.Context, []string) ([][]float32, error)

func (r *run) replay(ctx context.Context, idx index, embed embedFunc, ask storypilot.Ask) error {
	if err := r.restore(ctx, idx); err != nil {
		return err
	}
	for r.processed < r.total {
		if r.processed >= checkpoint && !r.approved {
			return nil
		}
		if err := r.step(ctx, idx, embed, ask); err != nil {
			return err
		}
	}
	if r.processed >= checkpoint && !r.approved {
		return nil
	}
	if err := r.advance(ctx, r.end, ask); err != nil {
		return err
	}
	if err := r.guard(ctx); err != nil {
		return err
	}
	tag, err := r.pool.Exec(ctx, `UPDATE story_library_runs SET finished=true,through_at=ends_at,lease_until=NULL WHERE `+activeRun+` AND processed=total`, r.id, r.epoch)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errFence
	}
	return nil
}

func (r *run) step(ctx context.Context, idx index, embed embedFunc, ask storypilot.Ask) error {
	if err := r.guard(ctx); err != nil {
		return err
	}
	seq := r.processed + 1
	var a storypilot.Article
	var vector []float32
	var raw []byte
	err := r.pool.QueryRow(ctx, `SELECT article_id,ready_at,title,summary,embedding,decision FROM story_library_items WHERE run_id=$1 AND seq=$2`, r.id, seq).Scan(&a.ID, &a.At, &a.Title, &a.Summary, &vector, &raw)
	if err != nil {
		return err
	}
	if a.At.Before(r.start) || !a.At.Before(r.end) || r.through != nil && a.At.Before(*r.through) {
		return errFence
	}
	if err = r.advance(ctx, a.At, ask); err != nil {
		return err
	}
	a.Title, a.Summary = storypilot.LibraryInput(a.Title, a.Summary)
	if len(vector) == 0 {
		r.op = fmt.Sprintf("vector:%d", a.ID)
		vectors, e := embed(ctx, []string{a.Title + "\n" + a.Summary})
		if e != nil {
			return e
		}
		vector = vectors[0]
		tag, e := r.pool.Exec(ctx, `UPDATE story_library_items SET embedding=$4 WHERE run_id=$1 AND seq=$3 AND embedding IS NULL AND EXISTS(SELECT FROM story_library_runs WHERE `+activeRun+")", r.id, r.epoch, seq, vector)
		if e != nil {
			return e
		}
		if tag.RowsAffected() != 1 {
			return errFence
		}
	}
	var v verdict
	if len(raw) > 0 {
		if err = json.Unmarshal(raw, &v); err != nil {
			return err
		}
	} else {
		var neighbors []int64
		if err = r.indexCall(ctx, "query", func(attempt context.Context) error {
			var e error
			neighbors, e = idx.Before(attempt, vector, a.At)
			return e
		}); err != nil {
			return err
		}
		r.op = fmt.Sprintf("classify:%d", a.ID)
		v, err = r.classify(ctx, ask, a, neighbors)
		if errors.Is(err, errReview) {
			v = verdict{Decision: storypilot.Decision{Kind: "context", Review: true, Reason: "Ответ AI не подтверждён. Нужна ручная проверка."}}
		} else if storypilot.LibraryInvalid(err) {
			v = verdict{Decision: storypilot.Decision{Kind: "context", Review: true, Reason: "Ответ не прошёл проверку формата."}}
		} else if err != nil {
			return err
		}
		tag, e := r.pool.Exec(ctx, `UPDATE story_library_items SET decision=$4 WHERE run_id=$1 AND seq=$3 AND decision IS NULL AND EXISTS(SELECT FROM story_library_runs WHERE `+activeRun+")", r.id, r.epoch, seq, v)
		if e != nil {
			return e
		}
		if tag.RowsAffected() != 1 {
			return errFence
		}
	}
	points := []topicshadow.LibraryPoint{point(a, vector)}
	if err = r.indexCall(ctx, "upsert", func(attempt context.Context) error { return idx.Put(attempt, points) }); err != nil {
		return err
	}
	return r.publish(ctx, r.apply(a, v), a.At, seq, ask)
}
