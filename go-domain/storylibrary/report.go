package storylibrary

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-domain/storypilot"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrMissing = errors.New("library story not found")

type Query struct {
	Search, Group string
	Offset, ID    int64
	// All upper bounds are exclusive local midnights.
	Before, From, Until time.Time
}

type reference struct {
	ID         int64  `json:"id"`
	Title      string `json:"title"`
	MergedInto int64  `json:"merged_into"`
}

type reportPage struct {
	RunID        int64          `json:"run_id"`
	Current      bool           `json:"current_run"`
	State        string         `json:"state"`
	StartedAt    *time.Time     `json:"started_at,omitempty"`
	EndsAt       *time.Time     `json:"ends_at,omitempty"`
	Through      *time.Time     `json:"through,omitempty"`
	Processed    int64          `json:"processed"`
	Total        int64          `json:"total"`
	Approximate  int64          `json:"approximate"`
	Calls        int64          `json:"calls"`
	ConfirmedUSD float64        `json:"confirmed_usd"`
	ReservedUSD  float64        `json:"reserved_usd"`
	CostUSD      float64        `json:"cost_usd"`
	LimitUSD     int            `json:"limit_usd"`
	Reason       string         `json:"reason"`
	Topics       []cardView     `json:"topics"`
	Group        string         `json:"group"`
	Offset       int64          `json:"offset"`
	Counts       map[string]int `json:"counts"`
	Links        []reference    `json:"links"`
}

type record struct {
	Card
	AvailableAt time.Time
	RecordedAt  time.Time
}

type eventView struct {
	storypilot.Article
	Approximate bool `json:"approximate"`
}
type editionView struct {
	storypilot.Version
	RecordedAt time.Time `json:"recorded_at"`
}
type linkView struct {
	Link
	CanDetach  bool `json:"can_detach"`
	CanConfirm bool `json:"can_confirm"`
}
type cardView struct {
	storypilot.Topic
	Revision    int64         `json:"revision"`
	Revived     bool          `json:"revived"`
	Aliases     []string      `json:"aliases"`
	AvailableAt time.Time     `json:"available_at"`
	RecordedAt  time.Time     `json:"recorded_at"`
	Events      []eventView   `json:"events"`
	Versions    []editionView `json:"versions"`
	Links       []linkView    `json:"links"`
}

