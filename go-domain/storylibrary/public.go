package storylibrary

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	publicDaysLimit  = 3660
	publicStoryLimit = 2000
	publicItemLimit  = 15000
	publicJSONLimit  = 5 << 20
)

var errPublicLimit = errors.New("story reader capacity exceeded")

// Keep the reader wire types separate from the admin and persisted models.
// The web application resolves public article metadata and source access.
type publicEdition struct {
	Version string        `json:"version"`
	Run     int64         `json:"run"`
	Day     string        `json:"day"`
	Days    []string      `json:"days"`
	Cards   []publicStory `json:"cards"`
	Items   []publicItem  `json:"items"`
	// There are no approved cross-story recommendations yet.
	Links [0]struct{} `json:"links"`
}

type publicItem struct {
	ID     int64  `json:"id"`
	Day    string `json:"d"`
	Hour   string `json:"h"`
	Number int    `json:"n"`
}
type publicEvent struct {
	ID   int64  `json:"id"`
	Kind string `json:"k"`
	Fact string `json:"f"`
}
type publicStory struct {
	ID     int64         `json:"id"`
	Day    string        `json:"d"`
	Title  string        `json:"t"`
	Intro  string        `json:"intro"`
	Status string        `json:"status"`
	Keys   []int64       `json:"keys"`
	Events []publicEvent `json:"events"`
}

