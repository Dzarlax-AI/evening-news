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

//go:embed sql/035.sql
var libraryRecoverySQL string

func libraryRecoveryMigration() migration {
	return migration{
		ID:          "035_library_recovery",
		Description: "Track terminal library attempts without releasing uncertain charges",
		Needed: func(ctx context.Context, tx pgx.Tx) (bool, error) {
			var missing bool
			err := tx.QueryRow(ctx, `SELECT NOT EXISTS (SELECT FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='story_library_calls' AND column_name='failure_code')`).Scan(&missing)
			return missing, err
		},
		Apply: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return map[string]any{"library_recovery": true}, schemaSQL(ctx, tx, libraryRecoverySQL)
		},
	}
}

//go:embed sql/036.sql
var libraryProposalsSQL string

func libraryProposalsMigration() migration {
	return migration{
		ID:          "036_library_proposals",
		Description: "Store read-only review proposals for exact story revisions",
		Needed: func(ctx context.Context, tx pgx.Tx) (bool, error) {
			var missing bool
			err := tx.QueryRow(ctx, `SELECT NOT EXISTS (SELECT FROM information_schema.tables WHERE table_schema=current_schema() AND table_name='story_library_proposals')`).Scan(&missing)
			return missing, err
		},
		Apply: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return map[string]any{"library_proposals": true}, schemaSQL(ctx, tx, libraryProposalsSQL)
		},
	}
}

//go:embed sql/037.sql
var storyEditionsSQL string

func storyEditionsMigration() migration {
	return migration{
		ID:          "037_story_editions",
		Description: "Create versioned story assignments and reader ratings",
		Needed: func(ctx context.Context, tx pgx.Tx) (bool, error) {
			var missing bool
			err := tx.QueryRow(ctx, `SELECT NOT EXISTS (SELECT FROM information_schema.tables WHERE table_schema=current_schema() AND table_name='story_editions')`).Scan(&missing)
			return missing, err
		},
		Apply: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return map[string]any{"story_editions": true}, schemaSQL(ctx, tx, storyEditionsSQL)
		},
	}
}

//go:embed sql/038.sql
var storyNamesSQL string

func storyNamesMigration() migration {
	return migration{
		ID:          "038_story_names",
		Description: "Store neutral story names and their spend ledger",
		Needed: func(ctx context.Context, tx pgx.Tx) (bool, error) {
			var found int
			err := tx.QueryRow(ctx, `SELECT count(*) FROM pg_catalog.pg_class c
				JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
				WHERE n.nspname = current_schema() AND c.relname = ANY($1)`,
				[]string{"story_names", "story_name_calls"}).Scan(&found)
			if err != nil {
				return false, err
			}
			return found != 2, nil
		},
		Apply: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return map[string]any{"story_names": true}, schemaSQL(ctx, tx, storyNamesSQL)
		},
	}
}

//go:embed sql/039.sql
var storyKeysSQL string

func storyKeysMigration() migration {
	return migration{
		ID:          "039_story_keys",
		Description: "Add permanent story keys and aliases; key story names by story key",
		Needed: func(ctx context.Context, tx pgx.Tx) (bool, error) {
			var missing bool
			err := tx.QueryRow(ctx, `SELECT NOT EXISTS (SELECT FROM information_schema.tables WHERE table_schema=current_schema() AND table_name='story_keys')
				OR NOT EXISTS (SELECT FROM information_schema.tables WHERE table_schema=current_schema() AND table_name='story_key_aliases')
				OR EXISTS (SELECT FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='story_names' AND column_name='revision')`).Scan(&missing)
			return missing, err
		},
		Apply: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return map[string]any{"story_keys": true}, schemaSQL(ctx, tx, storyKeysSQL)
		},
	}
}

//go:embed sql/040.sql
var storyPushSQL string

func storyPushMigration() migration {
	return migration{
		ID:          "040_story_push",
		Description: "Add story follows and story pushes to the APNs queue",
		Needed: func(ctx context.Context, tx pgx.Tx) (bool, error) {
			var missing bool
			err := tx.QueryRow(ctx, `SELECT NOT EXISTS (SELECT FROM information_schema.tables WHERE table_schema=current_schema() AND table_name='push_story_follows')
				OR NOT EXISTS (SELECT FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='push_installations' AND column_name='digest')
				OR NOT EXISTS (SELECT FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='push_deliveries' AND column_name='story_count')
				OR NOT EXISTS (SELECT FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='push_cutover' AND column_name='story_enabled')`).Scan(&missing)
			return missing, err
		},
		Apply: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return map[string]any{"story_push": true}, schemaSQL(ctx, tx, storyPushSQL)
		},
	}
}

//go:embed sql/042.sql
var androidStoryRatingsSQL string

func androidStoryRatingsMigration() migration {
	return migration{
		ID:          "042_android_story_ratings",
		Description: "Allow Android story ratings",
		Needed: func(ctx context.Context, tx pgx.Tx) (bool, error) {
			var missing bool
			err := tx.QueryRow(ctx, `SELECT NOT EXISTS (SELECT FROM pg_catalog.pg_constraint
				WHERE conrelid = to_regclass(format('%I.story_ratings', current_schema()))
				AND conname = 'story_ratings_platform_check' AND contype = 'c'
				AND pg_get_constraintdef(oid) LIKE '%''android''%')`).Scan(&missing)
			return missing, err
		},
		Apply: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return map[string]any{"android_story_ratings": true}, schemaSQL(ctx, tx, androidStoryRatingsSQL)
		},
	}
}
