package migration

import (
	"context"
	_ "embed"

	"github.com/jackc/pgx/v5"
)

//go:embed sql/044.sql
var feedEffectiveTimeSQL string

func feedEffectiveTimeMigration() migration {
	return migration{
		ID:          "044_feed_effective_time",
		Description: "Index the feed order that ignores invented and future publication dates",
		Needed: func(ctx context.Context, tx pgx.Tx) (bool, error) {
			var exists bool
			err := tx.QueryRow(ctx, `SELECT to_regclass(format('%I.idx_articles_feed_effective_time', current_schema())) IS NOT NULL`).Scan(&exists)
			return !exists, err
		},
		Apply: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return map[string]any{"index_created": "idx_articles_feed_effective_time"}, schemaSQL(ctx, tx, feedEffectiveTimeSQL)
		},
	}
}
