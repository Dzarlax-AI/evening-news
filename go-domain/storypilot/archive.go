package storypilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The archive has a separate clock, ledger, immutable inputs and operator gate.
// Only the editorial logic and the authorised provider are shared with live runs.
type archiveRun struct {
	*pass
	total, processed int
	through          *time.Time
	approved         bool
}

const archiveCheckpoint = 100
const checkpointReason = "Первые 100 материалов обработаны. Ожидается проверка."

func runArchive(ctx context.Context, pool *pgxpool.Pool, guard func(context.Context) error, key func(context.Context) (string, error)) {
	for ctx.Err() == nil {
		a := &archiveRun{pass: &pass{pool: pool, check: guard}}
		if a.claim(ctx) == nil {
			api := &Provider{Key: key, Reserve: a.reserve, Finish: a.finish}
			err := a.replay(ctx, api)
			a.releaseArchive(err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Second):
		}
	}
}

func (a *archiveRun) claim(ctx context.Context) error {
	if err := a.check(ctx); err != nil {
		return err
	}
	var raw []byte
	err := a.pool.QueryRow(ctx, `UPDATE story_archive SET epoch=epoch+1,lease_until=clock_timestamp()+interval '4 minutes'
 WHERE singleton AND NOT stopped AND NOT finished AND reason='' AND (lease_until IS NULL OR lease_until<clock_timestamp())
 RETURNING epoch,started_at,ends_at,through_at,processed,total,checkpoint_ok,snapshot`).Scan(&a.epoch, &a.start, &a.end, &a.through, &a.processed, &a.total, &a.approved, &raw)
	if err != nil {
		return err
	}
	if err = json.Unmarshal(raw, &a.state); err != nil {
		a.releaseArchive(err)
		return err
	}
	if a.state.Pending == nil {
		a.state.Pending = make(map[int64]pending)
	}
	return nil
}

func (a *archiveRun) releaseArchive(err error) {
	reason := ""
	switch {
	case errors.Is(err, errUnknown):
		reason = "Неизвестна стоимость вызова AI. Проверьте журнал."
	case errors.Is(err, errLimit):
		reason = "Достигнут лимит расходов архива."
	case errors.Is(err, errConfig):
		reason = "Проверьте профиль AI."
	case errors.Is(err, errPrior):
		reason = "Вызов уже был учтён. Нужна проверка перед продолжением."
	case err != nil && !errors.Is(err, context.Canceled):
		reason = "Обработка остановлена. Проверьте архив."
	case a.processed == archiveCheckpoint && !a.approved && a.total > archiveCheckpoint:
		reason = checkpointReason
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = a.pool.Exec(ctx, `UPDATE story_archive SET lease_until=NULL,reason=$2 WHERE singleton AND epoch=$1 AND NOT finished AND NOT stopped`, a.epoch, reason)
}

func (a *archiveRun) saveArchive(ctx context.Context) error {
	if err := a.check(ctx); err != nil {
		return err
	}
	tag, err := a.pool.Exec(ctx, `UPDATE story_archive SET processed=$2,through_at=$3,snapshot=$4,lease_until=clock_timestamp()+interval '4 minutes'
 WHERE `+archiveActive+` AND (checkpoint_ok OR $2<=100)`, a.epoch, a.processed, a.through, a.state)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errFenced
	}
	return nil
}

// Fire the same 24-hour editorial timer in historical time, even across gaps
// with no news. An input at the deadline belongs to the next observation.
func (a *archiveRun) advance(ctx context.Context, ask Ask, until time.Time) error {
	for {
		var due time.Time
		for _, t := range a.state.Topics {
			if !a.state.due(t, until) {
				continue
			}
			when := a.state.Pending[t.ID].Since.Add(24 * time.Hour)
			if a.through != nil && a.state.due(t, *a.through) {
				when = *a.through
			}
			if when.After(until) {
				when = until
			}
			if due.IsZero() || when.Before(due) {
				due = when
			}
		}
		if due.IsZero() {
			return nil
		}
		if err := a.publishWith(ctx, ask, due, a.saveArchive); err != nil {
			return err
		}
	}
}

