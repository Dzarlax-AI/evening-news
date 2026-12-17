package repositories

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"net/url"
	"strings"
)

type EditionRow struct {
	ID, Story, Event, Seq int64
	Day, Hour             string
}
type Edition struct {
	Revision, Day string
	Run           int64
	Feedback      bool
	Days          []string
	Rows          []EditionRow
	Total         int
	// Names holds the neutral story names for the reader's language, by story root.
	// A story without one keeps its first publication's title.
	Names map[int64]string
	// Keys maps a story root to its permanent key; Aliases maps a key to its retired
	// keys, ascending. Both are best effort: key = root and no aliases without them.
	Keys    map[int64]int64
	Aliases map[int64][]int64
}

const visibleAssignments = `SELECT s.*, (s.ready_at AT TIME ZONE 'Europe/Belgrade')::date AS day
 FROM story_assignments s JOIN articles a ON a.id=s.article_id
 WHERE s.revision=$1 AND NOT EXISTS(SELECT FROM story_exclusions h WHERE h.revision=s.revision AND h.story_id=s.story_id) AND ` + publishedStories + ` AND nullif(trim(a.title),'') IS NOT NULL`
const publishedStories = `a.processing_state='completed' AND a.is_advertisement IS NOT TRUE`

func (p *Postgres) ReadEdition(ctx context.Context, day string, article, story, limit, offset int64) (d Edition, err error) {
	tx, err := p.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return d, err
	}
	defer tx.Rollback(ctx)
	// Serbian readers page and count only translated publications, so totals,
	// limits and offsets match the cards the handler returns. A translated
	// publication may head a story whose root article has no translation.
	visible, rooted := visibleAssignments, "bool_or(article_id=story_id)"
	if isSerbian(ctx) {
		visible += ` AND ` + serbianReady
		rooted = "true"
	}
	err = tx.QueryRow(ctx, `SELECT revision,run_id,feedback FROM story_editions WHERE active AND published`).Scan(&d.Revision, &d.Run, &d.Feedback)
	if err != nil {
		return d, err
	}
	err = tx.QueryRow(ctx, `WITH visible AS (`+visible+`) SELECT array_agg(DISTINCT day::text ORDER BY day::text DESC) FROM visible`, d.Revision).Scan(&d.Days)
	if err != nil {
		return d, err
	}
	if len(d.Days) == 0 {
		return d, pgx.ErrNoRows
	}
	if day == "" {
		day = d.Days[0]
	}
	d.Day = day
	err = tx.QueryRow(ctx, `WITH visible AS (`+visible+`), groups AS (
 SELECT story_id, max(seq) AS last FROM visible WHERE day<=$2::date GROUP BY story_id
 HAVING count(*)>=2 AND `+rooted+`)
 SELECT count(*) FROM groups`, d.Revision, day).Scan(&d.Total)
	if err != nil {
		return d, err
	}
	// Cards follow the latest update. The feed's top stories put the sharpest
	// story first: most timeline entries (events, not every outlet's copy) in the
	// 24 hours before the newest publication, then most entries overall, then the
	// story that started earlier. A sliding window, not the calendar day, keeps
	// big but quiet stories from taking the top right after midnight.
	rank := "max(seq) DESC"
	if topStories(ctx) && limit > 0 {
		rank = "count(DISTINCT event_id) FILTER (WHERE ready_at>edge-interval '24 hours') DESC, count(DISTINCT event_id) DESC, min(seq), story_id"
	}
	rows, err := tx.Query(ctx, `WITH visible AS (`+visible+` AND s.ready_at < (($2::date+1)::timestamp AT TIME ZONE 'Europe/Belgrade')),
 chosen AS (SELECT story_id,row_number() OVER (ORDER BY `+rank+`) AS rank
 FROM visible CROSS JOIN (SELECT max(ready_at) AS edge FROM visible) newest GROUP BY story_id
 HAVING CASE WHEN $3::bigint>0 THEN bool_or(article_id=$3)
 WHEN $4::bigint>0 THEN story_id=$4
 WHEN $5::int>0 THEN count(*)>=2 AND `+rooted+`
 ELSE bool_or(day=$2::date) END
 ORDER BY rank LIMIT nullif($5,0) OFFSET $6)
 SELECT article_id,story_id,event_id,seq,day::text,to_char(ready_at AT TIME ZONE 'Europe/Belgrade','HH24:MI')
 FROM visible JOIN chosen USING(story_id) ORDER BY rank,seq LIMIT 15001`, d.Revision, day, article, story, limit, offset)
	if err != nil {
		return d, err
	}
	d.Rows, err = pgx.CollectRows(rows, pgx.RowToStructByPos[EditionRow])
	if err != nil {
		return d, err
	}
	if len(d.Rows) > 15000 || (len(d.Rows) == 0 && limit == 0) {
		return d, pgx.ErrNoRows
	}
	roots := make([]int64, 0, len(d.Rows))
	seen := map[int64]bool{}
	for _, x := range d.Rows {
		if !seen[x.Story] {
			seen[x.Story] = true
			roots = append(roots, x.Story)
		}
	}
	d.Keys, d.Aliases = readStoryKeys(ctx, tx, d.Revision, roots)
	d.Names = readStoryNames(ctx, tx, d.Keys)
	return d, tx.Commit(ctx)
}

