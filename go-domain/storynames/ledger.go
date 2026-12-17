package storynames

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	dailyNano  int64 = 1_000_000_000 // one US dollar in billionths
	dailyCalls       = 2500          // lets a full-history backfill finish within a day; spend stays under dailyNano
)

var (
	errLimit  = errors.New("story name daily limit")
	errLedger = errors.New("story name ledger update lost")
)

// admit decides whether another call with the given hold fits today's limits.
// Unresolved holds are already part of spent, so uncertain charges are never released.
func admit(spent int64, calls int, hold int64) error {
	if hold <= 0 || calls >= dailyCalls || hold > dailyNano-spent {
		return errLimit
	}
	return nil
}

const dayStart = `(date_trunc('day', now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC')`

type ledger struct {
	pool *pgxpool.Pool
	op   string
}

func (l *ledger) reserve(ctx context.Context, kind string, hold int64) (int64, error) {
	tx, err := l.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	// Serialize reservations so concurrent processes cannot overshoot the day.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('story_name_calls'))`); err != nil {
		return 0, err
	}
	var spent int64
	var calls int
	if err = tx.QueryRow(ctx, `SELECT coalesce(sum(nano),0)::bigint, count(*)::int FROM story_name_calls WHERE sent_at >= `+dayStart).Scan(&spent, &calls); err != nil {
		return 0, err
	}
	if err = admit(spent, calls, hold); err != nil {
		return 0, err
	}
	var id int64
	if err = tx.QueryRow(ctx, `INSERT INTO story_name_calls(operation,kind,nano) VALUES($1,$2,$3) RETURNING id`, l.op, kind, hold).Scan(&id); err != nil {
		return 0, err
	}
	return id, tx.Commit(ctx)
}

// finish settles a reservation. An unknown outcome keeps the full hold.
func (l *ledger) finish(ctx context.Context, id, cost, in, out int64, unknown bool) error {
	tag, err := l.pool.Exec(ctx, `UPDATE story_name_calls SET nano=CASE WHEN $5 THEN nano ELSE $2 END,input_tokens=$3,output_tokens=$4,unknown=$5
 WHERE id=$1 AND unknown AND nano>=$2`, id, cost, in, out, unknown)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errLedger
	}
	return nil
}
