package webbackend

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-domain/migration"
	"github.com/Dzarlax-AI/evening-news/go-domain/topicshadow"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type relatedOKGuard struct{}

func (relatedOKGuard) Check(context.Context) error { return nil }

type fakeRelatedReader struct {
	fn        func(ctx context.Context, pointID string, fetchedAt time.Time, limit int, scoreThreshold float64) ([]topicshadow.SemanticNeighbor, error)
	callCount int
}

func (f *fakeRelatedReader) RelatedNeighbors(ctx context.Context, pointID string, fetchedAt time.Time, limit int, scoreThreshold float64) ([]topicshadow.SemanticNeighbor, error) {
	f.callCount++
	return f.fn(ctx, pointID, fetchedAt, limit, scoreThreshold)
}

func TestRelatedTokenSignVerifyAndExpiry(t *testing.T) {
	key := DeriveRelatedTokenKey([]byte("test-credential-key-material"))
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

	tok, err := signRelatedToken(key, 100, 200, 0.8123456, now.Add(relatedTokenTTL))
	if err != nil {
		t.Fatalf("sign failed: %v", err)
	}
	score, err := verifyRelatedToken(key, tok, 100, 200, now.Add(59*time.Minute))
	if err != nil || score != 0.812346 {
		t.Fatalf("verify valid token failed: score=%v err=%v", score, err)
	}
	if _, err := verifyRelatedToken(key, tok, 100, 201, now); !errors.Is(err, errRelatedTokenInvalid) {
		t.Fatalf("expected invalid token for mismatched related ID, got %v", err)
	}
	if _, err := verifyRelatedToken(key, tok, 101, 200, now); !errors.Is(err, errRelatedTokenInvalid) {
		t.Fatalf("expected invalid token for mismatched source ID, got %v", err)
	}
	if _, err := verifyRelatedToken(DeriveRelatedTokenKey([]byte("other-secret")), tok, 100, 200, now); !errors.Is(err, errRelatedTokenInvalid) {
		t.Fatalf("expected invalid token for wrong key, got %v", err)
	}
	if _, err := verifyRelatedToken(key, tok, 100, 200, now.Add(relatedTokenTTL+time.Second)); !errors.Is(err, errRelatedTokenExpired) {
		t.Fatalf("expected expired token error, got %v", err)
	}
	tampered := strings.Replace(tok, "0.812346", "0.990000", 1)
	if _, err := verifyRelatedToken(key, tampered, 100, 200, now); !errors.Is(err, errRelatedTokenInvalid) {
		t.Fatalf("expected tampered score to fail verification, got %v", err)
	}
}

