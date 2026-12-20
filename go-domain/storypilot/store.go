package storypilot

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type pending struct {
	Count  int
	Since  time.Time
	Urgent bool
}
type snapshot struct {
	Topics  []Topic           `json:"topics"`
	Pending map[int64]pending `json:"pending"`
}

func Report(ctx context.Context, pool *pgxpool.Pool) (json.RawMessage, error) {
	var raw []byte
	err := pool.QueryRow(ctx, `SELECT json_build_object(
 'started_at',started_at,'ends_at',ends_at,'through',through_at,'processed',(select count(*) from story_pilot_inputs),
 'state',CASE WHEN stopped THEN 'stopped' WHEN clock_timestamp()>=ends_at THEN 'finished'
 WHEN reason<>'' THEN 'paused' ELSE 'running' END,
 'reason',reason,'calls',(SELECT count(*) FROM story_pilot_calls),
 'cost_usd',(SELECT COALESCE(sum(nano),0)/1000000000.0 FROM story_pilot_calls),
 'limit_usd',1,'topics',snapshot->'topics') from story_pilot WHERE singleton`).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return json.RawMessage(`{"state":"off","limit_usd":1,"processed":0,"calls":0,"cost_usd":0,"topics":[]}`), nil
	}
	return raw, err
}
