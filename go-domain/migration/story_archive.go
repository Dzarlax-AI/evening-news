package migration

import (
	"context"
	_ "embed"

	"github.com/jackc/pgx/v5"
)

//go:embed sql/033.sql
var storyArchiveSQL string

func storyArchiveMigration() migration {
	return migration{
		ID:          "033_story_archive",
		Description: "Add disabled historical story replay with independent billing",
		Needed: func(ctx context.Context, tx pgx.Tx) (bool, error) {
			var found int
			err := tx.QueryRow(ctx, `SELECT count(*) FROM pg_catalog.pg_class c
				JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
				WHERE n.nspname = current_schema() AND c.relname = ANY($1)`,
				[]string{"story_archive", "story_archive_calls", "story_archive_items"}).Scan(&found)
			if err != nil {
				return false, err
			}
			return found != 3, nil
		},
		Apply: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return map[string]any{"story_archive": true}, schemaSQL(ctx, tx, storyArchiveSQL)
		},
	}
}
