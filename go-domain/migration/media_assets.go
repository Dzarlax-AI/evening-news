package migration

import (
	"context"
	_ "embed"

	"github.com/jackc/pgx/v5"
)

//go:embed sql/031.sql
var mediaAssetsSQL string

func mediaAssetsMigration() migration {
	return migration{
		ID:          "031_media_assets",
		Description: "Store durable copies of expiring source media",
		Needed: func(ctx context.Context, tx pgx.Tx) (bool, error) {
			var found int
			err := tx.QueryRow(ctx, `SELECT count(*) FROM pg_catalog.pg_class c
				JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
				WHERE n.nspname = current_schema() AND c.relname = ANY($1)`,
				[]string{"media_assets", "media_persist_attempts"}).Scan(&found)
			if err != nil {
				return false, err
			}
			return found != 2, nil
		},
		Apply: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return map[string]any{"media_assets": true}, schemaSQL(ctx, tx, mediaAssetsSQL)
		},
	}
}