// Report holds a single read snapshot for run progress, search, related stories
// and receipt metadata. Only the last revision visible at the cutoff can match.
func Report(ctx context.Context, pool *pgxpool.Pool, q Query) (json.RawMessage, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	p := reportPage{State: "off", LimitUSD: 20, Topics: []cardView{}, Links: []reference{}}
	var stopped, finished, live bool
	var nano, reserved int64
	err = tx.QueryRow(ctx, `SELECT r.id,current_run,live,started_at,ends_at,through_at,stopped,finished,reason,
	processed,total,approximate,counted.calls,counted.nano,counted.held
	FROM (SELECT * FROM story_library_runs WHERE NOT abandoned ORDER BY current_run DESC,id DESC LIMIT 1) r
	CROSS JOIN LATERAL (SELECT count(*) calls,coalesce(sum(nano),0)::bigint nano, coalesce(sum(nano) FILTER(WHERE unknown),0)::bigint held FROM story_library_calls WHERE run_id=r.id) counted`).
		Scan(&p.RunID, &p.Current, &live, &p.StartedAt, &p.EndsAt, &p.Through, &stopped, &finished, &p.Reason, &p.Processed, &p.Total, &p.Approximate, &p.Calls, &nano, &reserved)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return nil, err
	case stopped:
		p.State = "stopped"
	case finished:
		p.State = "finished"
	case p.Reason != "":
		p.State = "paused"
	default:
		p.State = "running"
	}
	p.ReservedUSD = float64(reserved) / 1e9
	p.ConfirmedUSD = float64(nano-reserved) / 1e9
	p.CostUSD = float64(nano) / 1e9
	var cutoff *time.Time
	if !q.Before.IsZero() {
		cutoff = &q.Before
	}
	q.Search = strings.ToLower(strings.TrimSpace(q.Search))
	filter := q.Search != "" || !q.From.IsZero() || !q.Until.IsZero()
	// Rank only visible revisions. An unfiltered admin list needs no article
	// bodies or edition histories before pagination.
	rows, err := tx.Query(ctx, `SELECT story_id,revision,
	    coalesce((data->>'revived')::bool,false),
	    CASE WHEN data->>'state'='merged' OR coalesce((data->>'merged_into')::bigint,0)>0 THEN 'merged'
	         WHEN data->>'state'='review' THEN 'review'
	         WHEN jsonb_typeof(data->'versions')='array' AND data->'versions'->0 IS NOT NULL THEN 'ready'
	         WHEN jsonb_typeof(data->'events')='array' AND data->'events'->1 IS NOT NULL THEN 'forming'
	         ELSE 'single' END,
	    CASE WHEN $4 THEN data END
	FROM (SELECT DISTINCT ON (story_id) story_id,revision,available_at,data
	    FROM story_library_versions WHERE run_id=$1 AND ($2::timestamptz IS NULL OR available_at<$2)
	    AND ($3::bigint=0 OR story_id=$3)
	    ORDER BY story_id,available_at DESC,revision DESC) visible
	ORDER BY available_at DESC,story_id`, p.RunID, cutoff, q.ID, filter)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var matches []entry
	for rows.Next() {
		var e entry
		var data []byte
		if err := rows.Scan(&e.ID, &e.Revision, &e.Revived, &e.Group, &data); err != nil {
			return nil, err
		}
		if filter {
			var r record
			if err := json.Unmarshal(data, &r.Card); err != nil {
				return nil, err
			}
			if !r.matches(q) {
				continue
			}
		}
		matches = append(matches, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if q.ID != 0 && len(matches) == 0 {
		return nil, ErrMissing
	}
	page := p.selectPage(matches, q)
	if err := p.loadCards(ctx, tx, page, cutoff, !live && p.Current && p.State == "finished" && cutoff == nil); err != nil {
		return nil, err
	}
	if err := p.metadata(ctx, tx, cutoff); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(p)
	if len(raw) >= 5<<20 {
		return nil, errors.New("library page too large")
	}
	return raw, err
}

func (r record) matches(q Query) bool {
	if !q.From.IsZero() || !q.Until.IsZero() {
		active := false
		for _, a := range r.Events {
			if !a.At.Before(q.From) && (q.Until.IsZero() || a.At.Before(q.Until)) {
				active = true
				break
			}
		}
		if !active {
			return false
		}
	}
	has := func(s string) bool { return strings.Contains(strings.ToLower(s), q.Search) }
	if q.Search == "" || has("#"+strconv.FormatInt(r.ID, 10)) || has(r.Title) {
		return true
	}
	for _, name := range r.Aliases {
		if has(name) {
			return true
		}
	}
	for _, a := range r.Events {
		if has(a.Title + " " + a.Fact) {
			return true
		}
	}
	for _, v := range r.Versions {
		if has(v.Title + " " + v.Intro + " " + v.Status) {
			return true
		}
	}
	return false
}

type entry struct {
	ID, Revision int64
	Revived      bool
	Group        string
}

func (p *reportPage) loadCards(ctx context.Context, tx pgx.Tx, page []entry, cutoff *time.Time, editable bool) error {
	if len(page) == 0 {
		return nil
	}
	var ids, revisions, related []int64
	for _, e := range page {
		ids = append(ids, e.ID)
		revisions = append(revisions, e.Revision)
	}
	rows, err := tx.Query(ctx, `SELECT v.available_at,v.recorded_at,v.data
        FROM unnest($2::bigint[],$3::bigint[]) WITH ORDINALITY AS chosen(id,rev,pos)
        JOIN story_library_versions v ON v.story_id=chosen.id AND v.revision=chosen.rev AND v.run_id=$1
        ORDER BY chosen.pos`, p.RunID, ids, revisions)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var r record
		var data []byte
		if err := rows.Scan(&r.AvailableAt, &r.RecordedAt, &data); err != nil {
			return err
		}
		if err := json.Unmarshal(data, &r.Card); err != nil {
			return err
		}
		e := page[len(p.Topics)]
		if r.ID != e.ID || r.Revision != e.Revision {
			return errors.New("invalid library revision")
		}
		if r.MergedInto > 0 {
			related = append(related, r.MergedInto)
		}
		for _, l := range r.Links {
			if l.Related > 0 {
				related = append(related, l.Related)
			}
		}
		p.Topics = append(p.Topics, r.view(editable))
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(related) == 0 {
		return nil
	}
	rows, err = tx.Query(ctx, `SELECT DISTINCT ON (story_id) story_id,data->>'title',coalesce((data->>'merged_into')::bigint,0)
        FROM story_library_versions WHERE run_id=$1 AND story_id=ANY($2) AND ($3::timestamptz IS NULL OR available_at<$3)
        ORDER BY story_id,available_at DESC,revision DESC`, p.RunID, related, cutoff)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var ref reference
		if err := rows.Scan(&ref.ID, &ref.Title, &ref.MergedInto); err != nil {
			return err
		}
		p.Links = append(p.Links, ref)
	}
	return rows.Err()
}