func TestRelatedNewsAndFeedbackPostgres(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	schema := pgx.Identifier{"related_backend_" + strings.ToLower(rand.Text())}.Sanitize()
	adminPool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer adminPool.Close()
	if _, err := adminPool.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := adminPool.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Errorf("cleanup related feedback schema: %v", err)
		}
	}()

	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	if _, err := migration.Run(ctx, pool, true, false); err != nil {
		t.Fatalf("migrations failed: %v", err)
	}

	// Seed source, archive articles (without topic_shadow_inputs receipt, including
	// one with completed_processing_claim set), one active-receipt article, one ad,
	// and one unpublished article.
	activeClaim := "11111111-1111-4111-8111-111111111111"
	legacyClaim := "22222222-2222-4222-8222-222222222222"
	if _, err = pool.Exec(ctx, `INSERT INTO sources(id, name, source_type, url) VALUES
			(1, 'Источник А', 'rss', 'https://fixture.invalid/a'),
			(2, 'Источник Б', 'rss', 'https://fixture.invalid/b')`); err != nil {
		t.Fatalf("seed sources failed: %v", err)
	}
	if _, err = pool.Exec(ctx, `INSERT INTO articles(id, source_id, title, summary, url, published_at, fetched_at, processing_state, summary_processed, is_advertisement, completed_processing_claim) VALUES
			(10, 1, 'Архивная новость А', 'Резюме архивной А', 'https://fixture.invalid/10', '2026-10-18 10:00:00', '2026-10-18 10:05:00', 'completed', true, false, $1::uuid),
			(11, 2, 'Архивная новость Б', 'Резюме архивной Б', 'https://fixture.invalid/11', '2026-10-21 12:00:00', '2026-10-21 12:05:00', 'completed', true, false, NULL),
			(12, 2, 'Свежая с квитанцией', 'Резюме свежей статьи', 'https://fixture.invalid/12', '2026-10-22 14:00:00', '2026-10-22 14:05:00', 'completed', true, false, $2::uuid),
			(13, 2, 'Рекламная статья', 'Рекламное резюме', 'https://fixture.invalid/13', '2026-10-22 15:00:00', '2026-10-22 15:05:00', 'completed', true, true, NULL),
			(14, 2, 'Неопубликованная', 'Черновик', 'https://fixture.invalid/14', '2026-10-22 16:00:00', '2026-10-22 16:05:00', 'pending', false, false, NULL)`, legacyClaim, activeClaim); err != nil {
		t.Fatalf("seed articles failed: %v", err)
	}
	if _, err = pool.Exec(ctx, `INSERT INTO background_jobs(id,kind,payload,idempotency_key,state)
			VALUES ('10000000-0000-4000-8000-000000000001','news_processing','{}','related-test-fixture','succeeded')`); err != nil {
		t.Fatalf("seed background_jobs failed: %v", err)
	}
	if _, err = pool.Exec(ctx, `INSERT INTO article_processing_runs(id,job_id,attempt_generation,envelope_sha256,owner_id,
			worker_generation,backend_pid,executor_instance_id,deadline_at)
			VALUES ('10000000-0000-4000-8000-000000000002','10000000-0000-4000-8000-000000000001',1,
			repeat('a',64),'10000000-0000-4000-8000-000000000003',1,1,
			'10000000-0000-4000-8000-000000000004','2026-11-26')`); err != nil {
		t.Fatalf("seed processing runs failed: %v", err)
	}
	if _, err = pool.Exec(ctx, `INSERT INTO article_processing_items(run_id,article_id,article_attempt,input_fingerprint,claim_token,state,updated_at)
			VALUES ('10000000-0000-4000-8000-000000000002',12,1,repeat('a',64),$1::uuid,'completed','2026-10-22 14:07:00')`, activeClaim); err != nil {
		t.Fatalf("seed processing items failed: %v", err)
	}

	expectedSourcePoint := topicshadow.BuildPointID(10, topicshadow.LegacySnapshotClaim, "Архивная новость А", "Резюме архивной А")
	point11 := topicshadow.BuildPointID(11, topicshadow.LegacySnapshotClaim, "Архивная новость Б", "Резюме архивной Б")
	point12Active := topicshadow.BuildPointID(12, activeClaim, "Свежая с квитанцией", "Резюме свежей статьи")
	point12StaleSnapshot := topicshadow.BuildPointID(12, topicshadow.LegacySnapshotClaim, "Свежая с квитанцией", "Резюме свежей статьи")
	point13Ad := topicshadow.BuildPointID(13, topicshadow.LegacySnapshotClaim, "Рекламная статья", "Рекламное резюме")

	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	reader := &fakeRelatedReader{
		fn: func(_ context.Context, pointID string, _ time.Time, _ int, _ float64) ([]topicshadow.SemanticNeighbor, error) {
			if pointID != expectedSourcePoint {
				t.Errorf("expected legacy-shadow-snapshot pointID %s for article 10 (no receipt despite completed_processing_claim), got %s", expectedSourcePoint, pointID)
			}
			return []topicshadow.SemanticNeighbor{
				{VersionID: point11, ArticleID: 11, Claim: topicshadow.LegacySnapshotClaim, Score: 0.84},
				{VersionID: point12StaleSnapshot, ArticleID: 12, Claim: topicshadow.LegacySnapshotClaim, Score: 0.91}, // must be rejected: active receipt exists
				{VersionID: point12Active, ArticleID: 12, Claim: activeClaim, Score: 0.77},
				{VersionID: point13Ad, ArticleID: 13, Claim: topicshadow.LegacySnapshotClaim, Score: 0.88},          // must be rejected: ad
				{VersionID: "stale-point-id", ArticleID: 11, Claim: topicshadow.LegacySnapshotClaim, Score: 0.95},   // must be rejected: stale point
				{VersionID: expectedSourcePoint, ArticleID: 10, Claim: topicshadow.LegacySnapshotClaim, Score: 1.0}, // self
			}, nil
		},
	}

	srv := &Server{
		Guard:           relatedOKGuard{},
		Pool:            pool,
		Related:         reader,
		RelatedTokenKey: DeriveRelatedTokenKey([]byte("managed-key-fixture")),
		Now:             func() time.Time { return now },
	}
	handler := srv.Handler()

	// 1. Source article 10 (archive without receipt) resolves legacy snapshot and verifies neighbors.
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/internal/web/v1/articles/10/related", nil))
	if rec.Code != 200 {
		t.Fatalf("GET related status=%d body=%s", rec.Code, rec.Body.String())
	}
	var got struct {
		Candidates []relatedCandidate `json:"candidates"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Candidates) != 2 {
		t.Fatalf("expected 2 verified candidates (11 and 12 active), got %+v", got.Candidates)
	}
	if got.Candidates[0].ArticleID != 11 || got.Candidates[0].Score != 0.84 {
		t.Fatalf("unexpected first candidate: %+v", got.Candidates[0])
	}
	if got.Candidates[1].ArticleID != 12 || got.Candidates[1].Score != 0.77 {
		t.Fatalf("unexpected second candidate (must be active receipt score 0.77, not legacy snapshot 0.91): %+v", got.Candidates[1])
	}

	// 2. Ad source article 13 returns empty without calling Qdrant.
	callsBefore := reader.callCount
	recAd := httptest.NewRecorder()
	handler.ServeHTTP(recAd, httptest.NewRequest(http.MethodGet, "/internal/web/v1/articles/13/related", nil))
	if recAd.Code != 200 || reader.callCount != callsBefore {
		t.Fatalf("expected ad article to skip Qdrant, status=%d calls=%d->%d", recAd.Code, callsBefore, reader.callCount)
	}

	// 3. Submit valid feedback twice (idempotent), verify DB row and admin list.
	postBody, _ := json.Marshal(map[string]any{
		"related_article_id": 11,
		"token":              got.Candidates[0].Token,
	})
	for i := 0; i < 2; i++ {
		recPost := httptest.NewRecorder()
		handler.ServeHTTP(recPost, httptest.NewRequest(http.MethodPost, "/internal/web/v1/articles/10/related/feedback", bytes.NewReader(postBody)))
		if recPost.Code != 200 {
			t.Fatalf("POST feedback attempt %d failed: status=%d body=%s", i+1, recPost.Code, recPost.Body.String())
		}
	}

	// 4. Expired token rejected with 403.
	now = now.Add(relatedTokenTTL + time.Minute)
	recExp := httptest.NewRecorder()
	handler.ServeHTTP(recExp, httptest.NewRequest(http.MethodPost, "/internal/web/v1/articles/10/related/feedback", bytes.NewReader(postBody)))
	if recExp.Code != 403 {
		t.Fatalf("expected 403 for expired token, got %d body=%s", recExp.Code, recExp.Body.String())
	}

	// 5. Admin list returns the saved feedback with both titles, source names, and score.
	recList := httptest.NewRecorder()
	handler.ServeHTTP(recList, httptest.NewRequest(http.MethodGet, "/internal/web/v1/related-feedback?limit=10&offset=0", nil))
	if recList.Code != 200 {
		t.Fatalf("GET related-feedback status=%d body=%s", recList.Code, recList.Body.String())
	}
	var listResp struct {
		Total int                   `json:"total"`
		Items []relatedFeedbackItem `json:"items"`
	}
	if err := json.Unmarshal(recList.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if listResp.Total != 1 || len(listResp.Items) != 1 {
		t.Fatalf("expected 1 feedback row, got total=%d len=%d", listResp.Total, len(listResp.Items))
	}
	item := listResp.Items[0]
	if item.SourceArticleID != 10 || item.SourceTitle != "Архивная новость А" ||
		item.RelatedArticleID != 11 || item.RelatedTitle != "Архивная новость Б" ||
		item.SimilarityScore != 0.84 {
		t.Fatalf("unexpected feedback item: %+v", item)
	}

	recEmpty := httptest.NewRecorder()
	handler.ServeHTTP(recEmpty, httptest.NewRequest(http.MethodGet, "/internal/web/v1/related-feedback?limit=10&offset=10", nil))
	if recEmpty.Code != 200 || json.Unmarshal(recEmpty.Body.Bytes(), &listResp) != nil ||
		listResp.Total != 1 || len(listResp.Items) != 0 {
		t.Fatalf("unexpected out-of-range feedback page: %d %s", recEmpty.Code, recEmpty.Body.String())
	}

	now = now.Add(-relatedTokenTTL - time.Minute)
	if _, err := pool.Exec(ctx, "UPDATE articles SET is_advertisement = true WHERE id = 11"); err != nil {
		t.Fatal(err)
	}
	recHidden := httptest.NewRecorder()
	handler.ServeHTTP(recHidden, httptest.NewRequest(http.MethodPost, "/internal/web/v1/articles/10/related/feedback", bytes.NewReader(postBody)))
	if recHidden.Code != 404 {
		t.Fatalf("expected 404 for an ineligible duplicate, got %d", recHidden.Code)
	}
}
