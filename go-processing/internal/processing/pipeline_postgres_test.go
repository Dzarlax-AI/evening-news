package processing

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-processing/internal/store"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type pipelinePG struct {
	admin  *pgx.Conn
	pool   *pgxpool.Pool
	db     *store.Store
	schema string
	seq    int64
}

type shutdownTestRunner struct {
	started  chan struct{}
	returned chan struct{}
}

func (r *shutdownTestRunner) Run(ctx context.Context, _ store.Fence) (map[string]any, error) {
	close(r.started)
	<-ctx.Done()
	close(r.returned)
	return nil, ctx.Err()
}

func newPipelinePG(t *testing.T, omitTechCategory bool) *pipelinePG {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL is required for Go article processing PostgreSQL integration tests")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost" && u.Hostname() != "::1") {
		t.Fatal("article processing PostgreSQL tests require a loopback-only TEST_DATABASE_URL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect synthetic PostgreSQL: %v", err)
	}
	schema := fmt.Sprintf("processing_pipeline_test_%d", time.Now().UnixNano())
	q := pgx.Identifier{schema}.Sanitize()
	if _, err = admin.Exec(ctx, "CREATE SCHEMA "+q); err != nil {
		_ = admin.Close(context.Background())
		t.Fatalf("create isolated PostgreSQL schema: %v", err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_, _ = admin.Exec(cleanup, "DROP SCHEMA "+q+" CASCADE")
		_ = admin.Close(cleanup)
	})
	statements := []string{
		`CREATE TABLE ` + q + `.article_processing_runs(
			id uuid PRIMARY KEY, job_id uuid NOT NULL, attempt_generation integer NOT NULL,
			state text NOT NULL, deadline_at timestamp NOT NULL, envelope_sha256 text NOT NULL,
			result jsonb NOT NULL DEFAULT '{}'::jsonb, error_code text, updated_at timestamp NOT NULL DEFAULT now(),
			finished_at timestamp)`,
		`CREATE TABLE ` + q + `.background_jobs(
			id uuid PRIMARY KEY, kind text NOT NULL, payload jsonb NOT NULL,
			state text NOT NULL, attempt_generation integer NOT NULL)`,
		`CREATE TABLE ` + q + `.sources(id bigint PRIMARY KEY,source_type text NOT NULL,name text NOT NULL)`,
		`CREATE TABLE ` + q + `.articles(
			id bigint PRIMARY KEY,title text NOT NULL,url text NOT NULL,content text,summary text,
			source_id bigint,published_at timestamp,fetched_at timestamp DEFAULT now(),summary_processed boolean NOT NULL DEFAULT false,
			category_processed boolean NOT NULL DEFAULT false,ad_processed boolean NOT NULL DEFAULT false,
			is_advertisement boolean,ad_confidence double precision,ad_type text,ad_reasoning text,
			processing_attempts integer NOT NULL DEFAULT 0,
			processing_state text NOT NULL DEFAULT 'pending',next_attempt_at timestamp,
			last_processing_error text,processed boolean NOT NULL DEFAULT false,image_url text,
			media_files jsonb NOT NULL DEFAULT '[]'::jsonb,media_evidence jsonb,telegram_context jsonb,hash_content text)`,
		`CREATE TABLE ` + q + `.article_processing_items(
			run_id uuid NOT NULL,article_id bigint NOT NULL,article_attempt integer NOT NULL,
			input_fingerprint text NOT NULL,claim_token uuid NOT NULL,state text NOT NULL,
			result jsonb NOT NULL,updated_at timestamp NOT NULL DEFAULT now(),
			PRIMARY KEY(run_id,article_id))`,
		`CREATE TABLE ` + q + `.categories(id serial PRIMARY KEY,name text NOT NULL UNIQUE)`,
		`CREATE TABLE ` + q + `.article_categories(
			article_id bigint NOT NULL,category_id integer NOT NULL,confidence double precision NOT NULL,
			ai_category text NOT NULL,created_at timestamp NOT NULL DEFAULT now(),
			UNIQUE(article_id,category_id))`,
		`CREATE TABLE ` + q + `.category_mapping(
			ai_category text NOT NULL,fixed_category text NOT NULL,is_active boolean NOT NULL DEFAULT true,
			usage_count integer NOT NULL DEFAULT 0,last_used timestamp)`,
		`CREATE FUNCTION ` + q + `.fence_article_processing_attempt(uuid,uuid,integer,text,uuid,integer,integer,uuid,timestamp)
			RETURNS TABLE(run_id uuid,run_state text) LANGUAGE sql AS $$
			SELECT r.id,r.state FROM ` + q + `.article_processing_runs r WHERE r.id=$1
			$$`,
	}
	if !omitTechCategory {
		statements = append(statements, `INSERT INTO `+q+`.categories(name) VALUES('Tech'),('AI'),('Other')`)
	} else {
		statements = append(statements, `INSERT INTO `+q+`.categories(name) VALUES('Other')`)
	}
	for _, statement := range statements {
		if _, err = admin.Exec(ctx, statement); err != nil {
			t.Fatalf("prepare isolated processing schema: %v", err)
		}
	}
	dedupMigration, err := os.ReadFile("../../../go-domain/migration/sql/022.sql")
	if err != nil {
		t.Fatal("read dedup migration failed")
	}
	if _, err := admin.Exec(ctx, strings.ReplaceAll(string(dedupMigration), "__SCHEMA_Q__", q)); err != nil {
		t.Fatal("apply dedup migration to processing fixture failed")
	}

	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	cfg.MaxConns, cfg.MinConns = 8, 1
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return &pipelinePG{admin: admin, pool: pool, db: &store.Store{Pool: pool}, schema: q}
}

func (pg *pipelinePG) seedArticle(t *testing.T, id int64) {
	t.Helper()
	_, err := pg.admin.Exec(context.Background(), `INSERT INTO `+pg.schema+`.articles
		(id,title,url,content,summary,processing_attempts,processing_state,summary_processed,
		 category_processed,ad_processed,is_advertisement,processed)
		VALUES($1,'Synthetic research report on local systems','https://example.test/article',
		 'Synthetic researchers collected measurements from several local systems over a controlled observation period. The report compares repeatable outcomes, documents the input conditions, and explains how the findings were independently reviewed. The observations describe changes across multiple synthetic regions without making claims about any real location or organization. Each section lists methods, results, and limitations so readers can understand the recorded evidence.',
		 '',0,'pending',false,false,false,false,false)`, id)
	if err != nil {
		t.Fatal(err)
	}
}

func (pg *pipelinePG) newRun(t *testing.T, articleID int64) store.Fence {
	return pg.newRunWithPayload(t, articleID, "news_processing", map[string]any{"article_ids": []int64{articleID}})
}

func (pg *pipelinePG) newRunWithPayload(t *testing.T, articleID int64, kind string, payloadValue map[string]any) store.Fence {
	t.Helper()
	pg.seq++
	jobID := fmt.Sprintf("20000000-0000-4000-8000-%012x", pg.seq)
	e := store.Envelope{
		Version: 1, JobID: jobID, AttemptGeneration: 1,
		OwnerID: "30000000-0000-4000-8000-000000000001", Generation: 1,
		BackendPID: 1, ExecutorInstanceID: "40000000-0000-4000-8000-000000000001",
		DeadlineAt: time.Now().Add(time.Minute).UTC(),
	}
	f := store.NewFence(e)
	payload, _ := json.Marshal(payloadValue)
	_, err := pg.admin.Exec(context.Background(), `INSERT INTO `+pg.schema+`.background_jobs(id,kind,payload,state,attempt_generation)
		VALUES($1::uuid,$2,$3::jsonb,'running',1)`, jobID, kind, payload)
	if err != nil {
		t.Fatal(err)
	}
	_, err = pg.admin.Exec(context.Background(), `INSERT INTO `+pg.schema+`.article_processing_runs
		(id,job_id,attempt_generation,state,deadline_at,envelope_sha256)
		VALUES($1::uuid,$2::uuid,1,'running',$3,$4)`, f.RunID, jobID, e.DeadlineAt, f.EnvelopeSHA256)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

type aiEnvelope struct {
	RunID            string         `json:"run_id"`
	ArticleID        int64          `json:"article_id"`
	ArticleAttempt   int            `json:"article_attempt"`
	InputFingerprint string         `json:"input_fingerprint"`
	Operation        string         `json:"operation"`
	Input            map[string]any `json:"input"`
}

func analysisResponse(r aiEnvelope, result map[string]any) map[string]any {
	return map[string]any{"version": 1, "run_id": r.RunID, "article_id": r.ArticleID,
		"article_attempt": r.ArticleAttempt, "input_fingerprint": r.InputFingerprint,
		"operation": r.Operation, "result": result}
}

func answerFixtureAuxAI(t *testing.T, w http.ResponseWriter, request aiEnvelope) bool {
	t.Helper()
	switch request.Operation {
	case "extraction_context":
		if len(request.Input) != 1 || request.Input["url"] != "https://example.test/article" {
			http.Error(w, "extraction context input does not match the callback contract", http.StatusUnprocessableEntity)
			return true
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(analysisResponse(request, map[string]any{"selector": "article", "method": "source_content"}))
		return true
	case "extraction_feedback":
		allowed := map[string]bool{"url": true, "method": true, "success": true, "observations": true,
			"selector_used": true, "content_length": true, "extraction_time_ms": true, "quality_score": true, "error_code": true}
		for key := range request.Input {
			if !allowed[key] {
				http.Error(w, "extraction feedback input does not match the callback contract", http.StatusUnprocessableEntity)
				return true
			}
		}
		if request.Input["url"] != "https://example.test/article" || request.Input["method"] != "source_content" || request.Input["success"] != true {
			http.Error(w, "extraction feedback required fields are invalid", http.StatusUnprocessableEntity)
			return true
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(analysisResponse(request, map[string]any{"recorded": true}))
		return true
	case "analyze":
		if request.Input["url"] != "https://example.test/article" {
			http.Error(w, "analysis URL is invalid", http.StatusUnprocessableEntity)
			return true
		}
		return false
	default:
		http.Error(w, "unexpected synthetic AI operation", http.StatusUnprocessableEntity)
		return true
	}
}

const syntheticExtractedArticle = "Synthetic researchers measured a coordinated set of systems during a controlled observation period. The independent report records the methods, input conditions, and repeatable results collected by the fixture team. Separate sections describe how measurements changed under each synthetic configuration and explain the limits of the observation. Reviewers compared the recorded evidence with a second run and documented where the results agreed. The report makes no claims about real organizations, products, people, locations, or events. Its conclusion summarizes only the synthetic measurements and their stated uncertainty. Additional notes describe the instruments, sampling interval, validation steps, and data handling used in this fictional exercise."

func newFixtureExtractor(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/extract" || r.Header.Get("Authorization") != "Bearer fixture-extractor-token" {
			http.Error(w, "unexpected synthetic extractor request", http.StatusBadRequest)
			return
		}
		var request map[string]any
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "invalid synthetic extractor JSON", http.StatusBadRequest)
			return
		}
		requestID, _ := request["request_id"].(string)
		rawURL, _ := request["url"].(string)
		if requestID == "" || rawURL != "https://example.test/article" || request["strategy"] != "auto" || request["source_type"] != "article" || request["use_browser"] != false {
			http.Error(w, "synthetic extractor contract mismatch", http.StatusBadRequest)
			return
		}
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"contract_version": "1", "request_id": requestID, "original_url": rawURL,
			"final_url": rawURL, "outcome": "success",
			"result": map[string]any{
				"content": syntheticExtractedArticle, "title": "Synthetic fixture title",
				"publication_date": "2026-10-24", "method": "source_content", "method_used": "source_content",
				"selector_used": "article", "image_url": "https://example.test/synthetic.jpg",
				"media_evidence": map[string]any{
					"version":         1,
					"editorial_cover": map[string]any{"url": "https://example.test/editorial.jpg", "source": "og_image", "article_url": rawURL},
				},
				"media": []any{map[string]any{"type": "image", "url": "https://example.test/synthetic.jpg"}},
			},
			"observations": []any{map[string]any{"selector": "article", "method": "source_content", "success": true}},
		})
	}))
	t.Cleanup(server.Close)
	return server, &calls
}