// readStoryKeys loads the permanent keys and aliases of the stories in rows. They are
// an enhancement: a missing table (web deployed before the migration) or any other
// failure falls back to key = story, no aliases.
func readStoryKeys(ctx context.Context, tx pgx.Tx, revision string, roots []int64) (map[int64]int64, map[int64][]int64) {
	keys := make(map[int64]int64, len(roots))
	for _, id := range roots {
		keys[id] = id
	}
	if len(roots) == 0 {
		return keys, nil
	}
	// A savepoint keeps a failed lookup from aborting the edition's transaction.
	sp, err := tx.Begin(ctx)
	if err != nil {
		return keys, nil
	}
	defer sp.Rollback(ctx)
	r, err := sp.Query(ctx, `SELECT r.id, coalesce(k.key, r.id) FROM unnest($2::bigint[]) AS r(id)
 LEFT JOIN story_keys k ON k.revision=$1 AND k.story_id=r.id`, revision, roots)
	if err != nil {
		return keys, nil
	}
	found := make(map[int64]int64, len(roots))
	for r.Next() {
		var root, key int64
		if err := r.Scan(&root, &key); err != nil {
			r.Close()
			return keys, nil
		}
		found[root] = key
	}
	if r.Err() != nil {
		return keys, nil
	}
	ids := make([]int64, 0, len(found))
	for _, k := range found {
		ids = append(ids, k)
	}
	ar, err := sp.Query(ctx, `SELECT key, alias FROM story_key_aliases WHERE revision=$1 AND key=ANY($2) ORDER BY key, alias`, revision, ids)
	if err != nil {
		return keys, nil
	}
	aliases := map[int64][]int64{}
	for ar.Next() {
		var key, alias int64
		if err := ar.Scan(&key, &alias); err != nil {
			ar.Close()
			return keys, nil
		}
		aliases[key] = append(aliases[key], alias)
	}
	if ar.Err() != nil {
		return keys, nil
	}
	return found, aliases
}

