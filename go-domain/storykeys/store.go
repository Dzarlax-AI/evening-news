package storykeys

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// DB is satisfied by *pgxpool.Pool.
type DB interface {
	Begin(context.Context) (pgx.Tx, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// Load reads the old and new editions and everything ever used as a key or alias.
func Load(ctx context.Context, db DB, from, to string) (Input, error) {
	if from == to {
		return Input{}, errors.New("--from and --to must differ")
	}
	in := Input{OldKeys: map[int64]int64{}, Used: map[int64]bool{}, Aliases: map[int64]int64{}}
	var err error
	if in.Old, err = loadStories(ctx, db, from); err != nil {
		return in, err
	}
	if in.New, err = loadStories(ctx, db, to); err != nil {
		return in, err
	}
	for sid := range in.Old {
		in.OldKeys[sid] = sid
	}
	rows, err := db.Query(ctx, `SELECT story_id, key FROM story_keys WHERE revision=$1`, from)
	if err != nil {
		return in, err
	}
	for rows.Next() {
		var sid, key int64
		if err = rows.Scan(&sid, &key); err != nil {
			rows.Close()
			return in, err
		}
		if _, ok := in.Old[sid]; !ok {
			rows.Close()
			return in, fmt.Errorf("story key for unknown story %d", sid)
		}
		in.OldKeys[sid] = key
	}
	if err = rows.Err(); err != nil {
		return in, err
	}
	rows, err = db.Query(ctx, `SELECT key FROM story_keys UNION SELECT story_id FROM story_assignments
		UNION SELECT alias FROM story_key_aliases UNION SELECT key FROM story_key_aliases`)
	if err != nil {
		return in, err
	}
	for rows.Next() {
		var n int64
		if err = rows.Scan(&n); err != nil {
			rows.Close()
			return in, err
		}
		in.Used[n] = true
	}
	if err = rows.Err(); err != nil {
		return in, err
	}
	rows, err = db.Query(ctx, `SELECT alias, key FROM story_key_aliases`)
	if err != nil {
		return in, err
	}
	for rows.Next() {
		var a, k int64
		if err = rows.Scan(&a, &k); err != nil {
			rows.Close()
			return in, err
		}
		in.Aliases[a] = k
	}
	return in, rows.Err()
}

func loadStories(ctx context.Context, db DB, revision string) (Stories, error) {
	rows, err := db.Query(ctx, `SELECT story_id, article_id FROM story_assignments WHERE revision=$1 ORDER BY seq`, revision)
	if err != nil {
		return nil, err
	}
	out := Stories{}
	for rows.Next() {
		var sid, aid int64
		if err = rows.Scan(&sid, &aid); err != nil {
			rows.Close()
			return nil, err
		}
		out[sid] = append(out[sid], aid)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("edition %q has no assignments", revision)
	}
	return out, nil
}

// Apply writes the result for edition `to` in one transaction. Only keys that differ from the
// story_id are stored. It refuses an active edition or one that already has keys or aliases.
func Apply(ctx context.Context, db DB, to string, res Result) (err error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			tx.Rollback(ctx)
		}
	}()
	var active bool
	if err = tx.QueryRow(ctx, `SELECT active FROM story_editions WHERE revision=$1 FOR UPDATE`, to).Scan(&active); err != nil {
		return fmt.Errorf("edition %q: %w", to, err)
	}
	if active {
		return fmt.Errorf("edition %q is active", to)
	}
	var recorded int
	if err = tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM story_keys WHERE revision=$1)+(SELECT count(*) FROM story_key_aliases WHERE revision=$1)`, to).Scan(&recorded); err != nil {
		return err
	}
	if recorded > 0 {
		return fmt.Errorf("edition %q already has keys or aliases recorded", to)
	}
	for sid, key := range res.Keys {
		if key == sid {
			continue
		}
		if _, err = tx.Exec(ctx, `INSERT INTO story_keys(revision,story_id,key) VALUES($1,$2,$3)`, to, sid, key); err != nil {
			return fmt.Errorf("write story key: %w", err)
		}
	}
	for alias, key := range res.Aliases {
		if _, err = tx.Exec(ctx, `INSERT INTO story_key_aliases(alias,key,revision) VALUES($1,$2,$3)
			ON CONFLICT (alias) DO UPDATE SET key=EXCLUDED.key, revision=EXCLUDED.revision`, alias, key, to); err != nil {
			return fmt.Errorf("write story alias: %w", err)
		}
	}
	for alias, key := range res.Relinks {
		if _, err = tx.Exec(ctx, `UPDATE story_key_aliases SET key=$2, revision=$3 WHERE alias=$1`, alias, key, to); err != nil {
			return fmt.Errorf("relink story alias: %w", err)
		}
	}
	return tx.Commit(ctx)
}