func (p *reportPage) selectPage(matches []entry, q Query) []entry {
	order := []string{"ready", "forming", "review", "single", "merged", "revived"}
	p.Counts = map[string]int{}
	for _, g := range order {
		p.Counts[g] = 0
	}
	for _, r := range matches {
		p.Counts[r.Group]++
		if r.Revived {
			p.Counts["revived"]++
		}
	}
	p.Offset = 0
	p.Group = q.Group
	if p.Group == "" {
		p.Group = "ready"
		for _, g := range order {
			if p.Counts[g] > 0 {
				p.Group = g
				break
			}
		}
	}
	var group []entry
	for _, r := range matches {
		if r.Group == p.Group || p.Group == "revived" && r.Revived {
			group = append(group, r)
		}
	}
	if q.Offset > 0 && q.Offset < int64(len(group)) {
		p.Offset = q.Offset
	}
	return group[p.Offset:min(p.Offset+25, int64(len(group)))]
}

func (r record) view(editable bool) cardView {
	v := cardView{Topic: r.Topic, Revision: r.Revision, Revived: r.Revived, Aliases: append([]string{}, r.Aliases...), AvailableAt: r.AvailableAt, RecordedAt: r.RecordedAt,
		Events: []eventView{}, Versions: []editionView{}, Links: []linkView{}}
	v.Inherited = nil
	for _, a := range r.Events {
		a.Summary = ""
		v.Events = append(v.Events, eventView{Article: a})
	}
	for _, edition := range r.Versions {
		v.Versions = append(v.Versions, editionView{Version: edition})
	}
	for _, l := range r.Links {
		detach, confirm := permissions(r.Card, l)
		v.Links = append(v.Links, linkView{l, editable && detach, editable && confirm})
	}
	return v
}

// A later revision may carry forward an edition. Use its first persisted
// appearance instead of the timestamp of a subsequent link review.
func (p *reportPage) metadata(ctx context.Context, tx pgx.Tx, cutoff *time.Time) error {
	if len(p.Topics) == 0 {
		return nil
	}
	events := map[int64]*eventView{}
	var articles, stories []int64
	for _, t := range p.Topics {
		if len(t.Versions) > 0 {
			stories = append(stories, t.ID)
		}
		for i, a := range t.Events {
			articles = append(articles, a.ID)
			events[a.ID] = &t.Events[i]
		}
	}
	rows, err := tx.Query(ctx, `SELECT article_id,approximate FROM story_library_items WHERE run_id=$1 AND article_id=ANY($2)`, p.RunID, articles)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var approx bool
		if err := rows.Scan(&id, &approx); err != nil {
			return err
		}
		events[id].Approximate = approx
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(stories) == 0 {
		return nil
	}
	// Editions append in order and detaching a source only truncates a suffix.
	// Distinct editions can have identical availability timestamps.
	rows, err = tx.Query(ctx, `SELECT story_id, ordinal, min(recorded_at)
	FROM story_library_versions
	CROSS JOIN LATERAL generate_series(1,jsonb_array_length(nullif(data->'versions','null'::jsonb))) AS ordinal
	WHERE run_id=$1 AND story_id=ANY($2) AND ($3::timestamptz IS NULL OR available_at<$3)
	GROUP BY story_id,ordinal`, p.RunID, stories, cutoff)
	if err != nil {
		return err
	}
	defer rows.Close()
	editions := map[int64][]editionView{}
	for _, t := range p.Topics {
		editions[t.ID] = t.Versions
	}
	for rows.Next() {
		var id int64
		var ordinal int
		var recorded time.Time
		if err := rows.Scan(&id, &ordinal, &recorded); err != nil {
			return err
		}
		if ordinal <= len(editions[id]) {
			editions[id][ordinal-1].RecordedAt = recorded
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return nil
}