// readStoryNames loads the names the story-names worker saved, by story key, and
// returns them by story root. Names are an enhancement: a missing table (web deployed
// before the migration) or any other failure leaves the cards with their first
// publication's title.
func readStoryNames(ctx context.Context, tx pgx.Tx, keys map[int64]int64) map[int64]string {
	if len(keys) == 0 {
		return nil
	}
	byKey := make(map[int64][]int64, len(keys))
	ids := make([]int64, 0, len(keys))
	for root, key := range keys {
		if len(byKey[key]) == 0 {
			ids = append(ids, key)
		}
		byKey[key] = append(byKey[key], root)
	}
	locale := "ru"
	if isSerbian(ctx) {
		locale = "sr-Latn"
	}
	sp, err := tx.Begin(ctx)
	if err != nil {
		return nil
	}
	defer sp.Rollback(ctx)
	r, err := sp.Query(ctx, `SELECT key,name FROM story_names WHERE locale=$1 AND key=ANY($2)`, locale, ids)
	if err != nil {
		return nil
	}
	names := map[int64]string{}
	for r.Next() {
		var key int64
		var name string
		if r.Scan(&key, &name) == nil && strings.TrimSpace(name) != "" {
			for _, root := range byKey[key] {
				names[root] = strings.TrimSpace(name)
			}
		}
	}
	if r.Err() != nil {
		return nil
	}
	return names
}

// ResolveStoryKey returns the root story ID in the active edition whose key is key, or
// that has key among its aliases. pgx.ErrNoRows means no such story. Without the key
// tables the key is the story ID.
func (p *Postgres) ResolveStoryKey(ctx context.Context, key int64) (int64, error) {
	var rev string
	if err := p.pool.QueryRow(ctx, `SELECT revision FROM story_editions WHERE active AND published`).Scan(&rev); err != nil {
		return 0, err
	}
	var story int64
	err := p.pool.QueryRow(ctx, `SELECT story FROM (
 SELECT 0 AS pri, k.story_id AS story FROM story_keys k WHERE k.revision=$1 AND k.key=$2
 UNION ALL SELECT 0, s.article_id FROM story_assignments s WHERE s.revision=$1 AND s.article_id=$2 AND s.story_id=s.article_id
 AND NOT EXISTS(SELECT FROM story_keys k WHERE k.revision=$1 AND k.story_id=s.article_id)
 UNION ALL SELECT 1, k.story_id FROM story_key_aliases a JOIN story_keys k ON k.revision=a.revision AND k.key=a.key WHERE a.revision=$1 AND a.alias=$2
 UNION ALL SELECT 1, s.article_id FROM story_key_aliases a JOIN story_assignments s ON s.revision=a.revision AND s.article_id=a.key AND s.story_id=s.article_id
 AND NOT EXISTS(SELECT FROM story_keys k WHERE k.revision=a.revision AND k.story_id=s.article_id) WHERE a.revision=$1 AND a.alias=$2) c
 ORDER BY pri LIMIT 1`, rev, key).Scan(&story)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, err
	}
	if err != nil {
		// Older schema without the key tables: the key is the story ID.
		return key, nil
	}
	return story, nil
}

type Rating struct {
	Installation string `json:"installation"`
	Platform     string `json:"platform"`
	Client       string `json:"client_version"`
	Revision     string `json:"revision"`
	Story        int64  `json:"story_id"`
	Article      int64  `json:"article_id"`
	Vote         *int   `json:"vote"`
	Reason       string `json:"reason"`
}

