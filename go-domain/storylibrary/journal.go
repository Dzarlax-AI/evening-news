package storylibrary

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-domain/storypilot"
	"github.com/jackc/pgx/v5"
)

var errConfig = errors.New("library profile unavailable")

type journal struct {
	*run
	key func(context.Context) (string, error)
}
type receipt struct {
	Digest  string          `json:"digest"`
	Invalid bool            `json:"invalid"`
	Value   json.RawMessage `json:"value,omitempty"`
}

// Keep the hold unresolved until the typed response and the price can be
// written together. Do not retain provider metadata, reasoning or prompts.
func (j *journal) record(ctx context.Context, input, out any, send func(*storypilot.Provider) error) error {
	request, err := json.Marshal(input)
	if err != nil {
		return err
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(request))
	var raw []byte
	var unknown bool
	err = j.pool.QueryRow(ctx, `SELECT result,unknown FROM story_library_calls WHERE run_id=$1 AND operation=$2 AND NOT rejected AND (NOT unknown OR NOT (`+unresolved+`))`, j.id, j.op).Scan(&raw, &unknown)
	if err == nil {
		if unknown {
			return j.review()
		}
		var saved receipt
		if json.Unmarshal(raw, &saved) != nil || saved.Digest != digest {
			return errPrior
		}
		if saved.Invalid {
			return storypilot.LibraryFormatError()
		}
		if json.Unmarshal(saved.Value, out) != nil {
			return errPrior
		}
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	var id, cost, in, output int64
	p := &storypilot.Provider{Key: j.key, Reserve: j.reserve, Uncertain: j.uncertain, Finish: func(settle context.Context, i, n, a, b int64, unknown bool) error {
		if unknown || n == 0 {
			return j.finish(settle, i, n, a, b, unknown)
		}
		id, cost, in, output = i, n, a, b
		return nil
	}}
	err = send(p)
	if id == 0 {
		if storypilot.LibraryConfigError(err) {
			return errConfig
		}
		if err == nil {
			return errUnknown
		}
		return err
	}
	saved := receipt{Digest: digest, Invalid: err != nil}
	if err == nil {
		value, e := json.Marshal(out)
		if e != nil {
			return errUnknown
		}
		saved.Value = value
	}
	raw, e := json.Marshal(saved)
	if e != nil {
		return errUnknown
	}
	settle, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if e = j.settle(settle, id, cost, in, output, false, raw); e != nil {
		return e
	}
	return err
}

func (j *journal) embed(ctx context.Context, texts []string) ([][]float32, error) {
	var v [][]float32
	err := j.record(ctx, texts, &v, func(p *storypilot.Provider) error {
		var e error
		v, e = p.Embed(ctx, texts)
		return e
	})
	return v, err
}
func (j *journal) ask(ctx context.Context, instruction string, input any, schema map[string]any, out any, n int) error {
	return j.record(ctx, []any{instruction, input, schema, n}, out, func(p *storypilot.Provider) error {
		return p.Ask(ctx, instruction, input, schema, out, n)
	})
}

// Only closed, explicitly recoverable attempts may be skipped on restart.
const unresolved = "coalesce(failure_code,'') NOT IN ('timeout','lost_response','gateway','operator')"

func (j *journal) review() error {
	if strings.HasPrefix(j.op, "edit:") {
		return storypilot.LibraryFormatError()
	}
	return errReview
}

func (j *journal) uncertain(ctx context.Context, id int64, code string) error {
	tx, err := j.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = j.lock(ctx, tx); err != nil {
		return err
	}
	switch code {
	case "timeout", "lost_response", "gateway":
		if strings.HasPrefix(j.op, "vector:") {
			code = "vector"
			break
		}
		var count int
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM (SELECT unknown FROM story_library_calls WHERE run_id=$1 ORDER BY id DESC LIMIT 100) recent WHERE unknown`, j.id).Scan(&count); err != nil {
			return err
		}
		if count >= 3 {
			code = "burst"
		}
	case "usage":
	default:
		code = "blocked"
	}
	tag, err := tx.Exec(ctx, `UPDATE story_library_calls SET failure_code=$4 WHERE run_id=$1 AND operation=$2 AND id=$3 AND unknown AND failure_code IS NULL`, j.id, j.op, id, code)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errFence
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	switch code {
	case "burst":
		return errBurst
	case "timeout", "lost_response", "gateway":
		return j.review()
	default:
		return errUnknown
	}
}
