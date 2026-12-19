package migration

import (
	"context"
	_ "embed"

	"github.com/jackc/pgx/v5"
)

//go:embed sql/041.sql
var serbianRetryPaceSQL string

func serbianRetryPaceMigration() migration {
	return migration{
		ID:          "041_serbian_retry_pace",
		Description: "Retry a failed Serbian digest sooner and respect its generation backoff",
		Needed: func(ctx context.Context, tx pgx.Tx) (bool, error) {
			var missing bool
			err := tx.QueryRow(ctx, `SELECT NOT EXISTS (SELECT FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace
				WHERE n.nspname=current_schema() AND p.proname='enqueue_serbian_digest_retry' AND p.prosrc LIKE '%i.next_attempt_at<=now()%')`).Scan(&missing)
			return missing, err
		},
		Apply: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return map[string]any{"serbian_retry_pace": true}, schemaSQL(ctx, tx, serbianRetryPaceSQL)
		},
	}
}
