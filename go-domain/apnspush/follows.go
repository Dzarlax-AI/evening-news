package apnspush

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// MaxFollows is the per-installation limit of followed stories.
const MaxFollows = 200

var ErrNotFound = errors.New("push story not found")

// Follow traffic is bursty (a full list sync is one request per story), so it
// has its own IP bucket and a higher cap than registration traffic.
const storyIPCap = 600
const storyInstallationCap = 600

func (s *Service) admitStories(ctx context.Context, id, ip string) error {
	return s.admitNS(ctx, ip, "story-ip", storyIPCap, rateLimit{digestKey("story-installation", []byte(id)), storyInstallationCap, time.Hour})
}

// lockInstallation authenticates the capability and row-locks the installation.
// Unknown ids and wrong capabilities are indistinguishable.
// With lock false it only reads (no advisory lock, no row lock).
func (s *Service) lockInstallation(ctx context.Context, tx pgx.Tx, id string, capHash []byte, lock bool) (state string, err error) {
	if lock {
		// Same order as Register, Delete, fanout and the story scan: the global
		// advisory lock first, then the installation row.
		if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(1649258121,728442)`); err != nil {
			return "", ErrUnavailable
		}
	}
	query := `SELECT capability_hash,state FROM push_installations WHERE installation_id=$1`
	if lock {
		query += ` FOR UPDATE`
	}
	var stored []byte
	err = tx.QueryRow(ctx, query, id).Scan(&stored, &state)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrUnauthorized
	}
	if err != nil {
		return "", ErrUnavailable
	}
	if subtleConstant(stored, capHash) != 1 {
		return "", ErrUnauthorized
	}
	return state, nil
}

// storyKeyIsLive reports whether $2 is a live key of revision $1.
const storyKeyIsLive = `SELECT EXISTS(SELECT 1 FROM story_keys k WHERE k.revision=$1 AND k.key=$2)
 OR EXISTS(SELECT 1 FROM story_assignments a WHERE a.revision=$1 AND a.story_id=$2 AND a.article_id=a.story_id
  AND NOT EXISTS(SELECT 1 FROM story_keys k WHERE k.revision=a.revision AND k.story_id=a.story_id))`

// equivalentKeys is {request, live} plus the aliases of the live key in revision.
func equivalentKeys(ctx context.Context, tx pgx.Tx, revision string, request, live int64) ([]int64, error) {
	set := map[int64]bool{request: true, live: true}
	rows, err := tx.Query(ctx, `SELECT alias FROM story_key_aliases WHERE revision=$1 AND key=$2`, revision, live)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer rows.Close()
	for rows.Next() {
		var a int64
		if rows.Scan(&a) != nil {
			return nil, ErrUnavailable
		}
		set[a] = true
	}
	if rows.Err() != nil {
		return nil, ErrUnavailable
	}
	rows.Close()
	out := make([]int64, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	return out, nil
}

// rewriteAliasFollows turns the installation's follows on alias keys into one
// follow on the live key, keeping the watermark; a row for the live key wins.
func rewriteAliasFollows(ctx context.Context, tx pgx.Tx, id string, live int64, equiv []int64) error {
	var liveExists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM push_story_follows WHERE installation_id=$1 AND key=$2)`, id, live).Scan(&liveExists); err != nil {
		return ErrUnavailable
	}
	if !liveExists {
		var alias int64
		err := tx.QueryRow(ctx, `SELECT key FROM push_story_follows WHERE installation_id=$1 AND key=ANY($2) AND key<>$3 ORDER BY key LIMIT 1`, id, equiv, live).Scan(&alias)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return ErrUnavailable
		}
		if _, err = tx.Exec(ctx, `UPDATE push_story_follows SET key=$3 WHERE installation_id=$1 AND key=$2`, id, alias, live); err != nil {
			return ErrUnavailable
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM push_story_follows WHERE installation_id=$1 AND key=ANY($2) AND key<>$3`, id, equiv, live); err != nil {
		return ErrUnavailable
	}
	return nil
}

func (s *Service) beginFollow(ctx context.Context, id, capability, ip string) (pgx.Tx, []byte, error) {
	if !s.valid() || !installationID.MatchString(id) {
		return nil, nil, ErrRequest
	}
	capHash, ok := capabilityHash(capability)
	if !ok {
		return nil, nil, ErrUnauthorized
	}
	if err := s.admitStories(ctx, id, ip); err != nil {
		return nil, nil, err
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return nil, nil, ErrUnavailable
	}
	return tx, capHash, nil
}

// Follow subscribes the installation to a story and returns the live key.
func (s *Service) Follow(ctx context.Context, id, capability, ip string, key int64) (int64, error) {
	if key <= 0 {
		return 0, ErrRequest
	}
	tx, capHash, err := s.beginFollow(ctx, id, capability, ip)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	state, err := s.lockInstallation(ctx, tx, id, capHash, true)
	if err != nil {
		return 0, err
	}
	if state == "disabled" {
		return 0, ErrConflict
	}
	var revision string
	err = tx.QueryRow(ctx, `SELECT revision FROM story_editions WHERE active AND published`).Scan(&revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, ErrUnavailable
	}
	var live bool
	err = tx.QueryRow(ctx, storyKeyIsLive, revision, key).Scan(&live)
	if err != nil {
		return 0, ErrUnavailable
	}
	liveKey := key
	if !live {
		err = tx.QueryRow(ctx, `SELECT key FROM story_key_aliases WHERE alias=$1 AND revision=$2`, key, revision).Scan(&liveKey)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, ErrNotFound
		}
		if err != nil {
			return 0, ErrUnavailable
		}
	}
	equiv, err := equivalentKeys(ctx, tx, revision, key, liveKey)
	if err != nil {
		return 0, err
	}
	// A stored alias follow becomes the live one (keeping its watermark) before
	// the limit check, so re-following at the limit succeeds.
	if err = rewriteAliasFollows(ctx, tx, id, liveKey, equiv); err != nil {
		return 0, err
	}
	var exists bool
	var count int
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM push_story_follows WHERE installation_id=$1 AND key=$2),(SELECT count(*) FROM push_story_follows WHERE installation_id=$1)`, id, liveKey).Scan(&exists, &count); err != nil {
		return 0, ErrUnavailable
	}
	if !exists && count >= MaxFollows {
		return 0, ErrConflict
	}
	_, err = tx.Exec(ctx, `INSERT INTO push_story_follows(installation_id,key,revision,seq,last_activity_at)
 VALUES($1,$2,$3,(SELECT coalesce(max(seq),0) FROM story_assignments WHERE revision=$3),$4)
 ON CONFLICT(installation_id,key) DO UPDATE SET last_activity_at=EXCLUDED.last_activity_at`, id, liveKey, revision, s.now())
	if err != nil {
		return 0, ErrUnavailable
	}
	if tx.Commit(ctx) != nil {
		return 0, ErrUnavailable
	}
	return liveKey, nil
}

