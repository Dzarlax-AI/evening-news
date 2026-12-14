package storylibrary

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"
)

// A recommendation is a snapshot, never a ReviewRequest. Source identity
// and dependencies are resolved locally rather than accepted from the model.
type Recommendation struct {
	Action   string  `json:"action"`
	Reason   string  `json:"reason"`
	Move     []int64 `json:"move"`
	Shared   []int64 `json:"shared"`
	Evidence []int64 `json:"evidence"`
	Target   int64   `json:"target"`
}
type Preview struct {
	Recommendation
	Dependent []int64 `json:"dependent"`
	Keys      []int64 `json:"keys"`
}

func PreviewChange(c Card, candidates map[int64]Card, r Recommendation) (Preview, error) {
	p := Preview{Recommendation: r}
	if !slices.Contains([]string{"keep", "manual", "split", "merge", "move"}, r.Action) || strings.TrimSpace(r.Reason) == "" || utf8.RuneCountInString(r.Reason) > 600 || len(r.Evidence) == 0 {
		return Preview{}, ErrConflict
	}
	moving := r.Action == "move" || r.Action == "split"
	target := r.Action == "move" || r.Action == "merge"
	dest, ok := candidates[r.Target]
	if target && (!ok || dest.ID != r.Target || dest.ID == c.ID || dest.ID <= 0 || dest.MergedInto != 0 || dest.ReceiptChanged) || !target && r.Target != 0 {
		return Preview{}, ErrConflict
	}
	if moving != (len(r.Move) > 0) || len(r.Shared) > 0 && !moving {
		return Preview{}, ErrConflict
	}
	valid := active(c)
	for _, ids := range [][]int64{r.Evidence, r.Move, r.Shared} {
		seen := map[int64]bool{}
		for _, id := range ids {
			if !valid[id] || seen[id] {
				return Preview{}, ErrConflict
			}
			seen[id] = true
		}
	}
	affected := map[int64]bool{}
	for _, id := range r.Move {
		if !slices.Contains(r.Evidence, id) || slices.Contains(r.Shared, id) {
			return Preview{}, ErrConflict
		}
		affected[id] = true
	}
	for _, id := range r.Shared {
		if !slices.Contains(r.Evidence, id) {
			return Preview{}, ErrConflict
		}
	}
	if moving || target {
		if c.ReceiptChanged || c.MergedInto != 0 || len(c.Inherited) > 0 {
			return Preview{}, ErrConflict
		}
		parents := map[int64]int64{}
		for _, l := range c.Links {
			parents[l.ArticleID] = l.Parent
		}
		for _, a := range c.Events {
			seen := map[int64]bool{}
			for id := a.ID; id != 0; id = parents[id] {
				if seen[id] {
					return Preview{}, ErrConflict
				}
				seen[id] = true
				if slices.Contains(r.Move, id) && !affected[a.ID] {
					affected[a.ID] = true
					p.Dependent = append(p.Dependent, a.ID)
				}
			}
			if r.Action == "merge" {
				affected[a.ID] = true
			}
		}
		if moving && len(affected) >= len(c.Events) {
			return Preview{}, ErrConflict
		}
		for _, l := range c.Links {
			if affected[l.ArticleID] && (l.Confirmed || !valid[l.ArticleID]) || slices.Contains(r.Shared, l.ArticleID) && affected[l.ArticleID] {
				return Preview{}, ErrConflict
			}
		}
		for _, a := range c.Events {
			if a.SupersededBy != 0 && affected[a.SupersededBy] {
				return Preview{}, ErrConflict
			}
		}
	}
	if n := len(c.Versions); n > 0 {
		for _, id := range c.Versions[n-1].Keys {
			if affected[id] || slices.Contains(r.Shared, id) {
				p.Keys = append(p.Keys, id)
			}
		}
	}
	return p, nil
}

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
