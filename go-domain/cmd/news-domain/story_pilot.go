package main

import (
	"context"
	"errors"
	"strings"

	"github.com/Dzarlax-AI/evening-news/go-domain/airuntime"
	"github.com/Dzarlax-AI/evening-news/go-domain/authority"
	"github.com/Dzarlax-AI/evening-news/go-domain/credentialstore"
	"github.com/Dzarlax-AI/evening-news/go-domain/storylibrary"
	"github.com/Dzarlax-AI/evening-news/go-domain/storynames"
	"github.com/Dzarlax-AI/evening-news/go-domain/storypilot"
	"github.com/Dzarlax-AI/evening-news/go-domain/storyrouting"
	"github.com/Dzarlax-AI/evening-news/go-domain/topicshadow"
	"github.com/jackc/pgx/v5/pgxpool"
)

func runStoryPilot(ctx context.Context, pool *pgxpool.Pool, credentials *credentialstore.Store, guard *authority.Guard, runtime *airuntime.Server, get func(string) string) {
	if credentials == nil || guard == nil {
		return
	}
	key := func(ctx context.Context) (string, error) {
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
	}
	streamDone := make(chan struct{})
	go func() {
		defer close(streamDone)
		storyrouting.Run(ctx, pool, guard.Check, func(c context.Context, id int64, claim, title, summary string) ([]float32, error) {
			settings, err := readSemanticShadowSettings(get)
			if err != nil {
				return nil, err
			}
			var key string
			if settings.qdrantKeyFile != "" {
				key, err = readSemanticSecret(settings.qdrantKeyFile)
				if err != nil {
					return nil, err
				}
			}
			return topicshadow.SavedVector(c, settings.url, settings.collection, key, topicshadow.IndexedArticle{ArticleID: id, Claim: claim, Title: title, Summary: summary})
		})
	}()
	defer func() { <-streamDone }()

	if strings.TrimSpace(get("NEWS_STORY_NAMES")) != "off" {
		namesDone := make(chan struct{})
		go func() {
			defer close(namesDone)
			storynames.Run(ctx, pool, guard.Check, key)
		}()
		defer func() { <-namesDone }()
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		storylibrary.Run(ctx, pool, guard.Check, key, func(id int64) (*topicshadow.LibraryIndex, error) {
			var secret string
			if path := strings.TrimSpace(get("NEWS_TOPIC_SHADOW_QDRANT_KEY_FILE")); path != "" {
				var err error
				secret, err = readSemanticSecret(path)
				if err != nil {
					return nil, err
				}
			}
			return topicshadow.NewLibraryIndex(get("NEWS_TOPIC_SHADOW_QDRANT_URL"), secret, id)
		})
	}()
	storypilot.Run(ctx, pool, guard.Check, key)
	<-done
}