func newIntegrationProcessor(pg *pipelinePG, aiURL, extractorURL string) *Processor {
	return &Processor{DB: pg.db, AI: NewAIClient(aiURL, "fixture-ai-token"),
		Extractor:  NewExtractorClient(extractorURL, "fixture-extractor-token"),
		MaxWorkers: 1, MaxBatch: 10, MaxAttempts: 3, TextLimit: 10000,
		AttemptTimeout: 5 * time.Second, RetryInitial: time.Minute, RetryLater: 2 * time.Minute}
}

func TestProcessorRunPostgresClaimBusyRefundPartialStageAndRetry(t *testing.T) {
	pg := newPipelinePG(t, false)
	const articleID = int64(701)
	pg.seedArticle(t, articleID)
	extractor, extractionCalls := newFixtureExtractor(t)
	var calls atomic.Int32
	var claimVisible atomic.Bool
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request aiEnvelope
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "bad fixture request", http.StatusBadRequest)
			return
		}
		if answerFixtureAuxAI(t, w, request) {
			return
		}
		if request.Input["content"] != syntheticExtractedArticle && request.Input["content"] != "Synthetic summary saved before missing category retry." {
			http.Error(w, "analysis did not use fresh extracted content", http.StatusUnprocessableEntity)
			return
		}
		var attempt int
		var state string
		if err := pg.pool.QueryRow(r.Context(), `SELECT processing_attempts,processing_state FROM articles WHERE id=$1`, articleID).Scan(&attempt, &state); err != nil {
			http.Error(w, "article query failed", http.StatusInternalServerError)
			return
		}
		if attempt == request.ArticleAttempt && state == "retry_wait" {
			claimVisible.Store(true)
		}
		n := calls.Add(1)
		if n <= 2 {
			w.Header().Set("Retry-After", "bad-retry-hint")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		result := map[string]any{"is_advertisement": false}
		if n == 3 {
			result["summary"] = "Synthetic summary saved before missing category retry."
		} else {
			result["categories"] = []any{"technology"}
			result["category_confidences"] = []any{0.9}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(analysisResponse(request, result))
	}))
	defer ai.Close()
	processor := newIntegrationProcessor(pg, ai.URL, extractor.URL)
	for run := 1; run <= 4; run++ {
		if run > 1 {
			_, err := pg.admin.Exec(context.Background(), `UPDATE `+pg.schema+`.articles SET next_attempt_at=now()-interval '1 second' WHERE id=$1`, articleID)
			if err != nil {
				t.Fatal(err)
			}
		}
		receipt, err := processor.Run(context.Background(), pg.newRun(t, articleID))
		if err != nil {
			t.Fatalf("processor run %d: %v", run, err)
		}
		_ = receipt
		var attempts int
		var state string
		var lastError *string
		var summary string
		var summaryProcessed, categoryProcessed, adProcessed bool
		if err := pg.admin.QueryRow(context.Background(), `SELECT processing_attempts,processing_state,last_processing_error,
			COALESCE(summary,''),summary_processed,category_processed,ad_processed FROM `+pg.schema+`.articles WHERE id=$1`, articleID).
			Scan(&attempts, &state, &lastError, &summary, &summaryProcessed, &categoryProcessed, &adProcessed); err != nil {
			t.Fatal(err)
		}
		switch run {
		case 1, 2:
			if attempts != 0 || state != "retry_wait" || lastError == nil || *lastError != "busy" || summaryProcessed {
				t.Fatalf("busy run %d was not refunded: attempts=%d state=%s error=%v summary_done=%v", run, attempts, state, lastError, summaryProcessed)
			}
		case 3:
			if attempts != 1 || state != "retry_wait" || lastError == nil || *lastError != "missing_categories" || !summaryProcessed || summary == "" || categoryProcessed {
				t.Fatalf("partial run did not preserve summary stage: attempts=%d state=%s error=%v summary_done=%v category_done=%v", attempts, state, lastError, summaryProcessed, categoryProcessed)
			}
		case 4:
			if attempts != 2 || state != "completed" || lastError != nil || !summaryProcessed || !categoryProcessed || !adProcessed {
				t.Fatalf("retry did not complete independent stages: attempts=%d state=%s error=%v summary_done=%v category_done=%v ad_done=%v", attempts, state, lastError, summaryProcessed, categoryProcessed, adProcessed)
			}
		}
	}
	if calls.Load() != 4 || extractionCalls.Load() != 3 || !claimVisible.Load() {
		t.Fatalf("expected four analysis calls and three ordinary extractions after committed claims (analysis=%d extraction=%d claim_visible=%v)", calls.Load(), extractionCalls.Load(), claimVisible.Load())
	}
	var category string
	if err := pg.admin.QueryRow(context.Background(), `SELECT c.name FROM `+pg.schema+`.article_categories ac JOIN `+pg.schema+`.categories c ON c.id=ac.category_id WHERE ac.article_id=$1`, articleID).Scan(&category); err != nil || category != "Tech" {
		t.Fatalf("category persistence: category=%q err=%v", category, err)
	}
}

func TestProcessorRunPostgresRejectsChangedArticleAndCancelledResponse(t *testing.T) {
	for _, mode := range []string{"title_changed", "summary_changed", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			pg := newPipelinePG(t, false)
			articleID := int64(710)
			pg.seedArticle(t, articleID)
			extractor, _ := newFixtureExtractor(t)
			f := pg.newRun(t, articleID)
			var changed atomic.Bool
			ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request aiEnvelope
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					http.Error(w, "bad fixture request", http.StatusBadRequest)
					return
				}
				if answerFixtureAuxAI(t, w, request) {
					return
				}
				switch mode {
				case "title_changed":
					_, _ = pg.pool.Exec(r.Context(), `UPDATE articles SET title='Admin edited synthetic title' WHERE id=$1`, articleID)
				case "summary_changed":
					_, _ = pg.pool.Exec(r.Context(), `UPDATE articles SET summary='Admin edited synthetic summary' WHERE id=$1`, articleID)
				case "cancelled":
					_, _ = pg.pool.Exec(r.Context(), `UPDATE article_processing_runs SET state='cancelled' WHERE id=$1::uuid`, f.RunID)
				}
				changed.Store(true)
				result := map[string]any{"summary": "Stale synthetic provider summary.", "categories": []any{"technology"}, "is_advertisement": false}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(analysisResponse(request, result))
			}))
			defer ai.Close()
			_, runErr := newIntegrationProcessor(pg, ai.URL, extractor.URL).Run(context.Background(), f)
			if !changed.Load() {
				t.Fatal("provider response was not reached")
			}
			if runErr == nil {
				t.Fatal("stale or cancelled AI response unexpectedly persisted")
			}
			var title, summary string
			if err := pg.admin.QueryRow(context.Background(), `SELECT title,COALESCE(summary,'') FROM `+pg.schema+`.articles WHERE id=$1`, articleID).Scan(&title, &summary); err != nil {
				t.Fatal(err)
			}
			if summary == "Stale synthetic provider summary." {
				t.Fatal("stale provider summary was persisted")
			}
			if mode == "title_changed" && title != "Admin edited synthetic title" {
				t.Fatalf("concurrent title edit lost: %q", title)
			}
			if mode == "summary_changed" && summary != "Admin edited synthetic summary" {
				t.Fatalf("concurrent summary edit lost: %q", summary)
			}
		})
	}
}

func TestProcessorRunPostgresCategoryFailureRollsBackItemAndContinuesSibling(t *testing.T) {
	pg := newPipelinePG(t, true)
	const articleID = int64(720)
	const siblingID = int64(721)
	pg.seedArticle(t, articleID)
	pg.seedArticle(t, siblingID)
	if _, err := pg.admin.Exec(context.Background(), `DELETE FROM `+pg.schema+`.categories WHERE lower(name)='other'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.admin.Exec(context.Background(), `INSERT INTO `+pg.schema+`.categories(name) VALUES('AI')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.admin.Exec(context.Background(), `UPDATE `+pg.schema+`.articles SET content=content || ' A second independent synthetic observation set distinguishes this sibling.' WHERE id=$1`, siblingID); err != nil {
		t.Fatal(err)
	}
	extractor, _ := newFixtureExtractor(t)
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request aiEnvelope
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "bad fixture request", http.StatusBadRequest)
			return
		}
		if answerFixtureAuxAI(t, w, request) {
			return
		}
		category := "technology"
		if request.ArticleID == siblingID {
			category = "AI"
		}
		result := map[string]any{"summary": "Synthetic sibling summary persists.", "categories": []any{category}, "is_advertisement": false}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(analysisResponse(request, result))
	}))
	defer ai.Close()
	f := pg.newRunWithPayload(t, articleID, "news_processing", map[string]any{"article_ids": []int64{articleID, siblingID}})
	if _, err := newIntegrationProcessor(pg, ai.URL, extractor.URL).Run(context.Background(), f); err != nil {
		t.Fatalf("category target failure incorrectly cancelled the batch: %v", err)
	}
	var summary, state string
	var summaryProcessed bool
	var attempts int
	var deadline *time.Time
	var lastError *string
	if err := pg.admin.QueryRow(context.Background(), `SELECT COALESCE(summary,''),summary_processed,processing_state,processing_attempts,next_attempt_at,last_processing_error FROM `+pg.schema+`.articles WHERE id=$1`, articleID).Scan(&summary, &summaryProcessed, &state, &attempts, &deadline, &lastError); err != nil {
		t.Fatal(err)
	}
	if summary != "" || summaryProcessed || state != "retry_wait" || attempts != 1 || deadline == nil || lastError == nil || *lastError != "category_mapping_failed" {
		t.Fatalf("category failure did not roll back into bounded retry: summary=%q summary_done=%v state=%s attempts=%d deadline=%v error=%v", summary, summaryProcessed, state, attempts, deadline, lastError)
	}
	var siblingState, siblingSummary string
	if err := pg.admin.QueryRow(context.Background(), `SELECT processing_state,COALESCE(summary,'') FROM `+pg.schema+`.articles WHERE id=$1`, siblingID).Scan(&siblingState, &siblingSummary); err != nil {
		t.Fatal(err)
	}
	if siblingState != "completed" || siblingSummary != "Synthetic sibling summary persists." {
		t.Fatalf("category failure cancelled valid sibling: state=%s summary=%q", siblingState, siblingSummary)
	}
}

