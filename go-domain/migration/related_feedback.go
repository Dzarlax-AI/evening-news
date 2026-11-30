package migration

import (
	"context"
	_ "embed"

	"github.com/jackc/pgx/v5"
)

//go:embed sql/029.sql
var relatedFeedbackSQL string

func relatedFeedbackMigration() migration {
	return migration{
		ID:          "029_related_news_feedback",
		Description: "Persist directional guest feedback for unrelated recommended articles",
		Needed: func(ctx context.Context, tx pgx.Tx) (bool, error) {
			var found int
			err := tx.QueryRow(ctx, `SELECT count(*) FROM pg_catalog.pg_class c
				JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
				WHERE n.nspname = current_schema() AND c.relname = ANY($1)`,
				[]string{"related_news_feedback", "idx_related_news_feedback_created", "idx_related_news_feedback_related_article"}).Scan(&found)
			if err != nil {
				return false, err
			}
			return found != 3, nil
		},
		Apply: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return map[string]any{"related_news_feedback": true}, schemaSQL(ctx, tx, relatedFeedbackSQL)
		},
	}
}
