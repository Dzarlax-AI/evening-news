package storylibrary

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"time"
)

const BudgetNano int64 = 20_000_000_000
const checkpoint = 100
const paused = "Первые 100 материалов обработаны. Ожидается проверка."
const activeRun = `id=$1 AND epoch=$2 AND NOT abandoned AND NOT stopped AND NOT finished AND NOT live AND NOT current_run AND reason='' AND lease_until>clock_timestamp() AND model='gpt-6-luna' AND policy='library-v1'`

var (
	errBurst   = errors.New("library provider failures")
	errReview  = errors.New("library response lost")
	errFence   = errors.New("library inactive")
	errBudget  = errors.New("library limit")
	errUnknown = errors.New("library outstanding charge")
	errPrior   = errors.New("library operation already reserved")
	errIndex   = errors.New("library index unavailable")
)

type run struct {
	pool             *pgxpool.Pool
	guard            func(context.Context) error
	id, epoch        int64
	start, end       time.Time
	through          *time.Time
	processed, total int
	approved         bool
	op               string
	*memory
}

func (r *run) claim(ctx context.Context) error {
	if err := r.guard(ctx); err != nil {
		return err
	}
	return r.pool.QueryRow(ctx, `UPDATE story_library_runs SET epoch=epoch+1,lease_until=clock_timestamp()+interval '4 minutes'
 WHERE id=(SELECT id FROM story_library_runs WHERE NOT abandoned AND NOT stopped AND NOT finished AND NOT live AND NOT current_run AND reason='' AND policy='library-v1' AND model='gpt-6-luna' AND (lease_until IS NULL OR lease_until<clock_timestamp()) ORDER BY id LIMIT 1 FOR UPDATE SKIP LOCKED)
 RETURNING id,epoch,started_at,ends_at,through_at,processed,total,checkpoint_ok`).Scan(&r.id, &r.epoch, &r.start, &r.end, &r.through, &r.processed, &r.total, &r.approved)
}
func (r *run) release(err error) {
	msg := ""
	switch {
	case errors.Is(err, errBurst):
		msg = "Три сбоя AI за последние 100 запросов. Нужна сверка."
	case errors.Is(err, errBudget):
		msg = "Достигнут лимит библиотеки."
	case errors.Is(err, errUnknown):
		msg = "Стоимость запроса неизвестна. Нужна сверка."
	case errors.Is(err, errPrior):
		msg = "Запрос уже учтён. Автоповтор исключён."
	case errors.Is(err, errConfig):
		msg = "Проверьте профиль AI библиотеки."
	case errors.Is(err, errIndex):
		msg = "Проверьте индекс библиотеки."
	case err != nil && !errors.Is(err, context.Canceled):
		msg = "Обработка приостановлена. Проверьте журнал библиотеки."
	case r.processed == checkpoint && !r.approved:
		msg = paused
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = r.pool.Exec(ctx, "UPDATE story_library_runs SET lease_until=NULL,reason=$3 WHERE id=$1 AND epoch=$2 AND NOT finished AND NOT stopped AND reason=''", r.id, r.epoch, msg)
}

// Lock the run before reading its committed charges. A hold outlives a lost
// lease and an uncertain request can never be retried automatically.
func (r *run) lock(ctx context.Context, tx pgx.Tx) error {
	tag, err := tx.Exec(ctx, `UPDATE story_library_runs SET lease_until=clock_timestamp()+interval '4 minutes' WHERE `+activeRun+` AND processed=$3 AND (checkpoint_ok OR processed<100)`, r.id, r.epoch, r.processed)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errFence
	}
	return nil
}
func (r *run) reserve(ctx context.Context, kind string, hold int64) (int64, error) {
	if err := r.guard(ctx); err != nil {
		return 0, err
	}
	if hold <= 0 || hold > BudgetNano {
		return 0, errBudget
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if err = r.lock(ctx, tx); err != nil {
		return 0, err
	}
	var prior, unknown bool
	var cost, id int64
	if err = tx.QueryRow(ctx, `SELECT coalesce(sum(nano),0)::bigint,coalesce(bool_or(unknown AND `+unresolved+`),false),coalesce(bool_or(operation=$2 AND NOT rejected),false) FROM story_library_calls WHERE run_id=$1`, r.id, r.op).Scan(&cost, &unknown, &prior); err != nil {
		return 0, err
	}
	if unknown {
		return 0, errUnknown
	}
	if prior {
		return 0, errPrior
	}
	if hold > BudgetNano-cost {
		return 0, errBudget
	}
	if err = tx.QueryRow(ctx, `INSERT INTO story_library_calls(run_id,operation,kind,nano) VALUES($1,$2,$3,$4) RETURNING id`, r.id, r.op, kind, hold).Scan(&id); err != nil {
		return 0, err
	}
	return id, tx.Commit(ctx)
}
func (r *run) finish(ctx context.Context, id, cost, in, out int64, unknown bool) error {
	return r.settle(ctx, id, cost, in, out, unknown, nil)
}
func (r *run) settle(ctx context.Context, id, cost, in, out int64, unknown bool, result []byte) error {
	rejected := !unknown && cost == 0 && in == 0 && out == 0
	tag, err := r.pool.Exec(ctx, `UPDATE story_library_calls SET result=$8,rejected=$9,nano=CASE WHEN $5 THEN nano ELSE $2 END,input_tokens=$3,output_tokens=$4,unknown=$5 WHERE id=$1 AND run_id=$6 AND operation=$7 AND unknown AND failure_code IS NULL AND nano>=$2`, id, cost, in, out, unknown, r.id, r.op, result, rejected)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errFence
	}
	if unknown {
		return errUnknown
	}
	return nil
}