func TestProcessorRunPostgresKnownFixedCategoryKeepsOriginalLabelAndFirstDuplicate(t *testing.T) {
	pg := newPipelinePG(t, false)
	const articleID = int64(722)
	pg.seedArticle(t, articleID)
	if _, err := pg.admin.Exec(context.Background(), `INSERT INTO `+pg.schema+`.categories(name) VALUES('Business')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.admin.Exec(context.Background(), `INSERT INTO `+pg.schema+`.category_mapping(ai_category,fixed_category,is_active) VALUES('Climate policy','Business',true)`); err != nil {
		t.Fatal(err)
	}
	extractor, _ := newFixtureExtractor(t)
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request aiEnvelope
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "bad fixture request", http.StatusBadRequest)
			return
		}
		if answerFixtureAuxAI(t, w, request) {
			return
		}
		result := map[string]any{"summary": "Synthetic category mapping summary.", "categories": []any{
			map[string]any{"name": "software engineering", "ai_category": "Developer tools", "confidence": 0.2},
			map[string]any{"name": "software engineering", "ai_category": "science", "confidence": 0.9},
		}, "is_advertisement": false}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(analysisResponse(request, result))
	}))
	defer ai.Close()
	if _, err := newIntegrationProcessor(pg, ai.URL, extractor.URL).Run(context.Background(), pg.newRun(t, articleID)); err != nil {
		t.Fatalf("known fixed category processing failed: %v", err)
	}
	var name, original string
	var confidence float64
	var usage int
	if err := pg.admin.QueryRow(context.Background(), `SELECT c.name,ac.ai_category,ac.confidence,cm.usage_count FROM `+pg.schema+`.article_categories ac JOIN `+pg.schema+`.categories c ON c.id=ac.category_id CROSS JOIN `+pg.schema+`.category_mapping cm WHERE ac.article_id=$1`, articleID).Scan(&name, &original, &confidence, &usage); err != nil {
		t.Fatal(err)
	}
	if name != "Tech" || original != "Developer tools" || confidence != 0.2 || usage != 0 {
		t.Fatalf("known fixed category did not bypass mapping / preserve first row: category=%s original=%s confidence=%v mapping_usage=%d", name, original, confidence, usage)
	}
}

func TestProcessorRunPostgresArticleReprocessPreservesCompletedStages(t *testing.T) {
	pg := newPipelinePG(t, false)
	const articleID = int64(854)
	pg.seedArticle(t, articleID)
	const existingSummary = "Previously completed summary stage."
	if _, err := pg.admin.Exec(context.Background(), `UPDATE `+pg.schema+`.articles
		SET summary=$2,summary_processed=true,category_processed=false,ad_processed=false,
		processing_attempts=1,processing_state='retry_wait',next_attempt_at=now()-interval '1 second'
		WHERE id=$1`, articleID, existingSummary); err != nil {
		t.Fatal(err)
	}
	extractor, extractionCalls := newFixtureExtractor(t)
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request aiEnvelope
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "bad fixture request", http.StatusBadRequest)
			return
		}
		if answerFixtureAuxAI(t, w, request) {
			return
		}
		if request.Input["content"] != existingSummary {
			http.Error(w, "reclaimed article did not preserve completed summary stage", http.StatusUnprocessableEntity)
			return
		}
		result := map[string]any{"categories": []any{"technology"}, "is_advertisement": false}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(analysisResponse(request, result))
	}))
	defer ai.Close()
	if _, err := newIntegrationProcessor(pg, ai.URL, extractor.URL).Run(context.Background(), pg.newRunWithPayload(t, articleID, "article_reprocess", map[string]any{"article_ids": []int64{articleID}})); err != nil {
		t.Fatalf("article reprocess reclaim: %v", err)
	}
	if extractionCalls.Load() != 0 {
		t.Fatalf("reclaimed article re-extracted its completed summary stage: %d", extractionCalls.Load())
	}
	var summary string
	var summaryDone, categoryDone, adDone bool
	if err := pg.admin.QueryRow(context.Background(), `SELECT summary,summary_processed,category_processed,ad_processed FROM `+pg.schema+`.articles WHERE id=$1`, articleID).Scan(&summary, &summaryDone, &categoryDone, &adDone); err != nil {
		t.Fatal(err)
	}
	if summary != existingSummary || !summaryDone || !categoryDone || !adDone {
		t.Fatalf("reprocess did not preserve and complete independent stages: summary=%q flags=%v/%v/%v", summary, summaryDone, categoryDone, adDone)
	}
}

func TestProcessorRunPostgresReclaimedForcePreservesAdvertisementDecision(t *testing.T) {
	pg := newPipelinePG(t, false)
	const articleID = int64(856)
	pg.seedArticle(t, articleID)
	if _, err := pg.admin.Exec(context.Background(), `UPDATE `+pg.schema+`.articles
		SET summary='Previously completed summary.',summary_processed=true,category_processed=false,
		ad_processed=true,is_advertisement=true,processing_attempts=1,
		processing_state='retry_wait',next_attempt_at=now()-interval '1 second'
		WHERE id=$1`, articleID); err != nil {
		t.Fatal(err)
	}
	extractor, extractionCalls := newFixtureExtractor(t)
	var aiCalls atomic.Int32
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		aiCalls.Add(1)
		http.Error(w, "AI should not rerun a preserved advertisement decision", http.StatusInternalServerError)
	}))
	defer ai.Close()
	processor := newIntegrationProcessor(pg, ai.URL, extractor.URL)
	if _, err := processor.Run(context.Background(), pg.newRunWithPayload(t, articleID, "article_reprocess", map[string]any{"article_ids": []int64{articleID}})); err != nil {
		t.Fatalf("reclaimed article reprocess: %v", err)
	}
	if extractionCalls.Load() != 0 || aiCalls.Load() != 0 {
		t.Fatalf("preserved ad decision invoked providers: extractor=%d ai=%d", extractionCalls.Load(), aiCalls.Load())
	}
	var state, lastError string
	var attempts int
	var processed bool
	if err := pg.admin.QueryRow(context.Background(), `SELECT processing_state,last_processing_error,processing_attempts,processed FROM `+pg.schema+`.articles WHERE id=$1`, articleID).Scan(&state, &lastError, &attempts, &processed); err != nil {
		t.Fatal(err)
	}
	if state != "rejected" || lastError != "advertisement" || attempts != 2 || !processed {
		t.Fatalf("preserved ad decision did not spend the ordinary claimed attempt: state=%s error=%s attempts=%d processed=%v", state, lastError, attempts, processed)
	}
}

func TestProcessorRunPostgresAttemptTimeoutPersistsMetadataAndDoesNotCancelSibling(t *testing.T) {
	pg := newPipelinePG(t, false)
	const slowID int64 = 860
	const siblingID int64 = 861
	pg.seedArticle(t, slowID)
	pg.seedArticle(t, siblingID)
	if _, err := pg.admin.Exec(context.Background(), `UPDATE `+pg.schema+`.articles SET content=content||' distinct sibling article body.' WHERE id=$1`, siblingID); err != nil {
		t.Fatal(err)
	}
	extractor, _ := newFixtureExtractor(t)
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request aiEnvelope
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "bad fixture request", http.StatusBadRequest)
			return
		}
		if answerFixtureAuxAI(t, w, request) {
			return
		}
		if request.ArticleID == slowID {
			<-r.Context().Done()
			return
		}
		result := map[string]any{"summary": "Sibling completed despite timeout.", "categories": []any{"technology"}, "is_advertisement": false}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(analysisResponse(request, result))
	}))
	defer ai.Close()
	processor := newIntegrationProcessor(pg, ai.URL, extractor.URL)
	processor.MaxWorkers = 2
	// Leave time for both attempts to reach AI under the race detector.
	processor.AttemptTimeout = time.Second
	f := pg.newRunWithPayload(t, slowID, "news_processing", map[string]any{"article_ids": []int64{slowID, siblingID}})
	if _, err := processor.Run(context.Background(), f); err != nil {
		t.Fatalf("attempt timeout cancelled its batch: %v", err)
	}
	var slowState string
	var slowError *string
	var slowAttempts int
	var slowPublished *time.Time
	var slowMedia []map[string]any
	if err := pg.admin.QueryRow(context.Background(), `SELECT processing_state,last_processing_error,processing_attempts,published_at,media_files FROM `+pg.schema+`.articles WHERE id=$1`, slowID).
		Scan(&slowState, &slowError, &slowAttempts, &slowPublished, &slowMedia); err != nil {
		t.Fatal(err)
	}
	if slowState != "retry_wait" || slowError == nil || *slowError != "timeout" || slowAttempts != 1 || slowPublished == nil || len(slowMedia) != 0 {
		t.Fatalf("timed out article did not persist retry and extraction metadata: state=%s error=%v attempts=%d published=%v media=%#v", slowState, slowError, slowAttempts, slowPublished, slowMedia)
	}
	var siblingState, siblingSummary string
	if err := pg.admin.QueryRow(context.Background(), `SELECT processing_state,summary FROM `+pg.schema+`.articles WHERE id=$1`, siblingID).Scan(&siblingState, &siblingSummary); err != nil {
		t.Fatal(err)
	}
	if siblingState != "completed" || siblingSummary != "Sibling completed despite timeout." {
		t.Fatalf("ordinary attempt timeout cancelled the sibling: state=%s summary=%q", siblingState, siblingSummary)
	}
}

func TestProcessorRunPostgresOrdinaryLongBodyStillExtractsAndUsesFreshInput(t *testing.T) {
	pg := newPipelinePG(t, false)
	const articleID = int64(725)
	pg.seedArticle(t, articleID)
	var archivedBody string
	if err := pg.admin.QueryRow(context.Background(), `SELECT content FROM `+pg.schema+`.articles WHERE id=$1`, articleID).Scan(&archivedBody); err != nil {
		t.Fatal(err)
	}
	extractor, extractionCalls := newFixtureExtractor(t)
	var analyzeCalls atomic.Int32
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request aiEnvelope
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "bad fixture request", http.StatusBadRequest)
			return
		}
		if answerFixtureAuxAI(t, w, request) {
			return
		}
		analyzeCalls.Add(1)
		if request.Input["content"] != syntheticExtractedArticle {
			http.Error(w, "ordinary analysis did not use extracted body", http.StatusUnprocessableEntity)
			return
		}
		if request.Input["original_context"] != archivedBody {
			http.Error(w, "ordinary extraction analysis lost original source context", http.StatusUnprocessableEntity)
			return
		}
		result := map[string]any{"summary": "Summary based on fresh synthetic extraction.", "categories": []any{"technology"}, "is_advertisement": false}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(analysisResponse(request, result))
	}))
	defer ai.Close()
	_, err := newIntegrationProcessor(pg, ai.URL, extractor.URL).Run(context.Background(), pg.newRun(t, articleID))
	if err != nil {
		t.Fatalf("ordinary long-body processing: %v", err)
	}
	if extractionCalls.Load() != 1 || analyzeCalls.Load() != 1 {
		t.Fatalf("ordinary long body must extract and analyze once: extraction=%d analysis=%d", extractionCalls.Load(), analyzeCalls.Load())
	}
	var content, summary string
	if err := pg.admin.QueryRow(context.Background(), `SELECT content,summary FROM `+pg.schema+`.articles WHERE id=$1`, articleID).Scan(&content, &summary); err != nil {
		t.Fatal(err)
	}
	if content != syntheticExtractedArticle || summary != "Summary based on fresh synthetic extraction." {
		t.Fatalf("fresh extraction was not used and persisted as an improvement: content_match=%v summary=%q", content == syntheticExtractedArticle, summary)
	}
}

func TestProcessorRunPostgresOrdinaryFreshMissingSummaryGetsSingleFallbackAnalysis(t *testing.T) {
	pg := newPipelinePG(t, false)
	const articleID = int64(730)
	pg.seedArticle(t, articleID)
	var archive string
	if err := pg.admin.QueryRow(context.Background(), `SELECT content FROM `+pg.schema+`.articles WHERE id=$1`, articleID).Scan(&archive); err != nil {
		t.Fatal(err)
	}
	extractor, _ := newFixtureExtractor(t)
	var analyzeCalls atomic.Int32
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request aiEnvelope
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "bad fixture request", http.StatusBadRequest)
			return
		}
		if answerFixtureAuxAI(t, w, request) {
			return
		}
		call := analyzeCalls.Add(1)
		if request.Input["content"] != syntheticExtractedArticle {
			http.Error(w, "fallback did not retain accepted fresh content", http.StatusUnprocessableEntity)
			return
		}
		_, hasContext := request.Input["original_context"]
		if call == 1 && request.Input["original_context"] != archive {
			http.Error(w, "primary analysis lost archive context", http.StatusUnprocessableEntity)
			return
		}
		if call == 2 && hasContext {
			http.Error(w, "fallback analysis unexpectedly retained archive context", http.StatusUnprocessableEntity)
			return
		}
		result := map[string]any{"categories": []any{"technology"}, "is_advertisement": false}
		if call == 2 {
			result["summary"] = "Recovered synthetic summary."
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(analysisResponse(request, result))
	}))
	defer ai.Close()
	if _, err := newIntegrationProcessor(pg, ai.URL, extractor.URL).Run(context.Background(), pg.newRun(t, articleID)); err != nil {
		t.Fatalf("ordinary missing-summary fallback: %v", err)
	}
	if analyzeCalls.Load() != 2 {
		t.Fatalf("ordinary fresh-content fallback should analyze exactly twice, got %d", analyzeCalls.Load())
	}
	var summary string
	if err := pg.admin.QueryRow(context.Background(), `SELECT summary FROM `+pg.schema+`.articles WHERE id=$1`, articleID).Scan(&summary); err != nil {
		t.Fatal(err)
	}
	if summary != "Recovered synthetic summary." {
		t.Fatalf("fallback summary was not persisted: %q", summary)
	}
}

func TestProcessorRunPostgresForcedTelegramKeepsBoundedArchiveAsContext(t *testing.T) {
	pg := newPipelinePG(t, false)
	const articleID = int64(726)
	pg.seedArticle(t, articleID)
	if _, err := pg.admin.Exec(context.Background(), `INSERT INTO `+pg.schema+`.sources(id,source_type,name) VALUES(1,'telegram','Synthetic Telegram')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.admin.Exec(context.Background(), `UPDATE `+pg.schema+`.articles SET source_id=1,content=repeat(content,3) WHERE id=$1`, articleID); err != nil {
		t.Fatal(err)
	}
	var archive string
	if err := pg.admin.QueryRow(context.Background(), `SELECT content FROM `+pg.schema+`.articles WHERE id=$1`, articleID).Scan(&archive); err != nil {
		t.Fatal(err)
	}
	extractor, _ := newFixtureExtractor(t)
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request aiEnvelope
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "bad fixture request", http.StatusBadRequest)
			return
		}
		if answerFixtureAuxAI(t, w, request) {
			return
		}
		if request.Input["content"] != syntheticExtractedArticle || request.Input["original_context"] != archive {
			http.Error(w, "forced Telegram analysis did not preserve bounded archive context", http.StatusUnprocessableEntity)
			return
		}
		result := map[string]any{"summary": "Synthetic Telegram summary.", "categories": []any{"technology"}, "is_advertisement": false}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(analysisResponse(request, result))
	}))
	defer ai.Close()
	f := pg.newRunWithPayload(t, articleID, "article_reprocess", map[string]any{"article_ids": []int64{articleID}, "force": true})
	if _, err := newIntegrationProcessor(pg, ai.URL, extractor.URL).Run(context.Background(), f); err != nil {
		t.Fatalf("forced Telegram reprocessing: %v", err)
	}
	var saved bool
	if err := pg.pool.QueryRow(t.Context(), `SELECT content=$1 AND telegram_context->>'source_text'=$2 AND telegram_context->>'source_unverified'='false' AND url='https://example.test/article' FROM articles WHERE id=$3`, syntheticExtractedArticle, archive, articleID).Scan(&saved); err != nil || !saved {
		t.Fatal("shorter linked body or original archive lost")
	}
	var cover *string
	if err := pg.admin.QueryRow(context.Background(), `SELECT media_evidence->'editorial_cover'->>'url' FROM `+pg.schema+`.articles WHERE id=$1`, articleID).Scan(&cover); err != nil || cover == nil || *cover != "https://example.test/editorial.jpg" {
		t.Fatalf("verified cover did not survive the worker path: %v", err)
	}
}

