package apnspush

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	storyScanInterval  = time.Minute
	storyScanBatch     = 200
	storyDailyCap      = 6
	storyDeliveryTTL   = 6 * time.Hour
	storyBodyMaxRunes  = 180
	storyNotifyPerHour = "1 hour"
)

// storyScanState keeps the throttle and the keyset cursor of one Service in
// memory. A restart only costs one early scan; all durable state is in the
// follow rows.
type storyScanState struct {
	last           time.Time
	instID         string
	key            int64
	haveCursorFrom bool
}

func (s *Service) storyScanDue() bool {
	s.storyMu.Lock()
	defer s.storyMu.Unlock()
	now := s.now()
	due := s.story.last.IsZero() || now.Sub(s.story.last) >= storyScanInterval || now.Before(s.story.last)
	if due {
		s.story.last = now
	}
	return due
}

// scanStoriesThrottled runs scanStories at most once a minute.
func (s *Service) scanStoriesThrottled(ctx context.Context) error {
	if !s.storyScanDue() {
		return nil
	}
	return s.scanStories(ctx)
}

type storyFollow struct {
	installationID string
	key            int64
}

// scanStories processes one bounded batch of follows. It does nothing while
// push_cutover.story_enabled is false or no edition is active and published.
func (s *Service) scanStories(ctx context.Context) error {
	if !s.valid() {
		return ErrUnavailable
	}
	var enabled bool
	if err := s.Pool.QueryRow(ctx, `SELECT story_enabled FROM push_cutover WHERE id=1`).Scan(&enabled); err != nil {
		return ErrUnavailable
	}
	if !enabled {
		return nil
	}
	var revision string
	if err := s.Pool.QueryRow(ctx, `SELECT revision FROM story_editions WHERE active AND published`).Scan(&revision); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return ErrUnavailable
	}
	s.storyMu.Lock()
	cursorInst, cursorKey, haveCursor := s.story.instID, s.story.key, s.story.haveCursorFrom
	s.storyMu.Unlock()
	var cursor any
	if haveCursor {
		cursor = cursorInst
	}
	// Follows are walked with a keyset cursor, so a large population of
	// follows without news cannot starve the ones behind it.
	rows, err := s.Pool.Query(ctx, `SELECT f.installation_id::text,f.key FROM push_story_follows f JOIN push_installations i ON i.installation_id=f.installation_id AND i.state='active'
 WHERE (f.notified_at IS NULL OR f.notified_at<now()-interval '`+storyNotifyPerHour+`')
 AND `+storyNewest+`
 AND ($1::uuid IS NULL OR (f.installation_id,f.key)>($1::uuid,$2::bigint))
 ORDER BY f.installation_id,f.key LIMIT $3`, cursor, cursorKey, storyScanBatch)
	if err != nil {
		return ErrUnavailable
	}
	var batch []storyFollow
	for rows.Next() {
		var f storyFollow
		if rows.Scan(&f.installationID, &f.key) != nil {
			rows.Close()
			return ErrUnavailable
		}
		batch = append(batch, f)
	}
	rows.Close()
	if rows.Err() != nil {
		return ErrUnavailable
	}
	s.storyMu.Lock()
	if len(batch) < storyScanBatch {
		s.story.instID, s.story.key, s.story.haveCursorFrom = "", 0, false
	} else {
		last := batch[len(batch)-1]
		s.story.instID, s.story.key, s.story.haveCursorFrom = last.installationID, last.key, true
	}
	s.storyMu.Unlock()
	for _, f := range batch {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.scanFollow(ctx, f); err != nil {
			return err
		}
	}
	return nil
}

// storyNewest is true for an installation i that is the most recently
// activated active one for its (token_hash, environment); a reinstall leaves
// two active rows with one APNs token and only the newest may get story pushes.
const storyNewest = `NOT EXISTS (SELECT 1 FROM push_installations o WHERE o.state='active' AND o.token_hash=i.token_hash AND o.environment=i.environment AND o.installation_id<>i.installation_id
  AND (coalesce(o.activated_at,'-infinity'::timestamptz),o.installation_id)>(coalesce(i.activated_at,'-infinity'::timestamptz),i.installation_id))`

