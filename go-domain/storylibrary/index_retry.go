package storylibrary

import (
	"context"
	"log"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-domain/topicshadow"
)

// A retry is confined to a single read or an upsert of identical points.
// Never wrap a whole step: it may also include a metered provider request.
func (r *run) indexCall(ctx context.Context, stage string, call func(context.Context) error) error {
	return retryIndex(ctx, stage, r.renewIndexLease, waitIndex, call)
}

func (r *run) renewIndexLease(ctx context.Context) error {
	if err := r.guard(ctx); err != nil {
		return err
	}
	tag, err := r.pool.Exec(ctx, `UPDATE story_library_runs SET lease_until=clock_timestamp()+interval '4 minutes' WHERE `+activeRun+` AND processed=$3`, r.id, r.epoch, r.processed)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errFence
	}
	return nil
}

func waitIndex(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func retryIndex(parent context.Context, stage string, renew func(context.Context) error, wait func(context.Context, time.Duration) error, call func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(parent, 100*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	delays := [...]time.Duration{time.Second, 3 * time.Second, 8 * time.Second}
	start := time.Now()
	for n := 0; ; n++ {
		if err := parent.Err(); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return errIndex
		}
		err := call(ctx)
		if err == nil {
			if n > 0 {
				log.Printf("library index stage=%s attempt=%d elapsed_ms=%d outcome=recovered", stage, n+1, time.Since(start).Milliseconds())
			}
			return nil
		}
		if parent.Err() != nil {
			return parent.Err()
		}
		code, after, retry := topicshadow.IndexFailure(err)
		if n < len(delays) {
			after = max(after, delays[n])
		}
		if !retry || n >= len(delays) || after >= time.Until(deadline) {
			log.Printf("library index stage=%s code=%s attempt=%d elapsed_ms=%d outcome=paused", stage, code, n+1, time.Since(start).Milliseconds())
			return errIndex
		}
		log.Printf("library index stage=%s code=%s attempt=%d elapsed_ms=%d delay_ms=%d outcome=retry", stage, code, n+1, time.Since(start).Milliseconds(), after.Milliseconds())
		if err = wait(ctx, after); err != nil {
			if parent.Err() != nil {
				return parent.Err()
			}
			return errIndex
		}
		if err = renew(ctx); err != nil {
			if parent.Err() != nil {
				return parent.Err()
			}
			if ctx.Err() != nil {
				return errIndex
			}
			return err
		}
	}
}