func TestProcessorRunPostgresTelegramReprocessUsesOriginalContext(t *testing.T) {
	pg := newPipelinePG(t, false)
	const articleID = int64(729)
	const originalText = "Synthetic Telegram post: useful closure notice at 14:00."
	const savedSummary = "A previously saved brief summary."
	pg.seedArticle(t, articleID)
	if _, err := pg.admin.Exec(context.Background(), `INSERT INTO `+pg.schema+`.sources(id,source_type,name) VALUES(1,'telegram','Synthetic Telegram')`); err != nil {
		t.Fatal(err)
	}
	contextJSON := `{"source_text":"` + originalText + `","metadata_known":true,"has_media":false,"external_links":[]}`
	if _, err := pg.admin.Exec(context.Background(), `UPDATE `+pg.schema+`.articles SET source_id=1,url='https://t.me/synthetic/729',content=$2,summary=$3,summary_processed=true,category_processed=true,ad_processed=true,telegram_context=$4::jsonb WHERE id=$1`, articleID, originalText, savedSummary, contextJSON); err != nil {
		t.Fatal(err)
	}
	extractor, extractionCalls := newFixtureExtractor(t)
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request aiEnvelope
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "bad fixture request", http.StatusBadRequest)
			return
		}
		if request.Operation != "analyze" || request.Input["url"] != "https://t.me/synthetic/729" || request.Input["source_type"] != "telegram" || request.Input["content"] != savedSummary {
			http.Error(w, "direct Telegram analysis used the wrong callback", http.StatusUnprocessableEntity)
			return
		}
		if request.Input["original_context"] != originalText {
			http.Error(w, "direct Telegram analysis did not receive original source context", http.StatusUnprocessableEntity)
			return
		}
		result := map[string]any{"summary": "Synthetic Telegram summary.", "categories": []any{"technology"}, "is_advertisement": false}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(analysisResponse(request, result))
	}))
	defer ai.Close()
	f := pg.newRunWithPayload(t, articleID, "article_reprocess", map[string]any{"article_ids": []int64{articleID}, "force": false})
	if _, err := newIntegrationProcessor(pg, ai.URL, extractor.URL).Run(context.Background(), f); err != nil {
		t.Fatalf("Telegram reprocessing: %v", err)
	}
	if extractionCalls.Load() != 0 {
		t.Fatalf("nonextractable Telegram URL unexpectedly used collector: %d", extractionCalls.Load())
	}
}