// storyRoots selects the roots of the story whose effective key is $2 in
// revision $1: the root mapped to that key, or the key itself when it is an
// unmapped root.
const storyRoots = `SELECT story_id FROM story_keys WHERE revision=$1 AND key=$2
 UNION ALL SELECT $2::bigint WHERE NOT EXISTS (SELECT 1 FROM story_keys WHERE revision=$1 AND story_id=$2)`

// storyVisible is the site's visibility rule for an assignment s of article a.
// $4 is the installation locale.
const storyVisible = `a.processing_state='completed' AND a.is_advertisement IS NOT TRUE AND nullif(trim(a.title),'') IS NOT NULL
 AND NOT EXISTS(SELECT 1 FROM story_exclusions h WHERE h.revision=s.revision AND h.story_id=s.story_id)
 AND ($4::text<>'sr-Latn' OR EXISTS (SELECT 1 FROM article_localizations l WHERE l.article_id=a.id AND l.locale='sr-Latn' AND l.status='completed' AND NULLIF(btrim(l.title),'') IS NOT NULL AND NULLIF(btrim(l.summary),'') IS NOT NULL))`

const storyNewAssignments = `WITH roots AS (` + storyRoots + `), m AS (
 SELECT s.seq,(` + storyVisible + `) AS visible
 FROM story_assignments s JOIN articles a ON a.id=s.article_id
 WHERE s.revision=$1 AND s.story_id IN (SELECT story_id FROM roots) AND s.seq>$3)
SELECT count(*) FILTER (WHERE visible),coalesce(max(seq),0) FROM m`

