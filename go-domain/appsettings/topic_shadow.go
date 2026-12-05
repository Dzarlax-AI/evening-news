package appsettings

import (
	"context"
	"encoding/json"
	"errors"
	"math"

	"github.com/jackc/pgx/v5"
)

const topicShadowCadenceKey = "topic_shadow_cadence"

const DefaultTopicShadowIntervalMinutes = 15

type TopicShadowCadence struct {
	Revision        int64 `json:"revision"`
	IntervalMinutes int   `json:"interval_minutes"`
}

type TopicShadowCadenceUpdate struct {
	ExpectedRevision int64 `json:"expected_revision"`
	IntervalMinutes  int   `json:"interval_minutes"`
}

func (c TopicShadowCadenceUpdate) Validate() error {
	if c.ExpectedRevision < 0 || !validTopicShadowInterval(c.IntervalMinutes) {
		return ErrInvalid
	}
	return nil
}

func validTopicShadowInterval(minutes int) bool {
	return minutes >= 1 && minutes <= 120
}

func (s Store) TopicShadowCadence(ctx context.Context) (TopicShadowCadence, error) {
	if s.Pool == nil {
		return TopicShadowCadence{}, errors.New("settings unavailable")
	}
	return readTopicShadowCadence(ctx, s.Pool)
}

func readTopicShadowCadence(ctx context.Context, reader interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) (TopicShadowCadence, error) {
	var raw []byte
	err := reader.QueryRow(ctx, `SELECT value FROM settings WHERE key=$1`, topicShadowCadenceKey).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return TopicShadowCadence{IntervalMinutes: DefaultTopicShadowIntervalMinutes}, nil
	}
	if err != nil {
		return TopicShadowCadence{}, err
	}
	var cadence TopicShadowCadence
	if err = json.Unmarshal(raw, &cadence); err != nil || cadence.Revision <= 0 || !validTopicShadowInterval(cadence.IntervalMinutes) {
		return TopicShadowCadence{}, errors.New("stored topic shadow cadence is invalid")
	}
	return cadence, nil
}

func (s Store) UpdateTopicShadowCadence(ctx context.Context, update TopicShadowCadenceUpdate) (TopicShadowCadence, error) {
	if err := update.Validate(); err != nil {
		return TopicShadowCadence{}, err
	}
	if s.Pool == nil {
		return TopicShadowCadence{}, errors.New("settings unavailable")
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return TopicShadowCadence{}, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(1649258121,728443)`); err != nil {
		return TopicShadowCadence{}, err
	}
	current, err := readTopicShadowCadence(ctx, tx)
	if err != nil {
		return TopicShadowCadence{}, err
	}
	if current.Revision != update.ExpectedRevision {
		return TopicShadowCadence{}, ErrConflict
	}
	if current.Revision == math.MaxInt64 {
		return TopicShadowCadence{}, errors.New("topic shadow cadence revision exhausted")
	}
	next := TopicShadowCadence{Revision: current.Revision + 1, IntervalMinutes: update.IntervalMinutes}
	if _, err = tx.Exec(ctx, `INSERT INTO settings(key,value,updated_at)
		VALUES($1, jsonb_build_object('revision',$2::bigint,'interval_minutes',$3::int), now())
		ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`,
		topicShadowCadenceKey, next.Revision, next.IntervalMinutes); err != nil {
		return TopicShadowCadence{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return TopicShadowCadence{}, err
	}
	return next, nil
}