func TestProcessorRunPostgresTelegramContentFilter(t *testing.T) {
	for _, tc := range []struct {
		name, modelVerdict, wantState, wantVerdict string
		enabled, hasMedia                          bool
	}{
		{name: "disabled records exclude", modelVerdict: "exclude", wantState: "completed", wantVerdict: "exclude"},
		{name: "enabled rejects text only", modelVerdict: "exclude", wantState: "rejected", wantVerdict: "exclude", enabled: true},
		{name: "enabled keeps attachment", modelVerdict: "exclude", wantState: "completed", wantVerdict: "uncertain", enabled: true, hasMedia: true},
		{name: "enabled keeps useful notice", modelVerdict: "keep", wantState: "completed", wantVerdict: "keep", enabled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pg := newPipelinePG(t, false)
			const articleID = int64(730)
			const sourceText = "Synthetic Telegram fixture about a street closure."
			pg.seedArticle(t, articleID)
			if _, err := pg.admin.Exec(context.Background(), `INSERT INTO `+pg.schema+`.sources(id,source_type,name) VALUES(1,'telegram','Synthetic Telegram')`); err != nil {
				t.Fatal(err)
			}
			source := fmt.Sprintf(`{"source_text":%q,"metadata_known":true,"has_media":%t,"external_links":[]}`, sourceText, tc.hasMedia)
			if _, err := pg.admin.Exec(context.Background(), `UPDATE `+pg.schema+`.articles SET source_id=1,url='https://t.me/synthetic/730',telegram_context=$2::jsonb WHERE id=$1`, articleID, source); err != nil {
				t.Fatal(err)
			}
			extractor, _ := newFixtureExtractor(t)
			ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request aiEnvelope
				if json.NewDecoder(r.Body).Decode(&request) != nil || request.Operation != "analyze" || request.Input["original_context"] != sourceText {
					http.Error(w, "unexpected Telegram analysis input", http.StatusUnprocessableEntity)
					return
				}
				result := map[string]any{"summary": "Synthetic Telegram summary.", "categories": []any{"technology"}, "is_advertisement": false,
					"content_admission": map[string]any{"verdict": tc.modelVerdict, "reason": "Synthetic verdict."}}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(analysisResponse(request, result))
			}))
			defer ai.Close()
			p := newIntegrationProcessor(pg, ai.URL, extractor.URL)
			p.ApplyTelegramContentAdmission = tc.enabled
			f := pg.newRun(t, articleID)
			if _, err := p.Run(context.Background(), f); err != nil {
				t.Fatal(err)
			}
			var state, reason, verdict string
			err := pg.admin.QueryRow(context.Background(), `SELECT a.processing_state, COALESCE(a.last_processing_error,''), i.result->'content_admission'->>'verdict'
				FROM `+pg.schema+`.articles a JOIN `+pg.schema+`.article_processing_items i ON i.article_id=a.id WHERE a.id=$1`, articleID).Scan(&state, &reason, &verdict)
			if err != nil {
				t.Fatal(err)
			}
			wantReason := ""
			if tc.wantState == "rejected" {
				wantReason = "insufficient_content"
			}
			if state != tc.wantState || reason != wantReason || verdict != tc.wantVerdict {
				t.Fatalf("state=%q reason=%q verdict=%q, want %q/%q/%q", state, reason, verdict, tc.wantState, wantReason, tc.wantVerdict)
			}
		})
	}
}

func TestProcessorRunPostgresSummaryClassificationOmitsOriginalContext(t *testing.T) {
	pg := newPipelinePG(t, false)
	const articleID = int64(728)
	pg.seedArticle(t, articleID)
	if _, err := pg.admin.Exec(context.Background(), `UPDATE `+pg.schema+`.articles SET summary='Existing bounded summary for classification.',summary_processed=true WHERE id=$1`, articleID); err != nil {
		t.Fatal(err)
	}
	extractor, extractionCalls := newFixtureExtractor(t)
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request aiEnvelope
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "bad fixture request", http.StatusBadRequest)
			return
		}
		if request.Operation != "analyze" || request.Input["content"] != "Existing bounded summary for classification." {
			http.Error(w, "summary classification used the wrong input", http.StatusUnprocessableEntity)
			return
		}
		if _, exists := request.Input["original_context"]; exists {
			http.Error(w, "summary classification received original source context", http.StatusUnprocessableEntity)
			return
		}
		result := map[string]any{"categories": []any{"technology"}, "is_advertisement": false}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(analysisResponse(request, result))
	}))
	defer ai.Close()
	if _, err := newIntegrationProcessor(pg, ai.URL, extractor.URL).Run(context.Background(), pg.newRun(t, articleID)); err != nil {
		t.Fatalf("summary-only classification: %v", err)
	}
	if extractionCalls.Load() != 0 {
		t.Fatalf("summary-only classification unexpectedly extracted source content: %d", extractionCalls.Load())
	}
}

func TestProcessorRunPostgresForceUsesFreshBodyButKeepsLongerArchive(t *testing.T) {
	pg := newPipelinePG(t, false)
	const articleID = int64(726)
	pg.seedArticle(t, articleID)
	archive := syntheticExtractedArticle + "\n" + syntheticExtractedArticle
	if _, err := pg.admin.Exec(context.Background(), `UPDATE `+pg.schema+`.articles SET content=$2 WHERE id=$1`, articleID, archive); err != nil {
		t.Fatal(err)
	}
	extractor, extractionCalls := newFixtureExtractor(t)
	var analyzeCalls atomic.Int32
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request aiEnvelope
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "bad fixture request", http.StatusBadRequest)
			return
		}
		if answerFixtureAuxAI(t, w, request) {
			return
		}
		analyzeCalls.Add(1)
		if request.Input["content"] != syntheticExtractedArticle {
			http.Error(w, "forced analysis did not use freshly extracted body", http.StatusUnprocessableEntity)
			return
		}
		result := map[string]any{"summary": "Summary based on fresh forced extraction.", "categories": []any{"technology"}, "is_advertisement": false}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(analysisResponse(request, result))
	}))
	defer ai.Close()
	job := map[string]any{"article_ids": []int64{articleID}, "force": true, "reextract_media": false}
	f := pg.newRunWithPayload(t, articleID, "article_reprocess", job)
	if _, err := newIntegrationProcessor(pg, ai.URL, extractor.URL).Run(context.Background(), f); err != nil {
		t.Fatalf("forced processing: %v", err)
	}
	if extractionCalls.Load() != 1 || analyzeCalls.Load() != 1 {
		t.Fatalf("forced processing should use one fresh extraction: extraction=%d analysis=%d", extractionCalls.Load(), analyzeCalls.Load())
	}
	var stored string
	if err := pg.admin.QueryRow(context.Background(), `SELECT content FROM `+pg.schema+`.articles WHERE id=$1`, articleID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != archive {
		t.Fatal("forced reprocessing replaced the longer archived body with a shorter extraction")
	}
}

func TestProcessorRunPostgresAlreadyClassifiedAdPersistsTerminalStateWithoutRefund(t *testing.T) {
	pg := newPipelinePG(t, false)
	const articleID = int64(727)
	pg.seedArticle(t, articleID)
	if _, err := pg.admin.Exec(context.Background(), `UPDATE `+pg.schema+`.articles SET processing_attempts=2,ad_processed=true,is_advertisement=true WHERE id=$1`, articleID); err != nil {
		t.Fatal(err)
	}
	var aiCalls atomic.Int32
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		aiCalls.Add(1)
		http.Error(w, "already-classified ad must not call AI", http.StatusInternalServerError)
	}))
	defer ai.Close()
	extractor, extractionCalls := newFixtureExtractor(t)
	receipt, err := newIntegrationProcessor(pg, ai.URL, extractor.URL).Run(context.Background(), pg.newRun(t, articleID))
	if err != nil {
		t.Fatalf("persist already-classified ad outcome: %v", err)
	}
	var attempts int
	var state, summary string
	var processed, adProcessed bool
	var isAd *bool
	if err := pg.admin.QueryRow(context.Background(), `SELECT processing_attempts,processing_state,processed,ad_processed,is_advertisement,COALESCE(summary,'') FROM `+pg.schema+`.articles WHERE id=$1`, articleID).
		Scan(&attempts, &state, &processed, &adProcessed, &isAd, &summary); err != nil {
		t.Fatal(err)
	}
	if attempts != 3 || state != "rejected" || !processed || !adProcessed || isAd == nil || !*isAd || summary != "" {
		t.Fatalf("already-classified ad state incorrect: attempts=%d state=%s processed=%v ad_processed=%v is_ad=%v summary=%q", attempts, state, processed, adProcessed, isAd, summary)
	}
	if aiCalls.Load() != 0 || extractionCalls.Load() != 0 {
		t.Fatalf("already-classified ad called a provider: ai=%d extractor=%d", aiCalls.Load(), extractionCalls.Load())
	}
	outcomes, ok := receipt["article_outcomes"].([]store.ArticleOutcome)
	if !ok || len(outcomes) != 1 || outcomes[0].State != "rejected" {
		t.Fatalf("already-classified ad receipt omitted terminal outcome: %#v", receipt["article_outcomes"])
	}
}

func TestProcessingHandlerPostgresCrossProcessReplayDoesNotRepeatAI(t *testing.T) {
	pg := newPipelinePG(t, false)
	const articleID = int64(730)
	pg.seedArticle(t, articleID)
	extractor, _ := newFixtureExtractor(t)
	f := pg.newRun(t, articleID)
	providerStarted := make(chan struct{}, 1)
	releaseProvider := make(chan struct{})
	var calls atomic.Int32
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request aiEnvelope
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "bad fixture request", http.StatusBadRequest)
			return
		}
		if answerFixtureAuxAI(t, w, request) {
			return
		}
		if request.Input["content"] != syntheticExtractedArticle {
			http.Error(w, "analysis did not use fresh extracted content", http.StatusUnprocessableEntity)
			return
		}
		calls.Add(1)
		providerStarted <- struct{}{}
		<-releaseProvider
		result := map[string]any{"summary": "One response for a replayed processing run.",
			"categories": []any{"technology"}, "is_advertisement": false}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(analysisResponse(request, result))
	}))
	defer ai.Close()
	processor := newIntegrationProcessor(pg, ai.URL, extractor.URL)
	first := httptest.NewServer(NewHandler(pg.db, processor, Config{Token: "fixture-processing-token"}).Routes())
	defer first.Close()
	second := httptest.NewServer(NewHandler(pg.db, processor, Config{Token: "fixture-processing-token"}).Routes())
	defer second.Close()
	body, err := json.Marshal(f.Envelope)
	if err != nil {
		t.Fatal(err)
	}
	post := func(endpoint string) int {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, endpoint+"/internal/v1/processing/runs", strings.NewReader(string(body)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer fixture-processing-token")
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}
	if got := post(first.URL); got != http.StatusOK {
		t.Fatalf("first run acceptance status=%d", got)
	}
	select {
	case <-providerStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("first processing instance did not reach the AI provider")
	}
	if got := post(second.URL); got != http.StatusOK {
		t.Fatalf("cross-process replay status=%d", got)
	}
	time.Sleep(100 * time.Millisecond)
	if got := calls.Load(); got != 1 {
		t.Fatalf("same run acquired a second provider call while first held its lock: %d", got)
	}
	close(releaseProvider)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var state string
		if err := pg.pool.QueryRow(context.Background(), `SELECT state FROM article_processing_runs WHERE id=$1::uuid`, f.RunID).Scan(&state); err == nil && state == "succeeded" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	var state string
	if err := pg.pool.QueryRow(context.Background(), `SELECT state FROM article_processing_runs WHERE id=$1::uuid`, f.RunID).Scan(&state); err != nil || state != "succeeded" {
		t.Fatalf("run did not finish successfully: state=%q err=%v", state, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("cross-process replay made %d provider calls", calls.Load())
	}
}

func TestHandlerCloseCancelsAndDrainsActiveRunBeforeStoreClose(t *testing.T) {
	pg := newPipelinePG(t, false)
	f := pg.newRun(t, 730)
	parent, cancelParent := context.WithCancel(context.Background())
	defer cancelParent()
	runner := &shutdownTestRunner{started: make(chan struct{}), returned: make(chan struct{})}
	handler := NewHandlerWithContext(parent, pg.db, runner, Config{Token: "fixture-processing-token"})
	if !handler.launch(f) {
		t.Fatal("handler refused the active run")
	}
	select {
	case <-runner.started:
	case <-time.After(3 * time.Second):
		t.Fatal("background runner did not start")
	}
	closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer closeCancel()
	if err := handler.Close(closeCtx); err != nil {
		t.Fatalf("handler did not drain canceled run: %v", err)
	}
	select {
	case <-runner.returned:
	default:
		t.Fatal("handler returned before the run observed cancellation")
	}
	var state string
	if err := pg.admin.QueryRow(context.Background(), `SELECT state FROM `+pg.schema+`.article_processing_runs WHERE id=$1::uuid`, f.RunID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "failed" {
		t.Fatalf("canceled active run was not finalized safely: %s", state)
	}
}

func TestProcessorRunPostgresNormalReceiptIsBoundedForLargeCycle(t *testing.T) {
	pg := newPipelinePG(t, false)
	const firstID int64 = 800
	const articleCount = 205
	for i := int64(0); i < articleCount; i++ {
		pg.seedArticle(t, firstID+i)
	}
	extractor, _ := newFixtureExtractor(t)
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request aiEnvelope
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "bad fixture request", http.StatusBadRequest)
			return
		}
		if answerFixtureAuxAI(t, w, request) {
			return
		}
		result := map[string]any{"summary": "Synthetic large-cycle summary.", "categories": []any{"technology"}, "is_advertisement": false}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(analysisResponse(request, result))
	}))
	defer ai.Close()
	processor := newIntegrationProcessor(pg, ai.URL, extractor.URL)
	processor.MaxWorkers = 4
	f := pg.newRunWithPayload(t, firstID, "news_processing", map[string]any{})
	receipt, err := processor.Run(context.Background(), f)
	if err != nil {
		t.Fatalf("large normal cycle: %v", err)
	}
	outcomes, ok := receipt["article_outcomes"].([]store.ArticleOutcome)
	if !ok || len(outcomes) != 20 || receipt["article_outcomes_total"] != articleCount || receipt["article_outcomes_omitted"] != articleCount-20 {
		t.Fatalf("normal receipt was not bounded accurately: outcomes=%d total=%v omitted=%v", len(outcomes), receipt["article_outcomes_total"], receipt["article_outcomes_omitted"])
	}
	wire, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if len(wire) >= 16*1024 {
		t.Fatalf("bounded normal receipt exceeds callback cap: %d bytes", len(wire))
	}
}

