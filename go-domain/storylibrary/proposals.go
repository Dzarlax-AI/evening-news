package storylibrary

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Read source and destination freshness in one statement, including after a
// library switch. Historical proposals are not attached to the next run.
func Proposals(ctx context.Context, db *pgxpool.Pool) (json.RawMessage, error) {
	var b []byte
	err := db.QueryRow(ctx, `WITH selected AS (
 SELECT id FROM story_library_runs WHERE NOT abandoned ORDER BY current_run DESC,id DESC LIMIT 1
 ), batch AS (
 SELECT run_id,max(batch_id) AS id FROM story_library_proposals WHERE run_id=(SELECT id FROM selected) GROUP BY run_id
 )
 SELECT coalesce(jsonb_agg(p.payload || jsonb_build_object('id',p.story_id,'revision',p.revision,'target',coalesce(p.target_id,0),'stale',
 p.revision IS DISTINCT FROM (SELECT max(revision) FROM story_library_versions WHERE run_id=p.run_id AND story_id=p.story_id)
 OR p.target_revision IS DISTINCT FROM (SELECT max(revision) FROM story_library_versions WHERE run_id=p.run_id AND story_id=p.target_id))
 ORDER BY p.story_id),'[]'::jsonb)
 FROM story_library_proposals p JOIN batch b ON p.run_id=b.run_id AND p.batch_id=b.id`).Scan(&b)
	return b, err
}