func (a *archiveRun) replay(ctx context.Context, api *Provider) error {
	var unknown bool
	if err := a.pool.QueryRow(ctx, "SELECT EXISTS(SELECT FROM story_archive_calls WHERE unknown)").Scan(&unknown); err != nil {
		return err
	}
	if unknown {
		return errUnknown
	}
	a.vectors = make(map[int64][]float32)
	rows, err := a.pool.Query(ctx, `SELECT article_id,embedding FROM story_archive_items WHERE seq<=$1`, a.processed)
	if err != nil {
		return err
	}
	var id int64
	var vector []float32
	_, err = pgx.ForEachRow(rows, []any{&id, &vector}, func() error { a.vectors[id] = vector; return nil })
	if err != nil {
		return err
	}
	for a.processed < a.total {
		if a.processed >= archiveCheckpoint && !a.approved {
			return nil
		}
		var item input
		var saved []byte
		seq := a.processed + 1
		err = a.pool.QueryRow(ctx, `SELECT article_id,ready_at,title,summary,embedding,decision FROM story_archive_items WHERE seq=$1`, seq).Scan(&item.ID, &item.At, &item.Title, &item.Summary, &item.Vector, &saved)
		if err != nil {
			return err
		}
		if item.At.Before(a.start) || !item.At.Before(a.end) || (a.through != nil && item.At.Before(*a.through)) {
			return errFenced
		}
		if err = a.advance(ctx, api.Ask, item.At); err != nil {
			return err
		}
		if err = a.processItem(ctx, api, seq, &item, saved); err != nil {
			return err
		}
		a.state.apply(item)
		a.vectors[item.ID] = item.Vector
		a.processed = seq
		a.through = &item.At
		if err = a.publishWith(ctx, api.Ask, item.At, a.saveArchive); err != nil {
			return err
		}
		// Decisions and embeddings are durable per item. Amortise JSON snapshot
		// writes across ten items; after a crash replay the tail without billing.
		if seq%10 == 0 || seq == a.total {
			if err = a.saveArchive(ctx); err != nil {
				return err
			}
		}
	}
	if err = a.advance(ctx, api.Ask, a.end); err != nil {
		return err
	}
	if err = a.check(ctx); err != nil {
		return err
	}
	tag, err := a.pool.Exec(ctx, `UPDATE story_archive SET finished=true,lease_until=NULL,through_at=ends_at WHERE `+archiveActive+` AND processed=total`, a.epoch)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errFenced
	}
	return nil
}

func (a *archiveRun) processItem(ctx context.Context, api *Provider, seq int, item *input, saved []byte) error {
	item.Title = redact(item.Title)
	if len(saved) > 0 {
		return json.Unmarshal(saved, &item.Decision)
	}
	if err := a.check(ctx); err != nil {
		return err
	}
	tag, err := a.pool.Exec(ctx, `UPDATE story_archive SET lease_until=clock_timestamp()+interval '4 minutes' WHERE `+archiveActive+` AND (checkpoint_ok OR $2::integer<=100)`, a.epoch, seq)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errFenced
	}
	item.Summary = redact(item.Summary)
	if len(item.Vector) == 0 {
		a.operation = fmt.Sprintf("vector:%d", item.ID)
		vectors, e := api.Embed(ctx, []string{item.Title + "\n" + item.Summary})
		if e != nil {
			return e
		}
		item.Vector = vectors[0]
		tag, err = a.pool.Exec(ctx, `UPDATE story_archive_items SET embedding=$3 WHERE seq=$2 AND embedding IS NULL AND EXISTS(SELECT FROM story_archive WHERE `+archiveActive+")", a.epoch, seq, item.Vector)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errFenced
		}
	}
	near, groups := a.nearest(*item)
	a.operation = fmt.Sprintf("classify:%d", item.ID)
	item.Decision, err = classify(ctx, api.Ask, item.Article, near, groups)
	if errors.Is(err, errWire) || errors.Is(err, errInput) {
		item.Decision = Decision{Review: true, Kind: "context", Reason: "Ответ не прошёл проверку формата."}
	} else if err != nil {
		return err
	}
	tag, err = a.pool.Exec(ctx, `UPDATE story_archive_items SET decision=$3 WHERE seq=$2 AND decision IS NULL AND EXISTS(SELECT FROM story_archive WHERE `+archiveActive+")", a.epoch, seq, item.Decision)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errFenced
	}
	return nil
}
