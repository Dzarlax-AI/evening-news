package migration

import (
	"context"
	_ "embed"

	"github.com/jackc/pgx/v5"
)

//go:embed sql/034.sql
var storyLibrarySQL string

func storyLibraryMigration() migration {
	return migration{
		ID:          "034_story_library",
		Description: "Add versioned story library with an operator-controlled replay",
		Needed: func(ctx context.Context, tx pgx.Tx) (bool, error) {
			var found int
			err := tx.QueryRow(ctx, `SELECT count(*) FROM pg_catalog.pg_class c
				JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
				WHERE n.nspname = current_schema() AND c.relname = ANY($1)`,
				[]string{"story_library_runs", "story_library_versions", "story_library_reviews", "story_library_calls", "story_library_items"}).Scan(&found)
			if err != nil {
				return false, err
			}
			return found != 5, nil
		},
		Apply: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return map[string]any{"story_library": true}, schemaSQL(ctx, tx, storyLibrarySQL)
		},
	}
}
