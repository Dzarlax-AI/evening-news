package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-domain/authority"
	"github.com/Dzarlax-AI/evening-news/go-domain/credentialstore"
	"github.com/Dzarlax-AI/evening-news/go-domain/topicshadow"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	topicShadowInterval        = 15 * time.Minute
	topicShadowArchiveInterval = time.Minute
	topicShadowTimeout         = 12 * time.Minute
	topicShadowBatch           = 50
)

type topicShadowSettings struct {
	enabled           bool
	dailyRequestLimit int
	reason            string
	semantic          *semanticShadowSettings
}

func topicShadowSettingsFrom(get func(string) string) topicShadowSettings {
	rawEnabled := strings.TrimSpace(get("NEWS_TOPIC_SHADOW_ENABLED"))
	if rawEnabled == "" {
		return topicShadowSettings{}
	}
	enabled, err := strconv.ParseBool(rawEnabled)
	if err != nil {
		return topicShadowSettings{reason: "invalid enable setting"}
	}
	if !enabled {
		return topicShadowSettings{}
	}
	limitText := strings.TrimSpace(get("NEWS_TOPIC_SHADOW_DAILY_REQUEST_LIMIT"))
	limit, err := strconv.Atoi(limitText)
	if err != nil || limit < 2 {
		return topicShadowSettings{reason: "enabled without a valid daily request limit"}
	}
	settings := topicShadowSettings{enabled: true, dailyRequestLimit: limit}
	if strings.TrimSpace(get("NEWS_TOPIC_SHADOW_MODE")) != "qdrant-jev" {
		return topicShadowSettings{reason: "set NEWS_TOPIC_SHADOW_MODE=qdrant-jev or disable NEWS_TOPIC_SHADOW_ENABLED"}
	}
	semantic, err := readSemanticShadowSettings(get)
	if err != nil {
		return topicShadowSettings{reason: "invalid Qdrant/Jev setting"}
	}
	settings.semantic = &semantic
	return settings
}

func parseTopicReportArgs(args []string) (string, time.Time, error) {
	flags := flag.NewFlagSet("topic-shadow-report", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	policy := flags.String("policy", topicshadow.DefaultPolicyVersion, "saved edition policy")
	if flags.Parse(args) != nil || flags.NArg() > 1 || (*policy != topicshadow.SemanticPolicyVersion && *policy != topicshadow.LunaPolicyVersion) {
		return "", time.Time{}, errors.New("usage: topic-shadow-report [--policy qdrant-jev-topics-v1|luna-topics-v1] [RFC3339 cutoff]")
	}
	var cutoff time.Time
	if flags.NArg() == 1 {
		parsed, err := time.Parse(time.RFC3339, flags.Arg(0))
		if err != nil {
			return "", time.Time{}, errors.New("invalid report cutoff")
		}
		cutoff = parsed
	}
	return *policy, cutoff, nil
}

// With no cutoff, export the latest saved snapshot for the selected policy.
func topicShadowReport(args []string, out io.Writer) error {
	policy, cutoff, err := parseTopicReportArgs(args)
	if err != nil {
		return err
	}
	source, err := loadSource()
	if err != nil {
		return operatorError(err, "invalid runtime manifest")
	}
	databaseURL := strings.TrimSpace(source.get("DATABASE_URL"))
	if databaseURL == "" {
		return errors.New("database unavailable")
	}
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return errors.New("invalid database configuration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return errors.New("database unavailable")
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		return errors.New("database unavailable")
	}
	return topicshadow.WriteReport(ctx, pool, policy, cutoff, out)
}

// runTopicShadowLoop is intentionally isolated from the request server and
// other domain jobs. All errors are reduced to safe operational messages.
func runTopicShadowLoop(ctx context.Context, pool *pgxpool.Pool, owner string, credentials *credentialstore.Store, guard *authority.Guard, settings topicShadowSettings) {
	if !settings.enabled {
		if settings.reason != "" {
			log.Print("topic shadow unavailable: ", settings.reason)
		}
		return
	}
	if credentials == nil {
		log.Print("semantic topic shadow unavailable: managed credentials required")
		return
	}
	interval := topicShadowInterval
	if settings.semantic.archivePending(ctx, pool) {
		interval = topicShadowArchiveInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	setInterval := func(next time.Duration) {
		if next != interval {
			ticker.Reset(next)
			interval = next
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if guard == nil || guard.Check(ctx) != nil {
				continue
			}
			resolveCtx, stop := context.WithTimeout(ctx, 3*time.Second)
			raw, meta, err := credentials.Resolve(resolveCtx, "openai")
			stop()
			if err != nil || !meta.Configured || len(raw) == 0 {
				clear(raw)
				log.Print("topic shadow unavailable: OpenAI credential not configured")
				setInterval(topicShadowInterval)
				continue
			}
			apiKey := string(raw)
			clear(raw)
			runner := topicshadow.Runner{
				Pool: pool, Version: topicshadow.SemanticPolicyVersion, Owner: owner,
				DailyRequestLimit: settings.dailyRequestLimit,
			}
			passCtx, cancel := context.WithTimeout(ctx, topicShadowTimeout)
			resolveCtx, stop = context.WithTimeout(passCtx, 3*time.Second)
			raw, meta, err = credentials.Resolve(resolveCtx, "jev")
			stop()
			if err != nil || !meta.Configured || len(raw) == 0 {
				clear(raw)
				log.Print("semantic topic shadow unavailable: Jev credential not configured")
				setInterval(topicShadowInterval)
				cancel()
				continue
			}
			jevKey := string(raw)
			clear(raw)
			complete, err := settings.semantic.run(passCtx, runner, apiKey, jevKey)
			cancel()
			switch {
			case err != nil:
				log.Printf("semantic topic shadow pass paused: reason=%s", semanticShadowError(err))
				setInterval(topicShadowInterval)
			case complete:
				setInterval(topicShadowInterval)
			default:
				setInterval(topicShadowArchiveInterval)
			}
		}
	}
}
