package migration

import (
	"context"
	_ "embed"

	"github.com/jackc/pgx/v5"
)

//go:embed sql/030.sql
var domainFenceLocksSQL string

// domainFenceLocksMigration repairs installations provisioned before the
// managed grant policy let the domain runtime lock selector fence rows.
func domainFenceLocksMigration() migration {
	return migration{
		ID:          "030_domain_fence_locks",
		Description: "Let the domain runtime lock ingestion runs and sources for selector fences",
		Needed: func(ctx context.Context, tx pgx.Tx) (bool, error) {
			// has_column_privilege raises an error for a missing role or table,
			// and SQL does not guarantee AND evaluation order, so check the
			// prerequisites in a separate query first.
			var applicable bool
			err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'news_domain_runtime')
				AND to_regclass(quote_ident(current_schema()) || '.article_ingestion_runs') IS NOT NULL
				AND to_regclass(quote_ident(current_schema()) || '.sources') IS NOT NULL`).Scan(&applicable)
			if err != nil || !applicable {
				return false, err
			}
			var granted bool
			err = tx.QueryRow(ctx, `SELECT has_column_privilege('news_domain_runtime', quote_ident(current_schema()) || '.article_ingestion_runs', 'id', 'UPDATE')
				AND has_column_privilege('news_domain_runtime', quote_ident(current_schema()) || '.sources', 'id', 'UPDATE')`).Scan(&granted)
			return !granted, err
		},
		Apply: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return map[string]any{"domain_fence_locks": true}, schemaSQL(ctx, tx, domainFenceLocksSQL)
		},
	}
}