func TestProcessorRunPostgresReprocessFailedDryRunDoesNotRecoverClaimsOrExhaustedArticles(t *testing.T) {
	pg := newPipelinePG(t, false)
	const firstID int64 = 1500
	const articleCount = 21
	for i := int64(0); i < articleCount; i++ {
		pg.seedArticle(t, firstID+i)
	}
	overbudgetID := firstID + articleCount - 1
	if _, err := pg.admin.Exec(context.Background(), `UPDATE `+pg.schema+`.articles
		SET processing_attempts=3,processing_state='pending',next_attempt_at=now()-interval '1 second',processed=false
		WHERE id=$1`, overbudgetID); err != nil {
		t.Fatal(err)
	}
	oldRun := pg.newRun(t, firstID)
	if _, err := pg.admin.Exec(context.Background(), `UPDATE `+pg.schema+`.article_processing_runs SET state='failed',deadline_at=now()-interval '1 minute' WHERE id=$1::uuid`, oldRun.RunID); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.admin.Exec(context.Background(), `UPDATE `+pg.schema+`.background_jobs SET state='failed' WHERE id=$1::uuid`, oldRun.Envelope.JobID); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.admin.Exec(context.Background(), `INSERT INTO `+pg.schema+`.article_processing_items
		(run_id,article_id,article_attempt,input_fingerprint,claim_token,state,result)
		VALUES($1::uuid,$2,1,'synthetic-fingerprint','50000000-0000-4000-8000-000000000001','running','{}'::jsonb)`, oldRun.RunID, firstID); err != nil {
		t.Fatal(err)
	}
	extractor, extractionCalls := newFixtureExtractor(t)
	var aiCalls atomic.Int32
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		aiCalls.Add(1)
		http.Error(w, "dry run must not call AI", http.StatusInternalServerError)
	}))
	defer ai.Close()
	payload := map[string]any{"dry_run": true}
	f := pg.newRunWithPayload(t, firstID, "reprocess_failed", payload)
	receipt, err := newIntegrationProcessor(pg, ai.URL, extractor.URL).Run(context.Background(), f)
	if err != nil {
		t.Fatalf("reprocess_failed dry run: %v", err)
	}
	if receipt["status"] != "dry_run" || receipt["total_candidates"] != 20 || extractionCalls.Load() != 0 || aiCalls.Load() != 0 {
		t.Fatalf("unexpected dry-run result or provider calls: receipt=%#v extractor=%d ai=%d", receipt, extractionCalls.Load(), aiCalls.Load())
	}
	var attempts int
	var state string
	var processed bool
	if err := pg.admin.QueryRow(context.Background(), `SELECT processing_attempts,processing_state,processed FROM `+pg.schema+`.articles WHERE id=$1`, overbudgetID).Scan(&attempts, &state, &processed); err != nil {
		t.Fatal(err)
	}
	if attempts != 3 || state != "pending" || processed {
		t.Fatalf("dry run mutated exhausted candidate: attempts=%d state=%s processed=%v", attempts, state, processed)
	}
	var itemState string
	if err := pg.admin.QueryRow(context.Background(), `SELECT state FROM `+pg.schema+`.article_processing_items WHERE run_id=$1::uuid AND article_id=$2`, oldRun.RunID, firstID).Scan(&itemState); err != nil {
		t.Fatal(err)
	}
	if itemState != "running" {
		t.Fatalf("dry run recovered an old claim: state=%s", itemState)
	}
}

func TestProcessorRunPostgresReprocessFailedDefaultsToTwentyArticles(t *testing.T) {
	pg := newPipelinePG(t, false)
	const firstID int64 = 1600
	const articleCount = 25
	for i := int64(0); i < articleCount; i++ {
		id := firstID + i
		pg.seedArticle(t, id)
		if _, err := pg.admin.Exec(context.Background(), `UPDATE `+pg.schema+`.articles SET content=content||$2 WHERE id=$1`, id, fmt.Sprintf(" unique fixture body %d", id)); err != nil {
			t.Fatal(err)
		}
	}
	extractor, _ := newFixtureExtractor(t)
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request aiEnvelope
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "bad fixture request", http.StatusBadRequest)
			return
		}
		if answerFixtureAuxAI(t, w, request) {
			return
		}
		result := map[string]any{"summary": "Default limited summary.", "categories": []any{"technology"}, "is_advertisement": false}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(analysisResponse(request, result))
	}))
	defer ai.Close()
	processor := newIntegrationProcessor(pg, ai.URL, extractor.URL)
	processor.MaxWorkers = 4
	if _, err := processor.Run(context.Background(), pg.newRunWithPayload(t, firstID, "reprocess_failed", map[string]any{})); err != nil {
		t.Fatalf("default-limited reprocess_failed: %v", err)
	}
	var processed, pending int
	if err := pg.admin.QueryRow(context.Background(), `SELECT count(*) FILTER (WHERE processing_attempts=1),count(*) FILTER (WHERE processing_attempts=0) FROM `+pg.schema+`.articles WHERE id >= $1 AND id < $2`, firstID, firstID+articleCount).Scan(&processed, &pending); err != nil {
		t.Fatal(err)
	}
	if processed != 20 || pending != 5 {
		t.Fatalf("reprocess_failed default limit was not 20: processed=%d pending=%d", processed, pending)
	}
	processor.CycleMax = 2
	if _, err := processor.Run(context.Background(), pg.newRunWithPayload(t, firstID, "reprocess_failed", map[string]any{"limit": 20})); err != nil {
		t.Fatalf("reprocess_failed cycle cap: %v", err)
	}
	if err := pg.admin.QueryRow(context.Background(), `SELECT count(*) FILTER (WHERE processing_attempts=1),count(*) FILTER (WHERE processing_attempts=0) FROM `+pg.schema+`.articles WHERE id >= $1 AND id < $2`, firstID, firstID+articleCount).Scan(&processed, &pending); err != nil {
		t.Fatal(err)
	}
	if processed != 22 || pending != 3 {
		t.Fatalf("canonical limit overrode the global cycle cap: processed=%d pending=%d", processed, pending)
	}
}

func TestProcessorRunPostgresSelectedReceiptIncludesNotDueRowsButNoMissingFabrication(t *testing.T) {
	pg := newPipelinePG(t, false)
	const dueID int64 = 840
	const futureID int64 = 841
	const missingID int64 = 842
	pg.seedArticle(t, dueID)
	pg.seedArticle(t, futureID)
	if _, err := pg.admin.Exec(context.Background(), `UPDATE `+pg.schema+`.articles SET processing_attempts=1,processing_state='retry_wait',next_attempt_at=now()+interval '1 hour',last_processing_error='previous_retry' WHERE id=$1`, futureID); err != nil {
		t.Fatal(err)
	}
	extractor, _ := newFixtureExtractor(t)
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request aiEnvelope
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "bad fixture request", http.StatusBadRequest)
			return
		}
		if answerFixtureAuxAI(t, w, request) {
			return
		}
		result := map[string]any{"summary": "Synthetic selected summary.", "categories": []any{"technology"}, "is_advertisement": false}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(analysisResponse(request, result))
	}))
	defer ai.Close()
	payload := map[string]any{"article_ids": []int64{dueID, futureID, missingID}, "force": true}
	f := pg.newRunWithPayload(t, dueID, "article_reprocess", payload)
	receipt, err := newIntegrationProcessor(pg, ai.URL, extractor.URL).Run(context.Background(), f)
	if err != nil {
		t.Fatalf("selected article processing: %v", err)
	}
	outcomes, ok := receipt["article_outcomes"].([]store.ArticleOutcome)
	if !ok || len(outcomes) != 2 || receipt["status"] != "incomplete" || receipt["settled"] != false || receipt["retryable"] != true || receipt["article_outcomes_total"] != 2 {
		t.Fatalf("selected receipt omitted not-due state or fabricated a missing row: %#v", receipt)
	}
	if outcomes[0].ArticleID != dueID || outcomes[0].State != "completed" || outcomes[1].ArticleID != futureID || outcomes[1].State != "retry_wait" {
		t.Fatalf("selected outcomes do not include due and not-due rows: %#v", outcomes)
	}
}