// scanFollow handles one follow in its own transaction.
func (s *Service) scanFollow(ctx context.Context, f storyFollow) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return ErrUnavailable
	}
	defer tx.Rollback(ctx)
	// Same lock order as fanout, claim and lifecycle changes.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(1649258121,728442)`); err != nil {
		return ErrUnavailable
	}
	var revision string
	if err = tx.QueryRow(ctx, `SELECT revision FROM story_editions WHERE active AND published`).Scan(&revision); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return ErrUnavailable
	}
	var (
		followRev    *string
		seq          int64
		locale, env  string
		version      int64
		tokenHash    []byte
		storyEnabled bool
	)
	err = tx.QueryRow(ctx, `SELECT f.revision,f.seq,i.locale,i.environment,i.subscription_version,i.token_hash,c.story_enabled
 FROM push_story_follows f JOIN push_installations i ON i.installation_id=f.installation_id AND i.state='active' CROSS JOIN push_cutover c
 WHERE f.installation_id=$1 AND f.key=$2 AND c.id=1 AND (f.notified_at IS NULL OR f.notified_at<now()-interval '`+storyNotifyPerHour+`')
 AND `+storyNewest+`
 FOR UPDATE OF f SKIP LOCKED`, f.installationID, f.key).Scan(&followRev, &seq, &locale, &env, &version, &tokenHash, &storyEnabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return ErrUnavailable
	}
	if !storyEnabled {
		return nil
	}
	key := f.key
	// A key retired by a rebuild leads to a live key in the active edition.
	var live int64
	err = tx.QueryRow(ctx, `SELECT key FROM story_key_aliases WHERE alias=$1 AND revision=$2`, key, revision).Scan(&live)
	switch {
	case err == nil:
		var exists bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM push_story_follows WHERE installation_id=$1 AND key=$2)`, f.installationID, live).Scan(&exists); err != nil {
			return ErrUnavailable
		}
		if exists {
			_, err = tx.Exec(ctx, `DELETE FROM push_story_follows WHERE installation_id=$1 AND key=$2`, f.installationID, key)
		} else {
			_, err = tx.Exec(ctx, `UPDATE push_story_follows SET key=$3 WHERE installation_id=$1 AND key=$2`, f.installationID, key, live)
			key = live
		}
		if err != nil {
			return ErrUnavailable
		}
		if exists {
			if tx.Commit(ctx) != nil {
				return ErrUnavailable
			}
			return nil
		}
	case errors.Is(err, pgx.ErrNoRows):
	default:
		return ErrUnavailable
	}
	if followRev == nil || *followRev != revision {
		// A rebuilt edition never causes a push: carry the watermark over.
		if _, err = tx.Exec(ctx, `UPDATE push_story_follows SET revision=$3,seq=(SELECT coalesce(max(seq),0) FROM story_assignments WHERE revision=$3) WHERE installation_id=$1 AND key=$2`, f.installationID, key, revision); err != nil {
			return ErrUnavailable
		}
		if tx.Commit(ctx) != nil {
			return ErrUnavailable
		}
		return nil
	}
	var count int
	var maxSeq int64
	if err = tx.QueryRow(ctx, storyNewAssignments, revision, key, seq, locale).Scan(&count, &maxSeq); err != nil {
		return ErrUnavailable
	}
	if count == 0 {
		if rewritten := key != f.key; rewritten {
			if tx.Commit(ctx) != nil {
				return ErrUnavailable
			}
		}
		return nil
	}
	// The cap is per APNs token, not per installation: a reinstall must not reset it.
	var recent int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM push_deliveries WHERE token_hash=$1 AND environment=$2 AND kind='story' AND created_at>now()-interval '24 hours'`, tokenHash, env).Scan(&recent); err != nil {
		return ErrUnavailable
	}
	if recent >= storyDailyCap {
		// Watermark stays: the news arrive in one push once the day rolls over.
		if key != f.key {
			if tx.Commit(ctx) != nil {
				return ErrUnavailable
			}
		}
		return nil
	}
	if _, err = tx.Exec(ctx, `INSERT INTO push_deliveries(installation_id,subscription_version,locale,token_hash,environment,kind,state,expires_at,apns_id,story_key,story_count)
 VALUES($1,$2,$3,$4,$5,'story','pending',clock_timestamp()+$6::interval,gen_random_uuid(),$7,$8)`, f.installationID, version, locale, tokenHash, env, fmt.Sprintf("%d seconds", int(storyDeliveryTTL.Seconds())), key, count); err != nil {
		return ErrUnavailable
	}
	// The watermark jumps to the newest assignment, visible or not, on purpose:
	// an item that becomes visible (e.g. translated) later than a newer visible
	// one is never announced. That loses a push but can never spam.
	if _, err = tx.Exec(ctx, `UPDATE push_story_follows SET seq=$3,notified_at=clock_timestamp(),last_activity_at=clock_timestamp() WHERE installation_id=$1 AND key=$2`, f.installationID, key, maxSeq); err != nil {
		return ErrUnavailable
	}
	if tx.Commit(ctx) != nil {
		return ErrUnavailable
	}
	return nil
}

