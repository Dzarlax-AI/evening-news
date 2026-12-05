package main

import (
	"context"
	"errors"
	"io"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-domain/appsettings"
	"github.com/Dzarlax-AI/evening-news/go-domain/authority"
	"github.com/Dzarlax-AI/evening-news/go-domain/credentialstore"
	"github.com/Dzarlax-AI/evening-news/go-domain/topicshadow"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	topicShadowInterval        = appsettings.DefaultTopicShadowIntervalMinutes * time.Minute
	topicShadowCadenceRefresh  = 15 * time.Second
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
	switch strings.TrimSpace(get("NEWS_TOPIC_SHADOW_MODE")) {
	case "", "luna":
	case "qdrant-jev":
		semantic, err := readSemanticShadowSettings(get)
		if err != nil {
			return topicShadowSettings{reason: "invalid Qdrant/Jev setting"}
		}
		settings.semantic = &semantic
	default:
		return topicShadowSettings{reason: "unknown topic shadow mode"}
	}
	return settings
}

// topicShadowReport emits a private operator report for the domain database.
// With no cutoff it exports the latest saved snapshot; otherwise the cutoff
// must be an exact RFC3339 timestamp.
func topicShadowReport(args []string, out io.Writer) error {
	if len(args) > 1 {
		return errors.New("invalid report arguments")
	}
	cutoff := time.Time{}
	if len(args) == 1 {
		parsed, err := time.Parse(time.RFC3339, args[0])
		if err != nil {
			return errors.New("invalid report cutoff")
		}
		cutoff = parsed
	}
	source, err := loadSource()
	if err != nil {
		return errors.New("invalid runtime manifest")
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
	return topicshadow.WriteReport(ctx, pool, topicshadow.DefaultPolicyVersion, cutoff, out)
}

// runTopicShadowLoop is intentionally isolated from the request server and
// other domain jobs. All errors are reduced to safe operational messages.
func runTopicShadowLoop(ctx context.Context, pool *pgxpool.Pool, owner string, credentials *credentialstore.Store, standaloneKey string, guard *authority.Guard, settings topicShadowSettings) {
	if !settings.enabled {
		if settings.reason != "" {
			log.Print("topic shadow unavailable: ", settings.reason)
		}
		return
	}
	var readInterval func(context.Context) (time.Duration, error)
	if credentials != nil {
		store := appsettings.Store{Pool: pool}
		readInterval = func(ctx context.Context) (time.Duration, error) {
			readCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			value, err := store.TopicShadowCadence(readCtx)
			return time.Duration(value.IntervalMinutes) * time.Minute, err
		}
	}
	archive := settings.semantic != nil && settings.semantic.archivePending(ctx, pool)
	runTopicShadowSchedule(ctx, archive, readInterval, func(ctx context.Context) shadowPassResult {
		return runTopicShadowPass(ctx, pool, owner, credentials, standaloneKey, guard, settings)
	})
}

type shadowPassResult struct {
	archiveComplete bool
	failed          bool
}

func runTopicShadowSchedule(ctx context.Context, archive bool, readInterval func(context.Context) (time.Duration, error), run func(context.Context) shadowPassResult) {
	lastStart := time.Now()
	interval := topicShadowInterval
	var cooldownUntil time.Time
	var refreshTicks <-chan time.Time
	if readInterval != nil {
		ticker := time.NewTicker(topicShadowCadenceRefresh)
		defer ticker.Stop()
		refreshTicks = ticker.C
	}
	refresh := func() {
		if readInterval != nil {
			if next, err := readInterval(ctx); err == nil && next > 0 {
				interval = next
			}
		}
	}
	delay := func() time.Duration {
		period := interval
		if archive {
			period = topicShadowArchiveInterval
		}
		due := lastStart.Add(period)
		if cooldownUntil.After(due) {
			due = cooldownUntil
		}
		return time.Until(due)
	}
	refresh()
	timer := time.NewTimer(delay())
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-refreshTicks:
			refresh()
		case <-timer.C:
			refresh()
			if delay() <= 0 && ctx.Err() == nil {
				lastStart = time.Now()
				result := run(ctx)
				if result.archiveComplete {
					archive = false
				}
				if result.failed {
					cooldownUntil = time.Now().Add(topicShadowInterval)
				}
				refresh()
			}
		}
		timer.Reset(delay())
	}
}

func runTopicShadowPass(ctx context.Context, pool *pgxpool.Pool, owner string, credentials *credentialstore.Store, standaloneKey string, guard *authority.Guard, settings topicShadowSettings) shadowPassResult {
	if guard == nil || guard.Check(ctx) != nil {
		return shadowPassResult{}
	}
	apiKey := strings.TrimSpace(standaloneKey)
	if credentials != nil {
		resolveCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		raw, meta, err := credentials.Resolve(resolveCtx, "openai")
		cancel()
		if err != nil || !meta.Configured || len(raw) == 0 {
			clear(raw)
			log.Print("topic shadow unavailable: OpenAI credential not configured")
			return shadowPassResult{failed: true}
		}
		apiKey = string(raw)
		clear(raw)
	}
	if apiKey == "" {
		log.Print("topic shadow unavailable: OpenAI credential not configured")
		return shadowPassResult{failed: true}
	}
	runner := topicshadow.Runner{
		Pool: pool, Version: topicshadow.DefaultPolicyVersion, Owner: owner,
		Client: topicshadow.NewDecisionsClient(apiKey, nil), DailyRequestLimit: settings.dailyRequestLimit,
	}
	passCtx, cancel := context.WithTimeout(ctx, topicShadowTimeout)
	defer cancel()
	if settings.semantic != nil {
		if credentials == nil {
			log.Print("semantic topic shadow unavailable: managed credentials required")
			return shadowPassResult{failed: true}
		}
		resolveCtx, stop := context.WithTimeout(passCtx, 3*time.Second)
		raw, meta, err := credentials.Resolve(resolveCtx, "jev")
		stop()
		if err != nil || !meta.Configured || len(raw) == 0 {
			clear(raw)
			log.Print("semantic topic shadow unavailable: Jev credential not configured")
			return shadowPassResult{failed: true}
		}
		jevKey := string(raw)
		clear(raw)
		complete, err := settings.semantic.run(passCtx, runner, apiKey, jevKey)
		if err != nil {
			log.Printf("semantic topic shadow pass paused: reason=%s", semanticShadowError(err))
		}
		return shadowPassResult{archiveComplete: complete, failed: err != nil}
	}
	report, err := runner.RunPass(passCtx, time.Now().UTC(), topicShadowBatch)
	if err != nil && ctx.Err() == nil {
		log.Printf("topic shadow pass unavailable: reason=%s", topicshadow.PassErrorCode(err))
	} else if report.Deferred && ctx.Err() == nil {
		log.Printf("topic shadow pass deferred: reason=%s processed=%d reviewed=%d scanned=%t",
			report.DeferredReason, report.Processed, report.Reviewed, report.Scanned)
	}
	return shadowPassResult{failed: err != nil}
}
