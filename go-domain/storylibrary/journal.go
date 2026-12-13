package storylibrary

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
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
	err = j.pool.QueryRow(ctx, `SELECT result FROM story_library_calls WHERE run_id=$1 AND operation=$2 AND NOT rejected AND NOT unknown`, j.id, j.op).Scan(&raw)
	if err == nil {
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
	p := &storypilot.Provider{Key: j.key, Reserve: j.reserve, Finish: func(settle context.Context, i, n, a, b int64, unknown bool) error {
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