// storyPayload builds the APNs payload at send time. found is false when the
// story, its name or its news are gone; the caller then rejects the delivery.
func (s *Service) storyPayload(ctx context.Context, d delivery) (payload []byte, collapse string, found bool, err error) {
	var revision string
	if err = s.Pool.QueryRow(ctx, `SELECT revision FROM story_editions WHERE active AND published`).Scan(&revision); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, "", false, nil
		}
		return nil, "", false, err
	}
	title := ""
	err = s.Pool.QueryRow(ctx, `SELECT name FROM story_names WHERE key=$1 AND locale=$2`, d.StoryKey, d.Locale).Scan(&title)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, "", false, err
	}
	if title == "" && d.Locale == "sr-Latn" {
		// Never the Russian articles.title: the earliest member with a ready translation.
		err = s.Pool.QueryRow(ctx, `WITH roots AS (`+storyRoots+`)
 SELECT coalesce(nullif(trim((SELECT l.title FROM article_localizations l WHERE l.article_id=a.id AND l.locale='sr-Latn' AND l.status='completed')),''),'')
 FROM story_assignments s JOIN articles a ON a.id=s.article_id
 WHERE s.revision=$1 AND s.story_id IN (SELECT story_id FROM roots) AND s.seq>=$3::bigint AND `+storyVisible+`
 ORDER BY s.seq LIMIT 1`, revision, d.StoryKey, int64(0), d.Locale).Scan(&title)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, "", false, err
		}
	} else if title == "" {
		err = s.Pool.QueryRow(ctx, `WITH roots AS (`+storyRoots+`)
 SELECT coalesce(nullif(trim(a.title),''),'')
 FROM story_assignments s JOIN articles a ON a.id=s.article_id
 WHERE s.revision=$1 AND s.story_id IN (SELECT story_id FROM roots) AND s.article_id=s.story_id`, revision, d.StoryKey).Scan(&title)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, "", false, err
		}
	}
	if title == "" {
		return nil, "", false, nil
	}
	var latest string
	err = s.Pool.QueryRow(ctx, `WITH roots AS (`+storyRoots+`)
 SELECT coalesce(CASE WHEN $4::text='sr-Latn' THEN (SELECT l.title FROM article_localizations l WHERE l.article_id=a.id AND l.locale='sr-Latn' AND l.status='completed') ELSE a.title END,'')
 FROM story_assignments s JOIN articles a ON a.id=s.article_id
 WHERE s.revision=$1 AND s.story_id IN (SELECT story_id FROM roots) AND s.seq>=$3::bigint AND `+storyVisible+`
 ORDER BY s.seq DESC LIMIT 1`, revision, d.StoryKey, int64(0), d.Locale).Scan(&latest)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", false, nil
	}
	if err != nil {
		return nil, "", false, err
	}
	body := storyBody(d.Locale, d.StoryCount, trimSpace(latest))
	key := strconv.FormatInt(d.StoryKey, 10)
	payload, err = json.Marshal(map[string]any{
		"aps":     map[string]any{"alert": map[string]string{"title": title, "body": body}, "sound": "default", "thread-id": "story-" + key},
		"type":    "story_update",
		"version": 1,
		"key":     d.StoryKey,
		"locale":  d.Locale,
	})
	if err != nil {
		return nil, "", false, err
	}
	return payload, "story-" + key + "-" + d.Locale, true, nil
}

func trimSpace(s string) string {
	r := []rune(s)
	i, j := 0, len(r)
	for i < j && (r[i] == ' ' || r[i] == '\t' || r[i] == '\n' || r[i] == '\r') {
		i++
	}
	for j > i && (r[j-1] == ' ' || r[j-1] == '\t' || r[j-1] == '\n' || r[j-1] == '\r') {
		j--
	}
	return string(r[i:j])
}

// storyBody composes the notification body for count new items.
func storyBody(locale string, count int, latest string) string {
	body := latest
	if count > 1 {
		if locale == "sr-Latn" {
			body = fmt.Sprintf("+%d vesti · %s", count, latest)
		} else {
			body = fmt.Sprintf("+%d %s · %s", count, russianNews(count), latest)
		}
	}
	return truncateRunes(body, storyBodyMaxRunes)
}

// russianNews returns the form of "новость" agreeing with n.
func russianNews(n int) string {
	if n < 0 {
		n = -n
	}
	switch {
	case n%100 >= 11 && n%100 <= 14:
		return "новостей"
	case n%10 == 1:
		return "новость"
	case n%10 >= 2 && n%10 <= 4:
		return "новости"
	}
	return "новостей"
}

// truncateRunes cuts on a rune boundary and marks the cut with an ellipsis,
// keeping the result within max runes.
func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}