// Unfollow removes a follow by live key or by an alias of the active edition.
func (s *Service) Unfollow(ctx context.Context, id, capability, ip string, key int64) error {
	if key <= 0 {
		return ErrRequest
	}
	tx, capHash, err := s.beginFollow(ctx, id, capability, ip)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = s.lockInstallation(ctx, tx, id, capHash, true); err != nil {
		return err
	}
	equiv := []int64{key}
	var revision string
	err = tx.QueryRow(ctx, `SELECT revision FROM story_editions WHERE active AND published`).Scan(&revision)
	switch {
	case err == nil:
		liveKey := key
		var live bool
		if err = tx.QueryRow(ctx, storyKeyIsLive, revision, key).Scan(&live); err != nil {
			return ErrUnavailable
		}
		if !live {
			err = tx.QueryRow(ctx, `SELECT key FROM story_key_aliases WHERE alias=$1 AND revision=$2`, key, revision).Scan(&liveKey)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return ErrUnavailable
			}
		}
		if equiv, err = equivalentKeys(ctx, tx, revision, key, liveKey); err != nil {
			return err
		}
	case errors.Is(err, pgx.ErrNoRows):
	default:
		return ErrUnavailable
	}
	if _, err = tx.Exec(ctx, `DELETE FROM push_story_follows WHERE installation_id=$1 AND key=ANY($2)`, id, equiv); err != nil {
		return ErrUnavailable
	}
	// Queued story pushes of this installation for the story are cancelled too.
	if _, err = tx.Exec(ctx, `UPDATE push_deliveries SET state='cancelled',updated_at=$3 WHERE installation_id=$1 AND kind='story' AND state IN ('pending','retry_wait') AND story_key=ANY($2)`, id, equiv, s.now()); err != nil {
		return ErrUnavailable
	}
	if tx.Commit(ctx) != nil {
		return ErrUnavailable
	}
	return nil
}

// Follows lists followed keys in ascending order.
func (s *Service) Follows(ctx context.Context, id, capability, ip string) ([]int64, error) {
	tx, capHash, err := s.beginFollow(ctx, id, capability, ip)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if _, err = s.lockInstallation(ctx, tx, id, capHash, false); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT key FROM push_story_follows WHERE installation_id=$1 ORDER BY key`, id)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer rows.Close()
	keys := []int64{}
	for rows.Next() {
		var k int64
		if rows.Scan(&k) != nil {
			return nil, ErrUnavailable
		}
		keys = append(keys, k)
	}
	if rows.Err() != nil {
		return nil, ErrUnavailable
	}
	rows.Close()
	if tx.Commit(ctx) != nil {
		return nil, ErrUnavailable
	}
	return keys, nil
}
