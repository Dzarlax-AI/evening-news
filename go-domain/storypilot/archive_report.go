package storypilot

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	archivePageSize       = 25
	archiveReportLimitUSD = 20
	archiveResponseLimit  = 5 << 20
)

var ErrArchiveTopicNotFound = errors.New("archive topic not found")

type ArchiveQuery struct {
	Search, Group string
	Offset, ID    int64
}

type archiveLink struct {
	ID         int64  `json:"id"`
	Title      string `json:"title"`
	MergedInto int64  `json:"merged_into"`
}

type archivePage struct {
	State       string         `json:"state"`
	StartedAt   *time.Time     `json:"started_at,omitempty"`
	EndsAt      *time.Time     `json:"ends_at,omitempty"`
	Through     *time.Time     `json:"through,omitempty"`
	Processed   int64          `json:"processed"`
	Total       int64          `json:"total"`
	Approximate int64          `json:"approximate"`
	Calls       int64          `json:"calls"`
	CostUSD     float64        `json:"cost_usd"`
	LimitUSD    int            `json:"limit_usd"`
	Reason      string         `json:"reason"`
	Topics      []Topic        `json:"topics"`
	Group       string         `json:"group"`
	Offset      int64          `json:"offset"`
	Counts      map[string]int `json:"counts"`
	Links       []archiveLink  `json:"links"`
}

// ArchiveReport reads progress, charges and the corresponding topic snapshot
// from a single PostgreSQL statement. Historical dates never drive live expiry.
func ArchiveReport(ctx context.Context, pool *pgxpool.Pool, query ArchiveQuery) (json.RawMessage, error) {
	row := pool.QueryRow(ctx, `SELECT started_at, ends_at, through_at, stopped, finished, reason,
		processed, total, approximate, snapshot, usage.calls, usage.nano
		FROM story_archive
		CROSS JOIN (SELECT count(*) AS calls, coalesce(sum(nano),0)::bigint AS nano
		            FROM story_archive_calls) AS usage
		WHERE singleton`)
	var p archivePage
	var stopped, finished bool
	var raw []byte
	var nano int64
	err := row.Scan(&p.StartedAt, &p.EndsAt, &p.Through, &stopped, &finished, &p.Reason,
		&p.Processed, &p.Total, &p.Approximate, &raw, &p.Calls, &nano)
	if errors.Is(err, pgx.ErrNoRows) {
		return (archivePage{State: "off"}).render(nil, query)
	}
	if err != nil {
		return nil, err
	}
	p.CostUSD = float64(nano) / 1e9
	switch {
	case stopped:
		p.State = "stopped"
	case finished:
		p.State = "finished"
	case p.Reason != "":
		p.State = "paused"
	default:
		p.State = "running"
	}
	var data snapshot
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	return p.render(data.Topics, query)
}

// Grouping and matching mirror the weekly pilot in admin-topics.ts.
func archiveGroup(t *Topic) string {
	switch {
	case t.MergedInto != 0 || t.State == "merged":
		return "merged"
	case t.State == "review":
		return "review"
	case len(t.Versions) > 0:
		return "ready"
	case len(t.Events) > 1:
		return "forming"
	default:
		return "single"
	}
}

func archiveMatches(t *Topic, q string) bool {
	if q == "" {
		return true
	}
	has := func(s string) bool { return strings.Contains(strings.ToLower(s), q) }
	if has(t.Title) || has("#"+strconv.FormatInt(t.ID, 10)) {
		return true
	}
	for _, a := range t.Events {
		if has(a.Title + " " + a.Fact) {
			return true
		}
	}
	for _, v := range t.Versions {
		if has(v.Title + " " + v.Intro + " " + v.Status) {
			return true
		}
	}
	return false
}

func archiveUpdated(t *Topic) int64 {
	var updated int64
	if n := len(t.Events); n > 0 {
		updated = t.Events[n-1].At.UnixMilli()
	}
	if n := len(t.Versions); n > 0 {
		updated = max(updated, t.Versions[n-1].At.UnixMilli())
	}
	return updated
}

func archiveLabel(t Topic) string {
	if n := len(t.Versions); n > 0 && t.Versions[n-1].Title != "" {
		return t.Versions[n-1].Title
	}
	for i := len(t.Events) - 1; i >= 0; i-- {
		a := t.Events[i]
		if a.Fact != "" && a.SupersededBy == 0 && a.Kind != "duplicate" {
			return a.Fact
		}
	}
	for _, a := range t.Events {
		if a.Title != "" {
			return a.Title
		}
	}
	return t.Title
}

func (p archivePage) render(all []Topic, query ArchiveQuery) (json.RawMessage, error) {
	p.LimitUSD = archiveReportLimitUSD
	p.Topics = []Topic{}
	p.Links = []archiveLink{}
	order := []string{"ready", "forming", "review", "single", "merged"}
	p.Counts = make(map[string]int, len(order))
	for _, group := range order {
		p.Counts[group] = 0
	}
	if query.ID != 0 {
		query = ArchiveQuery{ID: query.ID}
	}
	search := strings.ToLower(strings.TrimSpace(query.Search))
	p.Group = query.Group
	buckets := make(map[string][]*Topic)
	for i := range all {
		t := &all[i]
		if !archiveMatches(t, search) {
			continue
		}
		group := archiveGroup(t)
		p.Counts[group]++
		buckets[group] = append(buckets[group], t)
		if query.ID != 0 && t.ID == query.ID {
			p.Group = group
		}
	}
	if p.Group == "" {
		if query.ID != 0 {
			return nil, ErrArchiveTopicNotFound
		}
		// Without a search, avoid opening incidental singletons by default.
		if search == "" {
			order = order[:2]
		}
		p.Group = "ready"
		for _, g := range order {
			if p.Counts[g] > 0 {
				p.Group = g
				break
			}
		}
	}
	matches := buckets[p.Group]
	sort.SliceStable(matches, func(i, j int) bool { return archiveUpdated(matches[i]) > archiveUpdated(matches[j]) })
	if query.ID != 0 {
		for i, t := range matches {
			if t.ID == query.ID {
				p.Offset = int64(i / archivePageSize * archivePageSize)
				break
			}
		}
	} else if query.Offset > 0 && query.Offset < int64(len(matches)) {
		p.Offset = query.Offset
	}
	onPage := map[int64]bool{}
	parents := map[int64]bool{}
	for _, t := range matches[p.Offset:min(int64(len(matches)), p.Offset+archivePageSize)] {
		onPage[t.ID] = true
		if t.MergedInto != 0 {
			parents[t.MergedInto] = true
		}
		// The archive response only needs the same evidence shown by the pilot.
		view := *t
		view.Inherited = nil
		view.Events = append([]Article(nil), t.Events...)
		for i := range view.Events {
			view.Events[i].Summary = ""
		}
		p.Topics = append(p.Topics, view)
	}
	for _, t := range all {
		if parents[t.ID] || onPage[t.MergedInto] {
			p.Links = append(p.Links, archiveLink{ID: t.ID, Title: archiveLabel(t), MergedInto: t.MergedInto})
		}
	}
	raw, err := json.Marshal(p)
	if err == nil && len(raw) >= archiveResponseLimit {
		return nil, errors.New("archive page too large")
	}
	return raw, err
}