func (p *Postgres) RateEdition(ctx context.Context, v Rating) error {
	var ok bool
	err := p.pool.QueryRow(ctx, `WITH members AS (`+visibleAssignments+` AND s.story_id=$2),
 target AS (SELECT e.revision,sha256(convert_to(lower($4::text)||':'||$1||':'||$2::text,'UTF8')) AS token
 FROM story_editions e WHERE revision=$1 AND active AND published AND feedback
 AND (SELECT count(*) FROM members)>=2 AND EXISTS(SELECT FROM members WHERE article_id=$2)
 AND ($3::bigint=0 OR EXISTS(SELECT FROM members WHERE article_id=$3))),
 removed AS (DELETE FROM story_ratings r USING target t WHERE $5::smallint=0 AND r.revision=t.revision AND r.story_id=$2 AND r.article_id=$3 AND r.installation=t.token),
 saved AS (INSERT INTO story_ratings(revision,story_id,article_id,event_id,installation,platform,client_version,vote,reason)
 SELECT revision,$2,$3,(SELECT event_id FROM members WHERE article_id=$3),token,$6,$7,$5,$8 FROM target WHERE $5<>0
 ON CONFLICT(revision,story_id,article_id,installation) DO UPDATE SET
 vote=excluded.vote,reason=excluded.reason,platform=excluded.platform,client_version=excluded.client_version,updated_at=now()
 WHERE (story_ratings.vote,story_ratings.reason) IS DISTINCT FROM (excluded.vote,excluded.reason))
 SELECT EXISTS(SELECT FROM target)`, v.Revision, v.Story, v.Article, v.Installation, *v.Vote, v.Platform, v.Client, v.Reason).Scan(&ok)
	if err == nil && !ok {
		return pgx.ErrNoRows
	}
	return err
}

const ratingsCTE = `WITH ratings AS (
 SELECT revision,story_id,article_id,platform,vote,reason,(updated_at AT TIME ZONE 'Europe/Belgrade')::date AS day,1::bigint AS n FROM story_ratings
 UNION ALL SELECT revision,story_id,article_id,platform,vote,reason,day,n FROM story_rating_history)`
const ratingsReport = ratingsCTE + `, picked AS (
 SELECT * FROM ratings WHERE ($1='' OR revision=$1) AND ($2='' OR platform=$2) AND day BETWEEN coalesce(nullif($3,'')::date,'-infinity') AND coalesce(nullif($4,'')::date,'infinity')),
 issues AS (SELECT story_id,article_id,revision,reason,sum(n) AS count FROM picked WHERE vote=-1 GROUP BY 1,2,3,4 ORDER BY count DESC,story_id,article_id LIMIT 100)
 SELECT jsonb_build_object(
 'articles',jsonb_build_object('yes',coalesce(sum(n) FILTER(WHERE article_id>0 AND vote=1),0),'no',coalesce(sum(n) FILTER(WHERE article_id>0 AND vote=-1),0)),
 'stories',jsonb_build_object('yes',coalesce(sum(n) FILTER(WHERE article_id=0 AND vote=1),0),'no',coalesce(sum(n) FILTER(WHERE article_id=0 AND vote=-1),0)),
 'revisions',ARRAY(SELECT revision FROM story_editions ORDER BY created_at DESC),
 'reasons',coalesce((SELECT jsonb_object_agg(reason,total) FROM (SELECT reason,sum(n) total FROM picked WHERE vote=-1 GROUP BY reason) sub),'{}'),
 'complaints',coalesce((SELECT jsonb_agg(to_jsonb(i)||jsonb_build_object('title',coalesce(a.title,'')) ORDER BY i.count DESC) FROM issues i LEFT JOIN articles a ON a.id=coalesce(nullif(i.article_id,0),i.story_id)),'[]')) FROM picked`

const adminCTE = ratingsCTE + `, edition AS (SELECT revision FROM story_editions WHERE CASE WHEN $1='' THEN active ELSE revision=$1 END),
 votes AS (SELECT story_id,article_id,sum(n) AS n FROM ratings JOIN edition USING(revision) WHERE vote=-1 AND day<=coalesce(nullif($2,'')::date,'infinity') GROUP BY 1,2),
 base AS (SELECT s.*,coalesce(a.title,'') AS title,(ready_at AT TIME ZONE 'Europe/Belgrade')::date AS day
 FROM story_assignments s JOIN edition USING(revision) LEFT JOIN articles a ON a.id=s.article_id
 WHERE ready_at<((coalesce(nullif($2,'')::date,'infinity')+1)::timestamp AT TIME ZONE 'Europe/Belgrade'))`
