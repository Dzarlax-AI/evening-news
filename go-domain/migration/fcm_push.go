package migration

import (
	"context"
	_ "embed"

	"github.com/jackc/pgx/v5"
)

//go:embed sql/043.sql
var fcmPushSQL string

func fcmPushMigration() migration {
	return migration{
		ID:          "043_fcm_push",
		Description: "Add independently gated FCM delivery to the push queue",
		Needed: func(ctx context.Context, tx pgx.Tx) (bool, error) {
			var missing bool
			err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM information_schema.columns
				WHERE table_schema=current_schema() AND (table_name,column_name) IN (
				('push_cutover','fcm_enabled'),('push_installations','provider'),('push_deliveries','provider'),
				('push_challenges','provider'),('push_readiness_events','fcm_fanout_cursor'),
				('push_readiness_events','fcm_fanout_completed_at'))) <> 6
				OR (SELECT count(*) FROM pg_constraint c
					JOIN pg_class t ON t.oid=c.conrelid JOIN pg_namespace n ON n.oid=t.relnamespace
					WHERE n.nspname=current_schema() AND t.relname IN ('push_installations','push_challenges','push_deliveries')
					AND c.conname=t.relname||'_fcm_environment_check' AND c.contype='c' AND c.convalidated) <> 3`).Scan(&missing)
			return missing, err
		},
		Apply: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return map[string]any{"fcm_push": true}, schemaSQL(ctx, tx, fcmPushSQL)
		},
	}
}
