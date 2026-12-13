package storypilot

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"time"
)

const maxNano = int64(1_000_000_000)
const dailyLimit = 250

var errFenced = errors.New("pilot inactive")
var errLimit = errors.New("pilot limit")
var errUnknown = errors.New("pilot cost unknown")
var errPrior = errors.New("pilot call already reserved")

type pending struct {
	Count  int
	Since  time.Time
	Urgent bool
}
type snapshot struct {
	Topics  []Topic           `json:"topics"`
	Pending map[int64]pending `json:"pending"`
}
type pass struct {
	pool       *pgxpool.Pool
	check      func(context.Context) error
	epoch      int64
	start, end time.Time
	state      snapshot
	operation  string
	vectors    map[int64][]float32
}

func Report(ctx context.Context, pool *pgxpool.Pool) (json.RawMessage, error) {
	var raw []byte
	err := pool.QueryRow(ctx, `SELECT json_build_object(
 'started_at',started_at,'ends_at',ends_at,'through',through_at,'processed',(select count(*) from story_pilot_inputs),
 'state',CASE WHEN stopped THEN 'stopped' WHEN clock_timestamp()>=ends_at THEN 'finished'
 WHEN reason<>'' THEN 'paused' ELSE 'running' END,
 'reason',reason,'calls',(SELECT count(*) FROM story_pilot_calls),
 'cost_usd',(SELECT COALESCE(sum(nano),0)/1000000000.0 FROM story_pilot_calls),
 'limit_usd',1,'topics',snapshot->'topics') from story_pilot WHERE singleton`).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return json.RawMessage(`{"state":"off","limit_usd":1,"processed":0,"calls":0,"cost_usd":0,"topics":[]}`), nil
	}
	return raw, err
}
func (p *pass) acquire(ctx context.Context) error {
	var raw []byte
	var undo *int64
	err := p.pool.QueryRow(ctx, `UPDATE story_pilot SET epoch=epoch+1,lease_until=clock_timestamp()+interval '13 minutes'
 WHERE singleton AND NOT stopped AND started_at<=clock_timestamp() AND ends_at>clock_timestamp()
 AND (lease_until IS NULL OR lease_until<clock_timestamp())
 RETURNING epoch,started_at,ends_at,snapshot,undo_branch`).Scan(&p.epoch, &p.start, &p.end, &raw, &undo)
	if err != nil {
		return err
	}
	if err = json.Unmarshal(raw, &p.state); err != nil {
		return err
	}
	if undo != nil {
		p.state.detach(*undo)
		if err = p.save(ctx, nil); err != nil {
			return err
		}
	}
	if p.state.Pending == nil {
		p.state.Pending = make(map[int64]pending)
	}
	return nil
}

const active = `singleton AND epoch=$1 AND NOT stopped AND clock_timestamp()<ends_at AND clock_timestamp()<lease_until`

func (p *pass) reserve(ctx context.Context, kind string, hold int64) (int64, error) {
	if err := p.check(ctx); err != nil {
		return 0, err
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var ok bool
	if err = tx.QueryRow(ctx, `SELECT true FROM story_pilot WHERE `+active+` FOR UPDATE`, p.epoch).Scan(&ok); err != nil {
		return 0, errFenced
	}
	var spent int64
	var today int
	var prior, unresolved bool
	err = tx.QueryRow(ctx, `SELECT coalesce(sum(nano),0)::bigint,count(*) filter(where (sent_at at time zone 'UTC')::date=(clock_timestamp() at time zone 'UTC')::date),coalesce(bool_or(operation=$1),false), coalesce(bool_or(unknown),false) FROM story_pilot_calls`, p.operation).Scan(&spent, &today, &prior, &unresolved)
	if err != nil {
		return 0, err
	}
	if prior {
		return 0, errPrior
	}
	if unresolved {
		return 0, errUnknown
	}
	if today >= dailyLimit || hold <= 0 || hold > maxNano-spent {
		return 0, errLimit
	}
	var id int64
	err = tx.QueryRow(ctx, `INSERT INTO story_pilot_calls(operation,kind,nano) SELECT $2,$3,$4 FROM story_pilot WHERE `+active+` RETURNING id`, p.epoch, p.operation, kind, hold).Scan(&id)
	if err != nil {
		return 0, err
	}
	return id, tx.Commit(ctx)
}
func (p *pass) finish(ctx context.Context, id, cost, in, out int64, unknown bool) error {
	tag, err := p.pool.Exec(ctx, `UPDATE story_pilot_calls SET nano=$2,input_tokens=$3,output_tokens=$4,unknown=$5 WHERE id=$1 AND unknown AND nano>=$2`, id, cost, in, out, unknown)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errFenced
	}
	if unknown {
		return errUnknown
	}
	return nil
}

type input struct {
	Article
	Claim    string
	Vector   []float32
	Decision Decision
}

func (p *pass) save(ctx context.Context, item *input) error {
	if err := p.check(ctx); err != nil {
		return err
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if item != nil {
		tag, e := tx.Exec(ctx, `INSERT INTO story_pilot_inputs(article_id,claim_token,ready_at,embedding,decision)
      SELECT article_id,claim_token,ready_at,$3,$4 FROM topic_shadow_inputs WHERE article_id=$1 AND claim_token=$2::uuid`, item.ID, item.Claim, item.Vector, item.Decision)
		if e != nil {
			return e
		}
		if tag.RowsAffected() != 1 {
			return errFenced
		}
	}
	tag, err := tx.Exec(ctx, `UPDATE story_pilot SET snapshot=$2 WHERE `+active, p.epoch, p.state)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errFenced
	}
	return tx.Commit(ctx)
}
func (p *pass) release(reason string, through *time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, _ = p.pool.Exec(ctx, `UPDATE story_pilot SET lease_until=NULL,reason=$2,through_at=COALESCE($3,through_at) WHERE epoch=$1 AND singleton`, p.epoch, reason, through)
}
func (p *pass) load(ctx context.Context, cutoff time.Time) ([]input, error) {
	rows, err := p.pool.Query(ctx, `SELECT article_id,claim_token::text,ready_at,left(title,350),left(summary,1100),
 (SELECT vector FROM story_pilot_calls WHERE operation='vector:'||t.article_id::text||':'||t.claim_token::text) FROM topic_shadow_inputs t
 WHERE ready_at>=$1 AND ready_at<$2 AND NOT EXISTS (SELECT 1 FROM story_pilot_inputs i WHERE i.article_id=t.article_id AND i.claim_token=t.claim_token)
 ORDER BY ready_at,article_id LIMIT 51`, p.start, cutoff)
	if err != nil {
		return nil, err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (input, error) {
		var a input
		e := row.Scan(&a.ID, &a.Claim, &a.At, &a.Title, &a.Summary, &a.Vector)
		return a, e
	})
	if err != nil || len(items) == 0 {
		return items, err
	}
	rows, err = p.pool.Query(ctx, `SELECT DISTINCT ON(article_id) article_id,embedding FROM story_pilot_inputs ORDER BY article_id,ready_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	p.vectors = map[int64][]float32{}
	for rows.Next() {
		var id int64
		var v []float32
		if err = rows.Scan(&id, &v); err != nil {
			return nil, err
		}
		p.vectors[id] = v
	}
	return items, rows.Err()
}
