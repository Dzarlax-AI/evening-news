package storypilot

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Run polls only the operator-owned switch while disabled. Each generation
// must pass both the process guard and the DB fence before incurring cost.
func Run(ctx context.Context, pool *pgxpool.Pool, guard func(context.Context) error, key func(context.Context) (string, error)) {
	archiveDone := make(chan struct{})
	go func() {
		defer close(archiveDone)
		runArchive(ctx, pool, guard, key)
	}()
	defer func() { <-archiveDone }()
	tick := time.NewTicker(15 * time.Minute)
	defer tick.Stop()
	for {
		p := &pass{pool: pool, check: guard}
		if err := p.cycle(ctx, key); err != nil && ctx.Err() == nil && !errors.Is(err, pgx.ErrNoRows) {
			log.Print("story pilot pass deferred")
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
func (p *pass) cycle(parent context.Context, key func(context.Context) (string, error)) (err error) {
	ctx, cancel := context.WithTimeout(parent, 12*time.Minute)
	defer cancel()
	if err = p.check(ctx); err != nil {
		return err
	}
	if err = p.acquire(ctx); err != nil {
		return err
	}
	bounded, stop := context.WithDeadline(ctx, p.end)
	defer stop()
	var through *time.Time
	defer func() {
		reason := ""
		switch {
		case errors.Is(err, errUnknown):
			reason = "Неизвестна стоимость вызова AI. Требуется проверка."
		case errors.Is(err, errConfig):
			reason = "Профиль AI недоступен или изменился"
		case errors.Is(err, errLimit):
			reason = "Достигнут лимит расходов или запросов"
		case err != nil:
			reason = "Обработка приостановлена до следующей проверки"
		}
		p.release(reason, through)
	}()
	api := &Provider{Key: key, Reserve: p.reserve, Finish: p.finish}
	var uncertain bool
	if err = p.pool.QueryRow(bounded, "SELECT EXISTS(SELECT 1 FROM story_pilot_calls WHERE unknown)").Scan(&uncertain); err != nil {
		return err
	}
	if uncertain {
		return errUnknown
	}
	var cutoff time.Time
	if err = p.pool.QueryRow(bounded, "SELECT clock_timestamp()").Scan(&cutoff); err != nil {
		return err
	}
	items, err := p.load(bounded, cutoff)
	if err != nil {
		return err
	}
	for i, a := range items {
		if i == 50 {
			return nil
		}
		if err = p.ingest(bounded, api, a); err != nil {
			return err
		}
		if err = p.publish(bounded, api.Ask, time.Now().UTC()); err != nil {
			return err
		}
		through = &a.At
	}
	if err = p.publish(bounded, api.Ask, time.Now().UTC()); err != nil {
		return err
	}
	through = &cutoff
	return nil
}
