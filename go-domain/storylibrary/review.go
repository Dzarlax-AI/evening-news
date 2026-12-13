package storylibrary

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-domain/storypilot"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrConflict = errors.New("library revision or link conflict")

type ReviewRequest struct {
	RunID     int64  `json:"run_id"`
	ArticleID int64  `json:"article_id"`
	Revision  int64  `json:"revision"`
	Action    string `json:"action"`
}

func (req ReviewRequest) Valid() bool {
	return req.RunID > 0 && req.ArticleID > 0 && req.Revision > 0 && (req.Action == "confirm" || req.Action == "detach")
}

// A dependent branch or correction requires an editorial replay. Only independent
// leaf attachments can be moved by the one-article operation.
func permissions(c Card, l Link) (detach, confirm bool) {
	if c.MergedInto != 0 || c.ReceiptChanged || len(c.Inherited) != 0 {
		return false, false
	}
	var present, parent, dependent bool
	for _, a := range c.Events {
		if a.ID == l.ArticleID && a.SupersededBy == 0 {
			present = true
		}
		if a.ID == l.Parent {
			parent = true
		}
		if a.SupersededBy == l.ArticleID {
			dependent = true
		}
	}
	if !present {
		return false, false
	}
	if l.Parent == 0 {
		return l.Related > 0, false
	}
	if !parent || l.Parent == l.ArticleID || c.ID == l.ArticleID {
		return false, false
	}
	for _, other := range c.Links {
		if other.Parent == l.ArticleID {
			dependent = true
		}
	}
	return !dependent, !l.Confirmed
}

func applyReview(c *Card, req ReviewRequest) (*Card, error) {
	if !req.Valid() || req.Revision != c.Revision {
		return nil, ErrConflict
	}
	idx := slices.IndexFunc(c.Links, func(l Link) bool { return l.ArticleID == req.ArticleID })
	if idx < 0 {
		return nil, ErrConflict
	}
	link := c.Links[idx]
	detach, confirm := permissions(*c, link)
	if req.Action == "confirm" && !confirm || req.Action == "detach" && !detach {
		return nil, ErrConflict
	}
	c.Revision++
	if req.Action == "confirm" {
		c.Links[idx].Confirmed = true
		return nil, nil
	}
	if link.Parent == 0 {
		c.Links[idx].Related = 0
		c.Links[idx].Reason = ""
		if len(c.Events) == 1 {
			c.Reason = ""
		}
		return nil, nil
	}
	event := slices.IndexFunc(c.Events, func(a storypilot.Article) bool { return a.ID == link.ArticleID })
	a := c.Events[event]
	c.Events = slices.Delete(c.Events, event, event+1)
	c.Links = slices.Delete(c.Links, idx, idx+1)
	c.Aliases = LibraryAliases(*c)
	c.Revived = slices.ContainsFunc(c.Links, func(l Link) bool { return l.Revived })
	c.Pending = storypilot.LibraryPending{}
	// Any later text could depend on the detached event, even when the event
	// wasn't selected as a key. Previous snapshots remain intact for as-of reads.
	for i, v := range c.Versions {
		if !v.At.Before(a.At) || slices.Contains(v.Members, a.ID) || slices.Contains(v.Keys, a.ID) ||
			slices.ContainsFunc(v.Issues, func(issue storypilot.Issue) bool { return issue.Source == a.ID }) {
			c.Versions = c.Versions[:i]
			break
		}
	}
	if n := len(c.Versions); n > 0 {
		for _, e := range c.Events {
			if e.SupersededBy != 0 && !slices.Contains(c.Versions[n-1].Members, e.SupersededBy) {
				c.Versions = nil
				break
			}
		}
	}
	c.State, c.Title, c.Reason = "candidate", c.Events[0].Title, ""
	if n := len(c.Versions); n > 0 {
		c.State, c.Title = "active", c.Versions[n-1].Title
	}
	split := &Card{Topic: storypilot.Topic{ID: a.ID, Title: a.Title, State: "candidate", Events: []storypilot.Article{a}},
		Revision: 1, Links: []Link{{ArticleID: a.ID, Anchors: link.Anchors, EventDate: link.EventDate}}}
	split.Aliases = LibraryAliases(*split)
	return split, nil
}

