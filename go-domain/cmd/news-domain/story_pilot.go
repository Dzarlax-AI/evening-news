package main

import (
	"context"
	"errors"
	"github.com/Dzarlax-AI/evening-news/go-domain/airuntime"
	"github.com/Dzarlax-AI/evening-news/go-domain/authority"
	"github.com/Dzarlax-AI/evening-news/go-domain/credentialstore"
	"github.com/Dzarlax-AI/evening-news/go-domain/storypilot"
	"github.com/jackc/pgx/v5/pgxpool"
)

func runStoryPilot(ctx context.Context, pool *pgxpool.Pool, credentials *credentialstore.Store, guard *authority.Guard, runtime *airuntime.Server) {
	if credentials == nil || guard == nil {
		return
	}
	storypilot.Run(ctx, pool, guard.Check, func(ctx context.Context) (string, error) {
		profile, err := runtime.GetAISettings(ctx)
		if err != nil || profile.ActiveProvider != "openai" || profile.Profiles.OpenAI.Models.Text != "gpt-6-luna" {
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
