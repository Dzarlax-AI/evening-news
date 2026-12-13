package main

import (
	"context"
	"errors"
	"github.com/Dzarlax-AI/evening-news/go-domain/authority"
	"github.com/Dzarlax-AI/evening-news/go-domain/credentialstore"
	"github.com/Dzarlax-AI/evening-news/go-domain/storypilot"
	"github.com/jackc/pgx/v5/pgxpool"
)

func runStoryPilot(ctx context.Context, pool *pgxpool.Pool, credentials *credentialstore.Store, guard *authority.Guard) {
	if credentials == nil || guard == nil {
		return
	}
	storypilot.Run(ctx, pool, guard.Check, func(ctx context.Context) (string, error) {
		var enabled bool
		if err := pool.QueryRow(ctx, `SELECT value->>'active_provider'='openai' AND value#>>'{profiles,openai,models,text}'='gpt-6-luna' FROM settings WHERE key='ai_settings'`).Scan(&enabled); err != nil || !enabled {
			return "", errors.New("inactive profile")
		}
		raw, meta, err := credentials.Resolve(ctx, "openai")
		defer clear(raw)
		if err != nil || !meta.Configured {
			return "", errors.New("unavailable profile")
		}
		return string(raw), nil
	})
}
