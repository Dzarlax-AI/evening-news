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
	storyScanInterval    = time.Minute
	storyScanBatch       = 200
	storyDailyCap        = 6
	storyDeliveryTTL     = 6 * time.Hour
	storyBodyMaxRunes    = 180
	storyTitleMaxRunes   = 120
	storyPayloadMaxBytes = 4096
	storyNotifyPerHour   = "1 hour"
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
 WHERE i.provider=$4 AND (f.notified_at IS NULL OR f.notified_at<now()-interval '`+storyNotifyPerHour+`')
 AND `+storyNewest+`
 AND ($1::uuid IS NULL OR (f.installation_id,f.key)>($1::uuid,$2::bigint))
 ORDER BY f.installation_id,f.key LIMIT $3`, cursor, cursorKey, storyScanBatch, s.Provider())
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
// activated active one for its (provider, token_hash, environment); a reinstall leaves
// two active rows with one provider token and only the newest may get story pushes.
const storyNewest = `NOT EXISTS (SELECT 1 FROM push_installations o WHERE o.state='active' AND o.provider=i.provider AND o.token_hash=i.token_hash AND o.environment=i.environment AND o.installation_id<>i.installation_id
  AND (coalesce(o.activated_at,'-infinity'::timestamptz),o.installation_id)>(coalesce(i.activated_at,'-infinity'::timestamptz),i.installation_id))`

// storyRoots selects the roots of the story whose effective key is $2 in
// revision $1: the root mapped to that key, or the key itself when it is an
// unmapped root.
const storyRoots = `SELECT story_id FROM story_keys WHERE revision=$1 AND key=$2
 UNION ALL SELECT $2::bigint WHERE NOT EXISTS (SELECT 1 FROM story_keys WHERE revision=$1 AND story_id=$2)
 AND NOT EXISTS (SELECT 1 FROM story_keys WHERE revision=$1 AND key=$2)`

// storyVisibleBase is the site's visibility rule for an assignment s of
// article a without the Serbian translation requirement.
const storyVisibleBase = `a.processing_state='completed' AND a.is_advertisement IS NOT TRUE AND nullif(trim(a.title),'') IS NOT NULL
 AND NOT EXISTS(SELECT 1 FROM story_exclusions h WHERE h.revision=s.revision AND h.story_id=s.story_id)`

const storyTranslated = `EXISTS (SELECT 1 FROM article_localizations l WHERE l.article_id=a.id AND l.locale='sr-Latn' AND l.status='completed' AND NULLIF(btrim(l.title),'') IS NOT NULL AND NULLIF(btrim(l.summary),'') IS NOT NULL)`

// storyVisible is the full rule; $4 is the installation locale.
const storyVisible = storyVisibleBase + ` AND ($4::text<>'sr-Latn' OR ` + storyTranslated + `)`

// storyPendingGap marks an assignment that is invisible only because its
// Serbian translation is not ready yet and that became ready less than
// two hours ago.
const storyPendingGap = `$4::text='sr-Latn' AND s.ready_at>now()-interval '2 hours' AND ` + storyVisibleBase + ` AND NOT ` + storyTranslated

// storyNewAssignments counts visible items before the first pending gap and
// returns the highest seq before it; later items wait for the next scan.
const storyNewAssignments = `WITH roots AS (` + storyRoots + `), m AS (
 SELECT s.seq,(` + storyVisible + `) AS visible,(` + storyPendingGap + `) AS gap
 FROM story_assignments s JOIN articles a ON a.id=s.article_id
 WHERE s.revision=$1 AND s.story_id IN (SELECT story_id FROM roots) AND s.seq>$3),
