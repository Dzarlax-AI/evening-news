package storynames

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-domain/storypilot"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// A story is unnamed when it lacks either locale. A named story is renamed only
// after it grew (3 more members, or 1.5x) and the last naming is over 6 hours old.
const candidatesSQL = `WITH stories AS (
 SELECT a.story_id, coalesce(k.key, a.story_id) AS key, count(*)::int AS members, max(a.ready_at) AS latest
 FROM story_assignments a
 LEFT JOIN story_keys k ON k.revision=$1 AND k.story_id=a.story_id
 WHERE a.revision=$1 GROUP BY a.story_id, k.key
 HAVING count(*) >= 2)
SELECT s.story_id, s.key, s.members FROM stories s
LEFT JOIN LATERAL (SELECT count(*) AS locales, min(basis) AS basis, min(named_at) AS named_at
 FROM story_names n WHERE n.key=s.key) nm ON true
WHERE NOT EXISTS (SELECT 1 FROM story_exclusions x WHERE x.revision=$1 AND x.story_id=s.story_id)
 AND (nm.locales < 2
  OR (nm.named_at < now() - interval '6 hours' AND (s.members - nm.basis >= 3 OR s.members::numeric >= 1.5 * nm.basis)))
ORDER BY s.latest DESC, s.story_id DESC LIMIT $2`

const membersSQL = `(SELECT a.article_id, a.seq, a.ready_at, ar.title,
  (SELECT l.title FROM article_localizations l WHERE l.article_id=a.article_id AND l.locale='sr-Latn' AND l.status='completed')
 FROM story_assignments a JOIN articles ar ON ar.id=a.article_id
 WHERE a.revision=$1 AND a.story_id=$2 ORDER BY a.seq LIMIT 1)
UNION
(SELECT a.article_id, a.seq, a.ready_at, ar.title,
  (SELECT l.title FROM article_localizations l WHERE l.article_id=a.article_id AND l.locale='sr-Latn' AND l.status='completed')
 FROM story_assignments a JOIN articles ar ON ar.id=a.article_id
 WHERE a.revision=$1 AND a.story_id=$2 ORDER BY a.ready_at DESC, a.seq DESC LIMIT $3)`

const saveSQL = `INSERT INTO story_names(key,locale,name,basis,named_at) VALUES($1,$2,$3,$4,now())
 ON CONFLICT (key,locale) DO UPDATE SET name=excluded.name,basis=excluded.basis,named_at=excluded.named_at`

type pgStore struct{ pool *pgxpool.Pool }

func (s *pgStore) Active(ctx context.Context) (string, error) {
	var rev string
	err := s.pool.QueryRow(ctx, `SELECT revision FROM story_editions WHERE active`).Scan(&rev)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return rev, err
}

func (s *pgStore) Candidates(ctx context.Context, revision string, limit int) ([]candidate, error) {
	rows, err := s.pool.Query(ctx, candidatesSQL, revision, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.ID, &c.Key, &c.Count); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *pgStore) Input(ctx context.Context, revision string, c candidate) (storyInput, error) {
	rows, err := s.pool.Query(ctx, membersSQL, revision, c.ID, latestTitles)
	if err != nil {
		return storyInput{}, err
	}
	defer rows.Close()
	type member struct {
		id, seq int64
		at      time.Time
		t       title
	}
	var members []member
	for rows.Next() {
		var m member
		var ru string
		var sr *string
		if err := rows.Scan(&m.id, &m.seq, &m.at, &ru, &sr); err != nil {
			return storyInput{}, err
		}
		ru, _ = storypilot.LibraryInput(ru, "")
		m.t = title{At: m.at.UTC().Format("2006-01-02 15:04"), Ru: ru}
		if sr != nil && *sr != "" {
			v, _ := storypilot.LibraryInput(*sr, "")
			m.t.Sr = &v
		}
		members = append(members, m)
	}
	if err := rows.Err(); err != nil {
		return storyInput{}, err
	}
	if len(members) == 0 {
		return storyInput{}, errors.New("story has no members")
	}
	sort.Slice(members, func(i, j int) bool {
		if !members[i].at.Equal(members[j].at) {
			return members[i].at.Before(members[j].at)
		}
		return members[i].seq < members[j].seq
	})
	in := storyInput{Members: c.Count}
	for _, m := range members {
		if m.id == c.ID {
			in.First = m.t
		} else {
			in.Latest = append(in.Latest, m.t)
		}
	}
	if in.First.Ru == "" { // the root is not among the loaded rows
		return storyInput{}, errors.New("story root unavailable")
	}
	return in, nil
}

func (s *pgStore) Save(ctx context.Context, revision string, c candidate, ru, sr string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for _, v := range [][2]string{{"ru", ru}, {"sr-Latn", sr}} {
		if _, err := tx.Exec(ctx, saveSQL, c.Key, v[0], v[1], c.Count); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