func TestProcessorRunPostgresRejectedCustomHTMLPersistsParsedMedia(t *testing.T) {
	pg := newPipelinePG(t, false)
	const articleID = int64(850)
	pg.seedArticle(t, articleID)
	if _, err := pg.pool.Exec(context.Background(), `INSERT INTO sources VALUES(1,'custom','Fixture'); UPDATE articles SET source_id=1 WHERE id=850`); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.admin.Exec(context.Background(), `UPDATE `+pg.schema+`.articles SET content=$2 WHERE id=$1`, articleID, `<img src="/archive.png" alt="Synthetic image">`); err != nil {
		t.Fatal(err)
	}
	extractor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request map[string]any
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "invalid extractor request", http.StatusBadRequest)
			return
		}
		requestID, _ := request["request_id"].(string)
		rawURL, _ := request["url"].(string)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"contract_version": "1", "request_id": requestID, "original_url": rawURL,
			"final_url": rawURL, "outcome": "rejected",
			"error":  map[string]any{"code": "no_content", "retryable": false},
			"result": map[string]any{"content": "", "media": []any{}},
		})
	}))
	defer extractor.Close()
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "AI should not run after rejected source content", http.StatusInternalServerError)
	}))
	defer ai.Close()
	if _, err := newIntegrationProcessor(pg, ai.URL, extractor.URL).Run(context.Background(), pg.newRun(t, articleID)); err != nil {
		t.Fatalf("rejected HTML processing: %v", err)
	}
	var media []map[string]any
	if err := pg.admin.QueryRow(context.Background(), `SELECT media_files FROM `+pg.schema+`.articles WHERE id=$1`, articleID).Scan(&media); err != nil {
		t.Fatal(err)
	}
	if len(media) != 1 || media[0]["url"] != "https://example.test/archive.png" || media[0]["alt_text"] != "Synthetic image" {
		t.Fatalf("parsed media was not saved on rejected article: %#v", media)
	}
}

func TestProcessorRunPostgresOversizedOrdinaryHTMLRejectsBeforeMediaParsing(t *testing.T) {
	pg := newPipelinePG(t, false)
	const articleID = int64(855)
	pg.seedArticle(t, articleID)
	oversized := `<img src="/too-large.png" alt="Do not retain">` + strings.Repeat("x", 11000)
	if _, err := pg.admin.Exec(context.Background(), `UPDATE `+pg.schema+`.articles SET content=$2 WHERE id=$1`, articleID, oversized); err != nil {
		t.Fatal(err)
	}
	extractor, extractionCalls := newFixtureExtractor(t)
	var aiCalls atomic.Int32
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		aiCalls.Add(1)
		http.Error(w, "AI should not run for oversized input", http.StatusInternalServerError)
	}))
	defer ai.Close()
	processor := newIntegrationProcessor(pg, ai.URL, extractor.URL)
	if _, err := processor.Run(context.Background(), pg.newRun(t, articleID)); err != nil {
		t.Fatalf("oversized ordinary input: %v", err)
	}
	if extractionCalls.Load() != 0 || aiCalls.Load() != 0 {
		t.Fatalf("oversized input reached external services: extractor=%d ai=%d", extractionCalls.Load(), aiCalls.Load())
	}
	var media []map[string]any
	var state, lastError string
	if err := pg.admin.QueryRow(context.Background(), `SELECT media_files,processing_state,last_processing_error FROM `+pg.schema+`.articles WHERE id=$1`, articleID).Scan(&media, &state, &lastError); err != nil {
		t.Fatal(err)
	}
	if len(media) != 0 || state != "rejected" || lastError != "resource_limit" {
		t.Fatalf("oversized article media was parsed or not resource-rejected: media=%#v state=%s error=%s", media, state, lastError)
	}
}