g AS (SELECT coalesce(min(seq),9223372036854775807) AS first_gap FROM m WHERE gap)
SELECT count(*) FILTER (WHERE visible AND seq<g.first_gap),coalesce(max(seq) FILTER (WHERE seq<g.first_gap),0) FROM m,g`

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
 WHERE f.installation_id=$1 AND f.key=$2 AND c.id=1 AND i.provider=$3 AND (CASE WHEN i.provider='fcm' THEN c.fcm_enabled ELSE c.sender_enabled END) AND (f.notified_at IS NULL OR f.notified_at<now()-interval '`+storyNotifyPerHour+`')
 AND `+storyNewest+`
 FOR UPDATE OF f SKIP LOCKED`, f.installationID, f.key, s.Provider()).Scan(&followRev, &seq, &locale, &env, &version, &tokenHash, &storyEnabled)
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
	// An unfollow and re-follow must not bypass the hourly cooldown: the last
	// story push for this token and story counts, whoever the installation was.
	var cooling bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM push_deliveries WHERE token_hash=$1 AND environment=$2 AND kind='story' AND story_key=$3 AND provider=$4 AND created_at>now()-interval '`+storyNotifyPerHour+`')`, tokenHash, env, key, s.Provider()).Scan(&cooling); err != nil {
		return ErrUnavailable
	}
	if cooling {
		if key != f.key {
			if tx.Commit(ctx) != nil {
				return ErrUnavailable
			}
		}
		return nil
	}
	// The cap is per provider token, not per installation: a reinstall must not reset it.
	var recent int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM push_deliveries WHERE token_hash=$1 AND environment=$2 AND kind='story' AND provider=$3 AND created_at>now()-interval '24 hours'`, tokenHash, env, s.Provider()).Scan(&recent); err != nil {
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
	if _, err = tx.Exec(ctx, `INSERT INTO push_deliveries(installation_id,subscription_version,locale,token_hash,environment,kind,state,expires_at,apns_id,story_key,story_count,provider)
 VALUES($1,$2,$3,$4,$5,'story','pending',clock_timestamp()+$6::interval,gen_random_uuid(),$7,$8,$9)`, f.installationID, version, locale, tokenHash, env, fmt.Sprintf("%d seconds", int(storyDeliveryTTL.Seconds())), key, count, s.Provider()); err != nil {
		return ErrUnavailable
	}
	// The watermark moves to the newest assignment before the first pending
	// Serbian translation gap (see storyNewAssignments), visible or not. Items
	// after such a gap wait for the next scan, so an out-of-order translation is
	// announced and nothing is counted twice. A gap older than two hours stops
	// blocking; items still untranslated by then are skipped.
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
	// A key retired by a rebuild since the delivery was queued leads to the live key.
	liveKey := d.StoryKey
	var aliased int64
	switch err = s.Pool.QueryRow(ctx, `SELECT key FROM story_key_aliases WHERE alias=$1 AND revision=$2`, d.StoryKey, revision).Scan(&aliased); {
	case err == nil:
		liveKey = aliased
	case errors.Is(err, pgx.ErrNoRows):
	default:
		return nil, "", false, err
	}
	title := ""
	err = s.Pool.QueryRow(ctx, `SELECT name FROM story_names WHERE key=$1 AND locale=$2`, liveKey, d.Locale).Scan(&title)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, "", false, err
	}
	if title == "" && d.Locale == "sr-Latn" {
		// Never the Russian articles.title: the earliest member with a ready translation.
		err = s.Pool.QueryRow(ctx, `WITH roots AS (`+storyRoots+`)
 SELECT coalesce(nullif(trim((SELECT l.title FROM article_localizations l WHERE l.article_id=a.id AND l.locale='sr-Latn' AND l.status='completed')),''),'')
 FROM story_assignments s JOIN articles a ON a.id=s.article_id
 WHERE s.revision=$1 AND s.story_id IN (SELECT story_id FROM roots) AND s.seq>=$3::bigint AND `+storyVisible+`
 ORDER BY s.seq LIMIT 1`, revision, liveKey, int64(0), d.Locale).Scan(&title)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, "", false, err
		}
	} else if title == "" {
		err = s.Pool.QueryRow(ctx, `WITH roots AS (`+storyRoots+`)
 SELECT coalesce(nullif(trim(a.title),''),'')
 FROM story_assignments s JOIN articles a ON a.id=s.article_id
 WHERE s.revision=$1 AND s.story_id IN (SELECT story_id FROM roots) AND s.article_id=s.story_id`, revision, liveKey).Scan(&title)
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
 ORDER BY s.seq DESC LIMIT 1`, revision, liveKey, int64(0), d.Locale).Scan(&latest)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", false, nil
	}
	if err != nil {
		return nil, "", false, err
	}
	body := storyBody(d.Locale, d.StoryCount, trimSpace(latest))
	payload, err = buildStoryPayload(truncateRunes(title, storyTitleMaxRunes), body, liveKey, d.Locale)
	if err != nil {
		return nil, "", false, err
	}
	return payload, "story-" + strconv.FormatInt(liveKey, 10) + "-" + d.Locale, true, nil
}

// buildStoryPayload marshals the payload and shortens the body until it fits
// the APNs limit; it always fits with an empty body.
func buildStoryPayload(title, body string, key int64, locale string) ([]byte, error) {
	for {
		payload, err := json.Marshal(map[string]any{
			"aps":     map[string]any{"alert": map[string]string{"title": title, "body": body}, "sound": "default", "thread-id": "story-" + strconv.FormatInt(key, 10)},
			"type":    "story_update",
			"version": 1,
			"key":     key,
			"locale":  locale,
		})
		if err != nil || len(payload) <= storyPayloadMaxBytes || body == "" {
			return payload, err
		}
		if n := len([]rune(body)) / 2; n > 0 {
			body = truncateRunes(body, n)
		} else {
			body = ""
		}
	}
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
