package migration

import (
	"context"
	_ "embed"

	"github.com/jackc/pgx/v5"
)

//go:embed sql/032.sql
var storyPilotSQL string

func storyPilotMigration() migration {
	return migration{
		ID:          "032_story_pilot",
		Description: "Add disabled operator story pilot",
		Needed: func(ctx context.Context, tx pgx.Tx) (bool, error) {
			var found int
			err := tx.QueryRow(ctx, `SELECT count(*) FROM pg_catalog.pg_class c
				JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
				WHERE n.nspname = current_schema() AND c.relname = ANY($1)`,
				[]string{"story_pilot", "story_pilot_calls", "story_pilot_inputs"}).Scan(&found)
			if err != nil {
				return false, err
			}
			return found != 3, nil
		},
		Apply: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return map[string]any{"story_pilot": true}, schemaSQL(ctx, tx, storyPilotSQL)
		},
	}
}