// Review serializes with both promotion and other reviews on the run row.
// The audit entry, changed card and any split card commit together.
func Review(ctx context.Context, pool *pgxpool.Pool, id int64, req ReviewRequest) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var run int64
	var finished bool
	err = tx.QueryRow(ctx, `SELECT id,finished AND current_run AND NOT stopped AND NOT live FROM story_library_runs WHERE NOT abandoned
		ORDER BY current_run DESC,id DESC LIMIT 1 FOR UPDATE`).Scan(&run, &finished)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrMissing
	}
	if err != nil {
		return err
	}
	if run != req.RunID || !finished {
		return ErrConflict
	}
	if err := writeReview(ctx, tx, id, req, nil); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func writeReview(ctx context.Context, tx pgx.Tx, id int64, req ReviewRequest, previous *audit) error {
	run := req.RunID
	var data []byte
	var revision int64
	var at time.Time
	var effective *time.Time
	if previous != nil {
		effective = &previous.At
	}
	err := tx.QueryRow(ctx, `SELECT revision,data,greatest(available_at,coalesce($3::timestamptz,clock_timestamp())) FROM story_library_versions
	WHERE run_id=$1 AND story_id=$2 ORDER BY revision DESC LIMIT 1`, run, id, effective).Scan(&revision, &data, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrMissing
	}
	if err != nil {
		return err
	}
	var c Card
	if err := json.Unmarshal(data, &c); err != nil {
		return err
	}
	if c.ID != id || c.Revision != revision {
		return ErrConflict
	}
	if previous != nil {
		req.Revision = c.Revision
		if !previous.matches(c) {
			return ErrConflict
		}
	}
	split, err := applyReview(&c, req)
	if err != nil {
		return err
	}
	for _, next := range []*Card{&c, split} {
		if next == nil {
			continue
		}
		tag, err := tx.Exec(ctx, `INSERT INTO story_library_versions(run_id,story_id,revision,available_at,recorded_at,data)
			VALUES ($1,$2,$3,$4,clock_timestamp(),$5) ON CONFLICT DO NOTHING`, run, next.ID, next.Revision, at, next)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrConflict
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO story_library_reviews(run_id,story_id,article_id,revision,action)
		VALUES ($1,$2,$3,$4,$5)`, run, id, req.ArticleID, c.Revision, req.Action); err != nil {
		return err
	}
	return nil
}

// A review refers to a specific edge, not just to an article or to the name
// of its story. Reconstruct that edge from the pre-review revision.
type reviewEdge struct {
	ArticleID, Parent, Related int64
	Action                     string
}

type audit struct {
	reviewEdge
	At time.Time
}

func (a audit) matches(c Card) bool {
	for _, l := range c.Links {
		if l.ArticleID == a.ArticleID {
			return a.Parent == l.Parent && a.Related == l.Related
		}
	}
	return false
}

func reviewHistory(ctx context.Context, tx pgx.Tx, run int64) (map[int64][]audit, error) {
	rows, err := tx.Query(ctx, `SELECT r.story_id,r.article_id,r.action,prior.data,accepted.available_at
		FROM story_library_reviews r
		LEFT JOIN story_library_versions prior ON (prior.run_id,prior.story_id,prior.revision)=(r.run_id,r.story_id,r.revision-1)
		LEFT JOIN story_library_versions accepted ON (accepted.run_id,accepted.story_id,accepted.revision)=(r.run_id,r.story_id,r.revision)
		WHERE r.run_id=$1 ORDER BY r.story_id,r.revision`, run)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	history := map[int64][]audit{}
	for rows.Next() {
		var id int64
		var a audit
		var data []byte
		var at *time.Time
		if err := rows.Scan(&id, &a.ArticleID, &a.Action, &data, &at); err != nil {
			return nil, err
		}
		var c Card
		if at == nil || json.Unmarshal(data, &c) != nil || c.ID != id {
			return nil, ErrConflict
		}
		idx := slices.IndexFunc(c.Links, func(l Link) bool { return l.ArticleID == a.ArticleID })
		if idx < 0 {
			return nil, ErrConflict
		}
		a.Parent, a.Related, a.At = c.Links[idx].Parent, c.Links[idx].Related, *at
		history[id] = append(history[id], a)
	}
	return history, rows.Err()
}

// Reconcile carries accepted decisions into a replacement reconstruction.
// Promotion remains a separate operator action. Both runs are locked until all
// compatible actions have committed, including any detached candidate stories.
func Reconcile(ctx context.Context, pool *pgxpool.Pool, runID int64) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var current int64
	err = tx.QueryRow(ctx, `SELECT id FROM story_library_runs WHERE current_run AND NOT abandoned FOR UPDATE`).Scan(&current)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if runID <= current {
		return ErrConflict
	}
	var eligible bool
	err = tx.QueryRow(ctx, `SELECT finished AND catchup_done AND NOT current_run AND NOT live AND NOT stopped
		AND NOT abandoned AND processed=total AND total>0 AND through_at IS NOT DISTINCT FROM ends_at
		FROM story_library_runs WHERE id=$1 FOR UPDATE`, runID).Scan(&eligible)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrMissing
	}
	if err != nil {
		return err
	}
	if !eligible {
		return ErrConflict
	}
	if current == 0 {
		return tx.Commit(ctx)
	}
	source, err := reviewHistory(ctx, tx, current)
	if err != nil {
		return err
	}
	applied, err := reviewHistory(ctx, tx, runID)
	if err != nil {
		return err
	}
	// A retry may already have applied a prefix of each story's decisions.
	// A review accepted since that pass is replayed only after its predecessors.
	for story, done := range applied {
		original := source[story]
		if len(done) > len(original) {
			return ErrConflict
		}
		for i, a := range done {
			if a.reviewEdge != original[i].reviewEdge {
				return ErrConflict
			}
		}
	}
	for story, history := range source {
		for _, a := range history[len(applied[story]):] {
			req := ReviewRequest{RunID: runID, ArticleID: a.ArticleID, Action: a.Action}
			err := writeReview(ctx, tx, story, req, &a)
			if errors.Is(err, ErrMissing) {
				return ErrConflict
			}
			if err != nil {
				return err
			}
		}
	}
	return tx.Commit(ctx)
}
