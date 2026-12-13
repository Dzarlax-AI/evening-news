package storypilot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestArchiveReservationRequiresGuard(t *testing.T) {
	denied := errors.New("executor unavailable")
	a := &archiveRun{pass: &pass{check: func(context.Context) error { return denied }}}
	if _, err := a.reserve(t.Context(), "embeddings", 100); !errors.Is(err, denied) {
		t.Fatal("guard bypassed")
	}
}

func archiveFixture(t *testing.T, run func(context.Context, *pgxpool.Pool, func(string))) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated loopback PostgreSQL")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil || cfg.ConnConfig.Host != "127.0.0.1" && cfg.ConnConfig.Host != "localhost" && cfg.ConnConfig.Host != "::1" {
		t.Fatal("loopback required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	schema := fmt.Sprintf("archive_ledger_%d", time.Now().UnixNano())
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("pool")
	}
	defer pool.Close()
	exec := func(sql string) {
		t.Helper()
		if _, e := pool.Exec(ctx, sql); e != nil {
			t.Fatalf("fixture failed: %T", e)
		}
	}
	exec("CREATE SCHEMA " + schema)
	defer exec("DROP SCHEMA " + schema + " CASCADE")
	raw, err := os.ReadFile("../migration/sql/033.sql")
	if err != nil {
		t.Fatal(err)
	}
	exec(strings.ReplaceAll(string(raw), "__SCHEMA_Q__", schema))
	run(ctx, pool, exec)
}

func TestArchiveLedger(t *testing.T) {
	archiveFixture(t, func(ctx context.Context, pool *pgxpool.Pool, exec func(string)) {
		runner := func(op string) *archiveRun {
			return &archiveRun{pass: &pass{pool: pool, epoch: 1, operation: op, check: func(context.Context) error { return nil }}}
		}
		check := func(a *archiveRun, amount int64, want error) int64 {
			t.Helper()
			id, e := a.reserve(ctx, "responses", amount)
			if !errors.Is(e, want) || (id > 0) != (want == nil) {
				t.Fatalf("unexpected admission: %T, expected %v", e, want)
			}
			return id
		}
		first, second := runner("first"), runner("second")
		check(first, 100, errFenced)
		exec(`INSERT INTO story_archive(started_at,ends_at,total,approximate,epoch,lease_until)
		VALUES(now()-interval '3 months',now()-interval '1 month',5000,4000,1,now()+interval '2 minutes')`)
		// Only the archive cap applies, even after the live pilot's daily allowance.
		exec(`INSERT INTO story_archive_calls(operation,kind,nano,unknown)
		SELECT 'fake:'||i,'responses',1,false FROM generate_series(1,250) i`)
		const room = archiveMaxNano - 250
		check(first, 0, errLimit)
		check(first, room+1, errLimit)
		id := check(first, room, nil)
		check(first, 1, errPrior)
		check(second, 1, errUnknown)
		if !errors.Is(second.finish(ctx, id, 500, 3, 1, false), errFenced) || !errors.Is(first.finish(ctx, id, room+1, 3, 1, false), errFenced) {
			t.Fatal("unrelated or oversized settlement accepted")
		}
		if !errors.Is(first.finish(ctx, id, 100, 0, 0, true), errUnknown) {
			t.Fatal("unknown charge not reported")
		}
		var held int64
		if err := pool.QueryRow(ctx, "SELECT nano FROM story_archive_calls WHERE id=$1 AND unknown", id).Scan(&held); err != nil || held != room {
			t.Fatal("unknown result must retain the full hold")
		}
		exec("UPDATE story_archive SET stopped=true,epoch=2")
		if e := first.finish(ctx, id, 500, 3, 1, false); e != nil {
			t.Fatal("late settlement refused")
		}
		if !errors.Is(first.finish(ctx, id, 500, 3, 1, false), errFenced) {
			t.Fatal("duplicate settlement")
		}
		second.epoch = 2
		check(second, 1, errFenced)
		exec("UPDATE story_archive SET stopped=false,finished=true")
		check(second, 1, errFenced)
		exec("UPDATE story_archive SET finished=false,lease_until=now()-interval '1 minute'")
		check(second, 1, errFenced)
		exec("UPDATE story_archive SET lease_until=now()+interval '2 minutes'")
		check(first, 1, errFenced)
		check(second, room-499, errLimit)

		// Two contenders for the last dollars must never both obtain a hold.
		result := make(chan error, 2)
		for _, op := range []string{"a", "b"} {
			go func() {
				a := runner(op)
				a.epoch = 2
				_, e := a.reserve(ctx, "embeddings", room-500)
				result <- e
			}()
		}
		x, y := <-result, <-result
		if !(x == nil && errors.Is(y, errUnknown) || y == nil && errors.Is(x, errUnknown)) {
			t.Fatal("concurrent archive reservation was not fenced")
		}
		if err := pool.QueryRow(ctx, "SELECT sum(nano)::bigint FROM story_archive_calls").Scan(&held); err != nil || held != archiveMaxNano {
			t.Fatal("archive cap mismatch")
		}
	})
}
