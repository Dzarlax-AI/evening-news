package storyrouting

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"log"
	"time"
)

type Lookup func(context.Context, int64, string, string, string) ([]float32, error)
type stream struct {
	cursor   time.Time
	cursorID int64
	builder  *Builder
	rev      string
	seq      int
}

func Run(ctx context.Context, pool *pgxpool.Pool, check func(context.Context) error, lookup Lookup) {
	var s stream
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	for {
		pass, cancel := context.WithTimeout(ctx, 3*time.Minute)
		if check(pass) == nil {
			if err := s.cycle(pass, pool, check, lookup); err != nil {
				s = stream{}
				if ctx.Err() == nil {
					log.Print("story edition catch-up deferred")
				}
			}
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

const compactRatings = `WITH expired AS (DELETE FROM story_ratings WHERE updated_at < now()-interval '90 days'
 RETURNING (updated_at AT TIME ZONE 'Europe/Belgrade')::date AS day,revision,platform,story_id,article_id,vote,reason)
 INSERT INTO story_rating_history(day,revision,platform,story_id,article_id,vote,reason,n)
 SELECT day,revision,platform,story_id,article_id,vote,reason,count(*) FROM expired GROUP BY 1,2,3,4,5,6,7
 ON CONFLICT(day,revision,platform,story_id,article_id,vote,reason) DO UPDATE SET n=story_rating_history.n+excluded.n`

func (s *stream) cycle(ctx context.Context, pool *pgxpool.Pool, check func(context.Context) error, lookup Lookup) error {
	if _, err := pool.Exec(ctx, compactRatings); err != nil {
		return err
	}
	var rev string
	var source int64
	var end time.Time
	var last int
	err := pool.QueryRow(ctx, `SELECT e.revision,e.source_run,r.ends_at,coalesce((SELECT max(seq) FROM story_assignments WHERE revision=e.revision),0)
 FROM story_editions e JOIN story_library_runs r ON r.id=e.source_run WHERE active AND streaming`).Scan(&rev, &source, &end, &last)
	if errors.Is(err, pgx.ErrNoRows) {
		*s = stream{}
		return nil
	}
	if err != nil {
		return err
	}
	if rev != s.rev || s.seq > last {
		*s = stream{rev: rev, builder: NewBuilder()}
	}
	for s.seq < last {
		rows, err := pool.Query(ctx, `SELECT a.seq,a.article_id,a.story_id,a.event_id,a.approximate,
 coalesce(b.title,f.title),left(coalesce(b.summary,f.summary),300),coalesce(b.embedding,f.embedding),
 coalesce(b.decision->>'event_date',''),b.decision->'anchors',floor(extract(epoch from a.ready_at)/86400)::int
 FROM story_assignments a LEFT JOIN story_library_items b ON b.run_id=$2 AND b.article_id=a.article_id
 LEFT JOIN story_stream_inputs f ON f.revision=a.revision AND f.seq=a.seq
 WHERE a.revision=$1 AND a.seq>$3 AND a.seq<=$4 ORDER BY a.seq LIMIT 128`, rev, source, s.seq, last)
		if err != nil {
			return err
		}
		before := s.seq
		for rows.Next() {
			var a Assignment
			var d Document
			var raw []byte
			if err = rows.Scan(&a.Seq, &a.ArticleID, &a.StoryID, &a.EventID, &a.Approx, &d.Title, &d.Summary, &d.Vec, &d.Date, &raw, &d.Day); err != nil {
				rows.Close()
				return err
			}
			d.ID, d.Seq, d.Approx = a.ArticleID, a.Seq, a.Approx
			if len(raw) > 0 {
				if err = json.Unmarshal(raw, &d.Anchors); err != nil {
					rows.Close()
					return err
				}
			}
			if err = s.builder.Restore(d, a); err != nil {
				rows.Close()
				return err
			}
			s.seq++
		}
		if rows.Err() != nil {
			return rows.Err()
		}
		if before == s.seq {
			return errors.New("incomplete edition")
		}
	}
	rows, err := pool.Query(ctx, `SELECT t.article_id,t.claim_token::text,t.ready_at,t.title,t.summary,p.embedding
 FROM topic_shadow_inputs t JOIN articles a ON a.id=t.article_id AND a.completed_processing_claim=t.claim_token
 LEFT JOIN story_pilot_inputs p ON p.article_id=t.article_id AND p.claim_token=t.claim_token
 WHERE (t.ready_at,t.article_id) > (SELECT ready_at,article_id FROM story_assignments
 WHERE revision=$1 AND seq=$5) AND t.ready_at>=$2 AND (t.ready_at,t.article_id)>($3,$4) AND a.processing_state='completed' AND a.is_advertisement IS NOT TRUE
 AND NOT EXISTS(SELECT FROM story_assignments x WHERE x.revision=$1 AND x.article_id=t.article_id)
 ORDER BY t.ready_at,t.article_id LIMIT 50`, rev, end, s.cursor, s.cursorID, last)
	if err != nil {
		return err
	}
	type input struct {
		ID             int64
		Claim          string
		At             time.Time
		Title, Summary string
		Vec            []float32
	}
	batch, err := pgx.CollectRows(rows, pgx.RowToStructByPos[input])
	if err != nil {
		return err
	}
	for _, x := range batch {

		if len(x.Vec) == 0 {
			x.Vec, err = lookup(ctx, x.ID, x.Claim, x.Title, x.Summary)
			if err != nil {
				log.Print("story vector unavailable")
				return nil
			}
			if len(x.Vec) == 0 {
				// Hold the ordered prefix while indexing catches up. Once a newer
				// assignment commits, older gaps stay in the ordinary feed.
				if time.Since(x.At) < 30*time.Minute {
					return nil
				}
				s.cursor, s.cursorID = x.At, x.ID
				continue
			}
		}
		s.cursor, s.cursorID = x.At, x.ID
		text := []rune(x.Summary)
		d := Document{ID: x.ID, Title: x.Title, Summary: string(text[:min(300, len(text))]), Seq: s.seq + 1, Vec: x.Vec, Day: int(x.At.Unix() / 86400)}
		a, err := s.builder.Append(d)
		if err != nil {
			return err
		}
		if err = check(ctx); err != nil {
			return err
		}
		tag, err := pool.Exec(ctx, `WITH assigned AS (
 INSERT INTO story_assignments(revision,seq,article_id,story_id,event_id,reason,ready_at,approximate)
 SELECT revision,$2,$3,$4,$5,$6,$7,false FROM story_editions WHERE revision=$1 AND active AND streaming
 RETURNING revision,seq)
 INSERT INTO story_stream_inputs(revision,seq,title,summary,embedding) SELECT revision,seq,$8,$9,$10 FROM assigned`, rev, a.Seq, a.ArticleID, a.StoryID, a.EventID, a.Reason, x.At, d.Title, d.Summary, d.Vec)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errors.New("edition changed")
		}
		s.seq++
	}
	if len(batch) < 50 {
		s.cursor = time.Time{}
		s.cursorID = 0
	}
	return nil
}