func TestProcessorRunPostgresExistingMediaIsPreserved(t *testing.T) {
	pg := newPipelinePG(t, false)
	const articleID = int64(851)
	pg.seedArticle(t, articleID)
	existing := `[{"type":"image","url":"https://example.test/existing.jpg"},{"type":"audio","url":"https://example.test/voice.mp3","source":"direct_audio"}]`
	if _, err := pg.admin.Exec(context.Background(), `INSERT INTO `+pg.schema+`.sources(id,source_type,name) VALUES(1,'telegram','Synthetic Telegram')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.admin.Exec(context.Background(), `UPDATE `+pg.schema+`.articles SET source_id=1,media_files=$2::jsonb WHERE id=$1`, articleID, existing); err != nil {
		t.Fatal(err)
	}
	extractor, extractionCalls := newFixtureExtractor(t)
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request aiEnvelope
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "bad fixture request", http.StatusBadRequest)
			return
		}
		if answerFixtureAuxAI(t, w, request) {
			return
		}
		result := map[string]any{"summary": "Synthetic preserved media summary.", "categories": []any{"technology"}, "is_advertisement": false}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(analysisResponse(request, result))
	}))
	defer ai.Close()
	if _, err := newIntegrationProcessor(pg, ai.URL, extractor.URL).Run(context.Background(), pg.newRun(t, articleID)); err != nil {
		t.Fatalf("existing media processing: %v", err)
	}
	var media []map[string]any
	var evidence *string
	if err := pg.admin.QueryRow(context.Background(), `SELECT media_files,media_evidence::text FROM `+pg.schema+`.articles WHERE id=$1`, articleID).Scan(&media, &evidence); err != nil {
		t.Fatal(err)
	}
	if extractionCalls.Load() != 1 || len(media) != 2 || media[0]["url"] != "https://example.test/existing.jpg" ||
		media[1]["url"] != "https://example.test/voice.mp3" || media[1]["type"] != "audio" || evidence != nil {
		t.Fatalf("existing Telegram attachments or their projection changed: calls=%d media_count=%d evidence_written=%t", extractionCalls.Load(), len(media), evidence != nil)
	}
}

func TestProcessorRunPostgresSummaryClassificationSkipsMediaParsing(t *testing.T) {
	pg := newPipelinePG(t, false)
	const articleID = int64(852)
	pg.seedArticle(t, articleID)
	if _, err := pg.admin.Exec(context.Background(), `UPDATE `+pg.schema+`.articles SET content=$2,summary='Existing bounded summary.',summary_processed=true WHERE id=$1`, articleID, `<img src="/unused.png" alt="Unused">`+strings.Repeat("x", 12000)); err != nil {
		t.Fatal(err)
	}
	extractor, extractionCalls := newFixtureExtractor(t)
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request aiEnvelope
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "bad fixture request", http.StatusBadRequest)
			return
		}
		if request.Operation != "analyze" {
			if answerFixtureAuxAI(t, w, request) {
				return
			}
		}
		result := map[string]any{"categories": []any{"technology"}, "is_advertisement": false}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(analysisResponse(request, result))
	}))
	defer ai.Close()
	if _, err := newIntegrationProcessor(pg, ai.URL, extractor.URL).Run(context.Background(), pg.newRun(t, articleID)); err != nil {
		t.Fatalf("summary-only processing: %v", err)
	}
	if extractionCalls.Load() != 0 {
		t.Fatalf("summary-only article unexpectedly extracted: %d", extractionCalls.Load())
	}
	var media []map[string]any
	if err := pg.admin.QueryRow(context.Background(), `SELECT media_files FROM `+pg.schema+`.articles WHERE id=$1`, articleID).Scan(&media); err != nil {
		t.Fatal(err)
	}
	if len(media) != 0 {
		t.Fatalf("summary-only article parsed media from unused source body: %#v", media)
	}
}

func TestProcessorRunPostgresOversizedForceArchiveSkipsMediaParsing(t *testing.T) {
	pg := newPipelinePG(t, false)
	const articleID = int64(853)
	pg.seedArticle(t, articleID)
	archive := `<img src="/archive.png" alt="Do not retain">` + strings.Repeat("x", 11000)
	if _, err := pg.admin.Exec(context.Background(), `UPDATE `+pg.schema+`.articles SET content=$2 WHERE id=$1`, articleID, archive); err != nil {
		t.Fatal(err)
	}
	extractor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request map[string]any
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "invalid extractor request", http.StatusBadRequest)
			return
		}
		requestID, _ := request["request_id"].(string)
		rawURL, _ := request["url"].(string)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"contract_version": "1", "request_id": requestID, "original_url": rawURL,
			"final_url": rawURL, "outcome": "success",
			"result": map[string]any{"content": syntheticExtractedArticle, "media": []any{}, "method": "source_content"},
		})
	}))
	defer extractor.Close()
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request aiEnvelope
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "bad fixture request", http.StatusBadRequest)
			return
		}
		if answerFixtureAuxAI(t, w, request) {
			return
		}
		result := map[string]any{"summary": "Fresh forced summary.", "categories": []any{"technology"}, "is_advertisement": false}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(analysisResponse(request, result))
	}))
	defer ai.Close()
	if _, err := newIntegrationProcessor(pg, ai.URL, extractor.URL).Run(context.Background(), pg.newRunWithPayload(t, articleID, "article_reprocess", map[string]any{"article_ids": []int64{articleID}, "force": true})); err != nil {
		t.Fatalf("forced refresh with oversized archive: %v", err)
	}
	var media []map[string]any
	if err := pg.admin.QueryRow(context.Background(), `SELECT media_files FROM `+pg.schema+`.articles WHERE id=$1`, articleID).Scan(&media); err != nil {
		t.Fatal(err)
	}
	if len(media) != 0 {
		t.Fatalf("oversized archive media was parsed during force refresh: %#v", media)
	}
}

func TestSelectedRunGETSanitizesLegacyErrorsAndStaysBounded(t *testing.T) {
	pg := newPipelinePG(t, false)
	const firstID int64 = 1200
	const articleCount = 100
	requested := make([]int64, 0, articleCount)
	legacyError := strings.Repeat("private legacy detail ", 100)
	for i := int64(0); i < articleCount; i++ {
		id := firstID + i
		pg.seedArticle(t, id)
		requested = append(requested, id)
		if _, err := pg.admin.Exec(context.Background(), `UPDATE `+pg.schema+`.articles
			SET processing_state='retry_wait',processing_attempts=1,next_attempt_at=now()+interval '1 hour',last_processing_error=$2
			WHERE id=$1`, id, legacyError); err != nil {
			t.Fatal(err)
		}
	}
	f := pg.newRunWithPayload(t, firstID, "article_reprocess", map[string]any{"article_ids": requested})
	outcomes, err := pg.db.ArticleOutcomes(context.Background(), requested)
	if err != nil {
		t.Fatal(err)
	}
	if len(outcomes) != articleCount || outcomes[0].Reason == nil || *outcomes[0].Reason != "other" {
		t.Fatalf("legacy error was not projected to a finite receipt code: count=%d reason=%v", len(outcomes), outcomes[0].Reason)
	}
	var stored string
	if err := pg.admin.QueryRow(context.Background(), `SELECT last_processing_error FROM `+pg.schema+`.articles WHERE id=$1`, firstID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != legacyError {
		t.Fatal("receipt projection changed the stored legacy error")
	}
	receipt := map[string]any{
		"status": "incomplete", "success": false, "settled": false, "retryable": true,
		"article_outcomes": outcomes, "article_outcomes_total": len(outcomes), "article_outcomes_omitted": 0,
	}
	if err := pg.db.FinishRun(context.Background(), f, receipt); err != nil {
		t.Fatalf("persist bounded selected receipt: %v", err)
	}
	handler := NewHandler(pg.db, nil, Config{Token: "fixture-token"})
	req := httptest.NewRequest(http.MethodGet, "/internal/v1/processing/runs/"+f.RunID, nil)
	req.Header.Set("Authorization", "Bearer fixture-token")
	res := httptest.NewRecorder()
	handler.Routes().ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("GET run returned %d: %s", res.Code, res.Body.String())
	}
	if res.Body.Len() >= 16*1024 {
		t.Fatalf("full GET run response exceeds callback limit: %d bytes", res.Body.Len())
	}
	if strings.Contains(res.Body.String(), "private legacy detail") {
		t.Fatal("full GET run response exposed a stored legacy error")
	}
}

func TestPostgresLocalizationRetryDoesNotConsumeArticleAttempt(t *testing.T) {
	pg := newPipelinePG(t, false)
	ctx := context.Background()
	pg.seedArticle(t, 91)
	f := pg.newRun(t, 91)
	_, err := pg.admin.Exec(ctx, `CREATE TABLE `+pg.schema+`.article_localizations(article_id bigint,locale text,title text,summary text,input_fingerprint text,prompt_version text,model text,status text,attempts integer,next_retry_at timestamp,last_error text,updated_at timestamp DEFAULT now(),PRIMARY KEY(article_id,locale)); UPDATE `+pg.schema+`.articles SET title='Русский заголовок',summary='Русский текст',summary_processed=true,category_processed=true,ad_processed=true,processing_attempts=1,processing_state='completed',processed=true WHERE id=91; INSERT INTO `+pg.schema+`.article_localizations VALUES(91,'sr-Latn','','','aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa','article-v2','test','retry_wait',1,now()-interval '1 minute','invalid_localization',now())`)
	if err != nil {
		t.Fatal(err)
	}
	a, fp, found, err := pg.db.ClaimLocalizationRetry(ctx, f, 3, time.Minute)
	if err != nil || !found {
		t.Fatalf("claim retry: found=%v error=%v", found, err)
	}
	if err = pg.db.SaveLocalizationRetry(ctx, f, a, fp, "Naslov", "Sažetak", "article-v2", "test", true, 3); err != nil {
		t.Fatal(err)
	}
	var attempts, localeAttempts int
	var title, summary, status string
	err = pg.admin.QueryRow(ctx, `SELECT a.processing_attempts,a.title,a.summary,l.attempts,l.status FROM `+pg.schema+`.articles a JOIN `+pg.schema+`.article_localizations l ON l.article_id=a.id WHERE a.id=91`).Scan(&attempts, &title, &summary, &localeAttempts, &status)
	if err != nil {
		t.Fatal(err)
	}
	if attempts != 1 || title != "Русский заголовок" || summary != "Русский текст" || localeAttempts != 2 || status != "completed" {
		t.Fatal("retry changed the article or failed to persist locale")
	}
}

func TestPostgresBilingualPersistenceAndStaleFence(t *testing.T) {
	pg := newPipelinePG(t, false)
	ctx := context.Background()
	pg.seedArticle(t, 92)
	f := pg.newRun(t, 92)
	_, err := pg.admin.Exec(ctx, `CREATE TABLE `+pg.schema+`.article_localizations(article_id bigint,locale text,title text,summary text,input_fingerprint text,prompt_version text,model text,status text,attempts integer,next_retry_at timestamp,last_error text,updated_at timestamp DEFAULT now(),PRIMARY KEY(article_id,locale)); UPDATE `+pg.schema+`.articles SET category_processed=true,ad_processed=true WHERE id=92`)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := pg.db.SelectDue(ctx, f, 1, 0, []int64{92}, nil, nil, 3)
	if err != nil || len(rows) != 1 {
		t.Fatal("select fixture")
	}
	a := rows[0]
	attempt, fp, token, err := pg.db.ClaimArticle(ctx, f, a, false, time.Minute, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	data := map[string]any{"analysis_version": 2, "localizations": map[string]any{"ru": map[string]any{"title": "Русский заголовок", "summary": "Русский текст"}, "sr-Latn": map[string]any{"title": "", "summary": ""}}, "categories": []any{"Tech"}, "is_advertisement": false}
	out := AnalyzeOutcome(data, false, true, true)
	err = pg.db.SaveOutcome(ctx, f, a, attempt, token, fp, store.Persisted{State: "completed", Fields: out.Fields, Attempts: attempt, Processed: true})
	if err != nil {
		t.Fatal(err)
	}
	var title, summary, ruStatus, srStatus string
	var articleAttempts int
	err = pg.admin.QueryRow(ctx, `SELECT a.title,a.summary,a.processing_attempts,ru.status,sr.status FROM `+pg.schema+`.articles a JOIN `+pg.schema+`.article_localizations ru ON ru.article_id=a.id AND ru.locale='ru' JOIN `+pg.schema+`.article_localizations sr ON sr.article_id=a.id AND sr.locale='sr-Latn' WHERE a.id=92`).Scan(&title, &summary, &articleAttempts, &ruStatus, &srStatus)
	if err != nil {
		t.Fatal(err)
	}
	if title != "Русский заголовок" || summary != "Русский текст" || articleAttempts != 1 || ruStatus != "completed" || srStatus != "retry_wait" {
		t.Fatal("unexpected locale projection or state")
	}
	if err = pg.db.SaveOutcome(ctx, f, a, attempt, token, fp, store.Persisted{State: "completed", Fields: out.Fields, Attempts: attempt, Processed: true}); err == nil {
		t.Fatal("stale claim accepted")
	}
}

func TestProcessorRunPostgresRSSRetainsOnlyFeedMedia(t *testing.T) {
	for _, tc := range []struct {
		name, source, media string
		count               int
	}{
		{"rss_empty", "rss", `[]`, 0},
		{"rss_feed", "rss", `[{"type":"image","source":"rss_feed","url":"https://example.test/feed1.jpg"},{"type":"image","source":"rss_feed","url":"https://example.test/feed2.png"}]`, 2},
		{"custom_page", "custom", `[]`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pg := newPipelinePG(t, false)
			const id = int64(900)
			pg.seedArticle(t, id)
			if _, err := pg.pool.Exec(context.Background(), `INSERT INTO sources VALUES(1,$1,'Fixture')`, tc.source); err != nil {
				t.Fatal(err)
			}
			if _, err := pg.pool.Exec(context.Background(), `UPDATE articles SET source_id=1,media_files=$1,content=content||'<img src="https://example.test/page-inline.jpg">' WHERE id=900`, tc.media); err != nil {
				t.Fatal(err)
			}
			extractor, calls := newFixtureExtractor(t)
			ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request aiEnvelope
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
					return
				}
				if answerFixtureAuxAI(t, w, request) {
					return
				}
				_ = json.NewEncoder(w).Encode(analysisResponse(request, map[string]any{"summary": "Synthetic fixture summary.", "categories": []any{"technology"}, "is_advertisement": false}))
			}))
			defer ai.Close()
			if _, err := newIntegrationProcessor(pg, ai.URL, extractor.URL).Run(context.Background(), pg.newRun(t, id)); err != nil {
				t.Fatal(err)
			}
			var media []map[string]any
			var image *string
			var state string
			if err := pg.pool.QueryRow(context.Background(), `SELECT media_files,image_url,processing_state FROM articles WHERE id=900`).Scan(&media, &image, &state); err != nil {
				t.Fatal(err)
			}
			if state != "completed" || calls.Load() != 1 || len(media) != tc.count {
				t.Fatalf("state=%s extraction=%d media=%#v", state, calls.Load(), media)
			}
			if tc.source == "rss" {
				if image != nil {
					t.Fatal("page image was added to RSS article")
				}
				for i, m := range media {
					if m["source"] != "rss_feed" || m["url"] != []string{"https://example.test/feed1.jpg", "https://example.test/feed2.png"}[i] {
						t.Fatalf("feed media changed: %#v", media)
					}
				}
			} else if image == nil || *image != "https://example.test/synthetic.jpg" {
				t.Fatal("custom page image behavior changed")
			}
		})
	}
}

func TestProcessorPostgresAccessRefusal(t *testing.T) {
	for _, source := range []string{"rss", "telegram"} {
		t.Run(source, func(t *testing.T) {
			pg := newPipelinePG(t, false)
			const id = int64(908)
			pg.seedArticle(t, id)
			if _, err := pg.pool.Exec(t.Context(), `INSERT INTO sources VALUES (1,$1,'Fixture')`, source); err != nil {
				t.Fatal("source fixture")
			}
			if _, err := pg.pool.Exec(t.Context(), `UPDATE articles SET source_id=1,content=$1 WHERE id=$2`, syntheticExtractedArticle, id); err != nil {
				t.Fatal("body fixture")
			}
			extractor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req map[string]any
				json.NewDecoder(r.Body).Decode(&req)
				json.NewEncoder(w).Encode(map[string]any{"contract_version": "1", "request_id": req["request_id"], "original_url": req["url"], "outcome": "failed", "error": map[string]any{"code": "native_browser_http_rejected", "upstream_status": 403, "retryable": false}})
			}))
			defer extractor.Close()
			ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req aiEnvelope
				json.NewDecoder(r.Body).Decode(&req)
				result := map[string]any{"recorded": true}
				if req.Operation == "analyze" {
					if req.Input["content"] != syntheticExtractedArticle {
						t.Error("wrong analysis body")
					}
					result = map[string]any{"summary": "Fixture summary.", "categories": []any{"technology"}, "is_advertisement": false}
				}
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(analysisResponse(req, result))
			}))
			defer ai.Close()
			if _, err := newIntegrationProcessor(pg, ai.URL, extractor.URL).Run(t.Context(), pg.newRun(t, id)); err != nil {
				t.Fatal("processing failed")
			}
			var ok bool
			if err := pg.pool.QueryRow(t.Context(), `SELECT processing_state='completed' AND COALESCE(telegram_context->>'source_unverified','false')=$1 FROM articles WHERE id=$2`, fmt.Sprint(source == "telegram"), id).Scan(&ok); err != nil || !ok {
				t.Fatal("incorrect fallback state")
			}
		})
	}
}