const detailReport = adminCTE + `
 SELECT jsonb_build_object('revision',revision,'id',story_id,'title',(array_agg(title ORDER BY seq))[1],'excluded',EXISTS(SELECT FROM story_exclusions h WHERE h.revision=base.revision AND h.story_id=base.story_id),
 'items',jsonb_agg(jsonb_build_object('id',article_id,'title',title,'day',day,'event_id',event_id,'reason',reason,'approx',approximate,'complaints',coalesce(n,0)) ORDER BY seq))
 FROM base LEFT JOIN votes USING(story_id,article_id) WHERE story_id=$3 GROUP BY revision,story_id`
const listReport = adminCTE + `, groups AS (
 SELECT story_id AS id,(array_agg(title ORDER BY seq))[1] AS title,max(day) AS day,count(*) AS articles,count(DISTINCT event_id) AS events
 FROM base GROUP BY story_id HAVING (count(*)=1)=($3='standalone') AND bool_or(strpos(lower(title),lower($4))>0)
 AND bool_or(day BETWEEN coalesce(nullif($5,'')::date,'-infinity') AND coalesce(nullif($6,'')::date,'infinity'))),
 page AS (SELECT g.*,coalesce(v.total,0) AS complaints FROM groups g LEFT JOIN (SELECT story_id,sum(n) total FROM votes GROUP BY 1) v ON g.id=v.story_id
 ORDER BY CASE WHEN $7='size' THEN articles WHEN $7='complaints' THEN coalesce(v.total,0) END DESC,day DESC,id DESC LIMIT 30 OFFSET $8)
 SELECT jsonb_build_object('revision',revision,'total',(SELECT count(*) FROM groups),'stories',coalesce((SELECT jsonb_agg(page) FROM page),'[]')) FROM edition`

func (p *Postgres) EditionReport(ctx context.Context, q url.Values, id, off int64, ratings bool) (json.RawMessage, error) {
	var out json.RawMessage
	var err error
	rev, asOf := q.Get("revision"), q.Get("as_of")
	switch {
	case ratings:
		err = p.pool.QueryRow(ctx, ratingsReport, rev, q.Get("platform"), q.Get("from"), q.Get("to")).Scan(&out)
	case id > 0:
		err = p.pool.QueryRow(ctx, detailReport, rev, asOf, id).Scan(&out)
	default:
		err = p.pool.QueryRow(ctx, listReport, rev, asOf, q.Get("group"), strings.TrimSpace(q.Get("q")), q.Get("from"), q.Get("to"), q.Get("sort"), off).Scan(&out)
	}
	return out, err
}
func (p *Postgres) EditionMatches(ctx context.Context, ids []int64) (map[int64]int64, error) {
	var rev string
	if err := p.pool.QueryRow(ctx, "SELECT revision FROM story_editions WHERE published AND active").Scan(&rev); err != nil {
		return nil, err
	}
	// A Serbian link needs the article and at least one other member translated,
	// otherwise the story would not show it (see StoryPublications).
	readable := publishedStories
	if isSerbian(ctx) {
		readable += ` AND ` + serbianReady
	}
	rows, err := p.pool.Query(ctx, `SELECT s.article_id,s.story_id FROM story_assignments s JOIN articles a ON a.id=s.article_id
 WHERE s.revision=$1 AND NOT EXISTS(SELECT FROM story_exclusions h WHERE h.revision=s.revision AND h.story_id=s.story_id) AND s.article_id=ANY($2) AND `+readable+`
 AND EXISTS(SELECT FROM story_assignments x JOIN articles a ON a.id=x.article_id WHERE x.revision=$1 AND x.story_id=s.story_id AND x.article_id<>s.article_id AND `+readable+`)
 AND EXISTS(SELECT FROM articles a WHERE a.id=s.story_id AND `+publishedStories+`)`, rev, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var a, b int64
		if err = rows.Scan(&a, &b); err != nil {
			return nil, err
		}
		out[a] = b
	}
	return out, rows.Err()
}
