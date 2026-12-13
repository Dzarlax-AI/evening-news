package storypilot

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

const archiveMaxNano = int64(20_000_000_000)

// The replay window contains historical article times, not lease deadlines.
const archiveActive = `singleton AND epoch=$1 AND NOT stopped AND NOT finished AND clock_timestamp()<lease_until`

func (a *archiveRun) reserve(ctx context.Context, kind string, hold int64) (int64, error) {
	if err := a.check(ctx); err != nil {
		return 0, err
	}
	if hold <= 0 || hold > archiveMaxNano {
		return 0, errLimit
	}
	// Serialize admission and re-read committed holds after acquiring the lock.
	tx, err := a.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var ok bool
	err = tx.QueryRow(ctx, `UPDATE story_archive SET lease_until=clock_timestamp()+interval '4 minutes' WHERE `+archiveActive+` RETURNING true`, a.epoch).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, errFenced
	}
	if err != nil {
		return 0, err
	}
	var spent int64
	var prior, unresolved bool
	err = tx.QueryRow(ctx, `SELECT coalesce(sum(nano),0)::bigint,
		coalesce(bool_or(operation=$1),false), coalesce(bool_or(unknown),false)
		FROM story_archive_calls`, a.operation).Scan(&spent, &prior, &unresolved)
	if err != nil {
		return 0, err
	}
	if prior {
		return 0, errPrior
	}
	if unresolved {
		return 0, errUnknown
	}
	if hold > archiveMaxNano-spent {
		return 0, errLimit
	}
	var id int64
	err = tx.QueryRow(ctx, `INSERT INTO story_archive_calls(operation,kind,nano)
		SELECT $2,$3,$4 FROM story_archive WHERE `+archiveActive+` RETURNING id`,
		a.epoch, a.operation, kind, hold).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, errFenced
	}
	if err != nil {
		return 0, err
	}
	return id, tx.Commit(ctx)
}

// A sent request can finish after its lease expires. Settle only its own hold,
// preserving the full reservation if the provider's charge is unknown.
func (a *archiveRun) finish(ctx context.Context, id, cost, in, out int64, unknown bool) error {
	tag, err := a.pool.Exec(ctx, `UPDATE story_archive_calls
		SET nano=CASE WHEN $5 THEN nano ELSE $2 END, input_tokens=$3, output_tokens=$4, unknown=$5
		WHERE id=$1 AND operation=$6 AND unknown AND nano>=$2`,
		id, cost, in, out, unknown, a.operation)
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