// PublicEdition reconstructs a completed Belgrade day under a single read
// snapshot. A staging replay is visible only before the first promotion.
func PublicEdition(ctx context.Context, pool *pgxpool.Pool, date string) ([]byte, error) {
	loc, err := time.LoadLocation("Europe/Belgrade")
	if err != nil {
		return nil, err
	}
	if date != "" {
		if _, err = time.ParseInLocation(time.DateOnly, date, loc); err != nil {
			return nil, ErrMissing
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	p := publicEdition{Version: "1", Day: date, Cards: []publicStory{}, Items: []publicItem{}}
	var processed int
	var through *time.Time
	err = tx.QueryRow(ctx, `SELECT id,processed,CASE WHEN through_at IS NOT NULL THEN least(through_at,ends_at,now()) END
		FROM story_library_runs WHERE NOT abandoned AND (current_run OR (NOT stopped AND processed>0 AND through_at IS NOT NULL))
		ORDER BY current_run DESC,id DESC LIMIT 1`).Scan(&p.Run, &processed, &through)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrMissing
	}
	if err != nil {
		return nil, err
	}
	if processed <= 0 || through == nil {
		return nil, ErrMissing
	}
	cutoff := through.In(loc)
	end := time.Date(cutoff.Year(), cutoff.Month(), cutoff.Day(), 0, 0, 0, 0, loc)
	rows, err := tx.Query(ctx, `SELECT DISTINCT to_char(ready_at AT TIME ZONE 'Europe/Belgrade','YYYY-MM-DD') AS day
		FROM story_library_items WHERE run_id=$1 AND seq BETWEEN 1 AND $2 AND ready_at<$3
		ORDER BY day DESC LIMIT $4`, p.Run, processed, end, publicDaysLimit)
	if err != nil {
		return nil, err
	}
	p.Days, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	if len(p.Days) == 0 {
		return nil, ErrMissing
	}
	slices.Reverse(p.Days)
	if p.Day == "" {
		p.Day = p.Days[len(p.Days)-1]
	}
	if !slices.Contains(p.Days, p.Day) {
		return nil, ErrMissing
	}
	start, err := time.ParseInLocation(time.DateOnly, p.Day, loc)
	if err != nil {
		return nil, err
	}
	end = start.AddDate(0, 0, 1)
	if err = p.loadStories(ctx, tx, end); err != nil {
		return nil, err
	}
	if err = p.loadItems(ctx, tx, processed, start, end); err != nil {
		return nil, err
	}
	body, err := json.Marshal(p)
	if len(body) >= publicJSONLimit {
		return nil, errPublicLimit
	}
	return body, err
}

func (p *publicEdition) loadStories(ctx context.Context, tx pgx.Tx, end time.Time) error {
	// Filter after choosing the latest revision, so a later hold never
	// resurrects an older active version. Suppress the disputed roaming
	// attachment in the SEPA story by using its last unaffected snapshot.
	rows, err := tx.Query(ctx, `WITH latest AS (
		SELECT DISTINCT ON (story_id) story_id,data FROM story_library_versions
		WHERE run_id=$1 AND available_at<$2 ORDER BY story_id,available_at DESC,revision DESC
	), eligible AS (
		SELECT story_id, CASE WHEN story_id=1592 AND data->'events' @> '[{"id":4836}]'::jsonb THEN (
			SELECT v.data FROM story_library_versions v
			WHERE v.run_id=$1 AND v.story_id=1592 AND v.available_at<$2
			AND NOT (v.data->'events' @> '[{"id":4836}]'::jsonb)
			ORDER BY v.available_at DESC,v.revision DESC LIMIT 1
		) ELSE data END AS snapshot FROM latest
		WHERE data->>'state'='active' AND data->'versions'->0 IS NOT NULL
	)
	SELECT story_id,CASE WHEN octet_length(snapshot::text)<=$3 THEN snapshot END
	FROM eligible WHERE snapshot IS NOT NULL ORDER BY story_id LIMIT $4`, p.Run, end, publicJSONLimit, publicStoryLimit+1)
	if err != nil {
		return err
	}
	defer rows.Close()
	var total int
	for rows.Next() {
		var id int64
		var data []byte
		if err := rows.Scan(&id, &data); err != nil {
			return err
		}
		total += len(data)
		if data == nil || total > 64<<20 || len(p.Cards) >= publicStoryLimit {
			return errPublicLimit
		}
		var c Card
		if err := json.Unmarshal(data, &c); err != nil {
			return err
		}
		if c.ID != id {
			return errors.New("invalid library story")
		}
		if story, ok := readerStory(c, p.Day, end); ok {
			p.Cards = append(p.Cards, story)
		}
	}
	return rows.Err()
}

func readerStory(c Card, day string, end time.Time) (publicStory, bool) {
	if c.State != "active" || c.ID <= 0 || c.MergedInto != 0 || c.ReceiptChanged || len(c.Versions) == 0 {
		return publicStory{}, false
	}
	v := c.Versions[len(c.Versions)-1]
	if !v.At.Before(end) || len(v.Keys) == 0 || strings.TrimSpace(v.Title) == "" || strings.TrimSpace(v.Intro) == "" || strings.TrimSpace(v.Status) == "" {
		return publicStory{}, false
	}
	text := strings.ToLower(v.Title + "\n" + v.Intro + "\n" + v.Status)
	private := func(reason string) bool {
		s := strings.TrimSpace(reason)
		return s != "" && strings.Contains(text, strings.ToLower(s))
	}
	if private(v.Reason) || private(c.Reason) {
		return publicStory{}, false
	}
	for _, link := range c.Links {
		if private(link.Reason) {
			return publicStory{}, false
		}
	}
	story := publicStory{ID: c.ID, Day: day, Title: v.Title, Intro: v.Intro, Status: v.Status, Keys: v.Keys}
	seen := map[int64]bool{}
	for _, a := range c.Events {
		if a.SupersededBy != 0 {
			continue
		}
		if a.ID <= 0 || seen[a.ID] || !a.At.Before(end) || c.ID == 1592 && a.ID == 4836 {
			return publicStory{}, false
		}
		switch a.Kind {
		case "development", "context", "routine", "duplicate":
		default:
			return publicStory{}, false
		}
		seen[a.ID] = true
		story.Events = append(story.Events, publicEvent{ID: a.ID, Kind: a.Kind, Fact: a.Fact})
	}
	if len(story.Events) < 2 {
		return publicStory{}, false
	}
	for _, id := range v.Keys {
		if !seen[id] {
			return publicStory{}, false
		}
	}
	for _, issue := range v.Issues {
		if !seen[issue.Source] {
			return publicStory{}, false
		}
	}
	return story, true
}

func (p *publicEdition) loadItems(ctx context.Context, tx pgx.Tx, processed int, start, end time.Time) error {
	var ids []int64
	for _, c := range p.Cards {
		for _, e := range c.Events {
			if len(ids) >= publicItemLimit {
				return errPublicLimit
			}
			ids = append(ids, e.ID)
		}
	}
	rows, err := tx.Query(ctx, `SELECT article_id,seq,ready_at FROM story_library_items
		WHERE run_id=$1 AND seq BETWEEN 1 AND $2 AND ready_at<$3 AND (ready_at>=$4 OR article_id=ANY($5))
		ORDER BY seq LIMIT $6`, p.Run, processed, end, start, ids, publicItemLimit+1)
	if err != nil {
		return err
	}
	defer rows.Close()
	numbers := map[int64]int{}
	for rows.Next() {
		var item publicItem
		var at time.Time
		if err := rows.Scan(&item.ID, &item.Number, &at); err != nil {
			return err
		}
		if len(p.Items) >= publicItemLimit {
			return errPublicLimit
		}
		local := at.In(start.Location())
		item.Day, item.Hour = local.Format(time.DateOnly), local.Format("15:04")
		numbers[item.ID] = item.Number
		p.Items = append(p.Items, item)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// Skip an inconsistent card without leaking orphaned earlier sources.
	used := map[int64]bool{}
	p.Cards = slices.DeleteFunc(p.Cards, func(c publicStory) bool {
		for _, e := range c.Events {
			if numbers[e.ID] == 0 {
				return true
			}
		}
		for _, e := range c.Events {
			used[e.ID] = true
		}
		slices.SortFunc(c.Events, func(a, b publicEvent) int { return numbers[a.ID] - numbers[b.ID] })
		return false
	})
	p.Items = slices.DeleteFunc(p.Items, func(i publicItem) bool { return i.Day != p.Day && !used[i.ID] })
	return nil
}
