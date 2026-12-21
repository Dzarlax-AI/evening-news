package webbackend

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-domain/topicshadow"
	"github.com/jackc/pgx/v5"
)

const (
	relatedCandidateLimit = 32
	relatedScoreThreshold = 0.65
	relatedTokenTTL       = 60 * time.Minute
	relatedTokenDomain    = "related-news-feedback-token-v1"
)

var (
	errRelatedTokenInvalid = errors.New("invalid feedback token")
	errRelatedTokenExpired = errors.New("feedback token expired")
)

// RelatedNeighborReader is the narrow read-only Qdrant lookup boundary used by
// related-article recommendations.
type RelatedNeighborReader interface {
	RelatedNeighbors(ctx context.Context, pointID string, fetchedAt time.Time, limit int, scoreThreshold float64) ([]topicshadow.SemanticNeighbor, error)
}

// DeriveRelatedTokenKey derives an isolated HMAC signing key for pair tokens
// from an existing service secret (NEWS_CREDENTIAL_KEY in managed mode, or
// WEB_BACKEND_TOKEN in standalone mode).
func DeriveRelatedTokenKey(secret []byte) []byte {
	if len(secret) == 0 {
		return nil
	}
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(relatedTokenDomain))
	return mac.Sum(nil)
}

func (s *Server) nowUTC() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func signRelatedToken(key []byte, sourceID, relatedID int64, score float64, exp time.Time) (string, error) {
	if len(key) == 0 || sourceID < 1 || relatedID < 1 || sourceID == relatedID || math.IsNaN(score) || math.IsInf(score, 0) || score < -1 || score > 1 {
		return "", errRelatedTokenInvalid
	}
	payload := fmt.Sprintf("v1:%d:%d:%s:%d", sourceID, relatedID, strconv.FormatFloat(score, 'f', 6, 64), exp.UTC().Unix())
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(payload))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return payload + ":" + sig, nil
}

func verifyRelatedToken(key []byte, token string, expectedSourceID, expectedRelatedID int64, now time.Time) (float64, error) {
	if len(key) == 0 || expectedSourceID < 1 || expectedRelatedID < 1 || expectedSourceID == expectedRelatedID {
		return 0, errRelatedTokenInvalid
	}
	if len(token) == 0 || len(token) > 256 {
		return 0, errRelatedTokenInvalid
	}
	parts := strings.Split(token, ":")
	if len(parts) != 6 || parts[0] != "v1" {
		return 0, errRelatedTokenInvalid
	}
	payload := strings.Join(parts[:5], ":")
	givenSig, err := base64.RawURLEncoding.DecodeString(parts[5])
	if err != nil || len(givenSig) != sha256.Size {
		return 0, errRelatedTokenInvalid
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(payload))
	if !hmac.Equal(mac.Sum(nil), givenSig) {
		return 0, errRelatedTokenInvalid
	}
	sourceID, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || sourceID != expectedSourceID {
		return 0, errRelatedTokenInvalid
	}
	relatedID, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || relatedID != expectedRelatedID {
		return 0, errRelatedTokenInvalid
	}
	score, err := strconv.ParseFloat(parts[3], 64)
	if err != nil || math.IsNaN(score) || math.IsInf(score, 0) || score < -1 || score > 1 {
		return 0, errRelatedTokenInvalid
	}
	expUnix, err := strconv.ParseInt(parts[4], 10, 64)
	if err != nil || expUnix <= 0 {
		return 0, errRelatedTokenInvalid
	}
	nowUnix := now.UTC().Unix()
	if nowUnix > expUnix {
		return 0, errRelatedTokenExpired
	}
	if expUnix > nowUnix+int64((relatedTokenTTL+2*time.Minute).Seconds()) {
		return 0, errRelatedTokenInvalid
	}
	return score, nil
}

type relatedCandidate struct {
	ArticleID int64   `json:"article_id"`
	Score     float64 `json:"score"`
	Token     string  `json:"token"`
}

func (s *Server) relatedArticles(w http.ResponseWriter, r *http.Request) {
	sourceID, err := strconv.ParseInt(r.PathValue("articleID"), 10, 64)
	if err != nil || sourceID < 1 {
		reject(w, 422, "Invalid article ID")
		return
	}
	if s.Pool == nil {
		reject(w, 503, "Domain database is unavailable")
		return
	}
	if s.Related == nil || len(s.RelatedTokenKey) == 0 {
		write(w, 200, map[string]any{"candidates": []relatedCandidate{}})
		return
	}

	var claimToken *string
	var hasReceipt, anyReceipt bool
	var title, summary, processingState *string
	var fetchedAt *time.Time
	var isAd *bool
	err = s.Pool.QueryRow(r.Context(), `
		SELECT i.claim_token::text,
		       i.ready_at IS NOT NULL,
		       EXISTS (SELECT 1 FROM topic_shadow_inputs i2 WHERE i2.article_id = a.id),
		       a.title,
		       a.summary,
		       COALESCE(a.fetched_at AT TIME ZONE 'UTC', i.fetched_at, i.ready_at),
		       a.processing_state,
		       a.is_advertisement
		FROM articles a
		LEFT JOIN topic_shadow_inputs i
		  ON i.article_id = a.id AND i.claim_token = a.completed_processing_claim
		WHERE a.id = $1`, sourceID).Scan(
		&claimToken, &hasReceipt, &anyReceipt, &title, &summary, &fetchedAt, &processingState, &isAd,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		write(w, 200, map[string]any{"candidates": []relatedCandidate{}})
		return
	}
	if err != nil {
		reject(w, 503, "Domain database is unavailable")
		return
	}
	if processingState == nil || *processingState != "completed" || (isAd != nil && *isAd) ||
		title == nil || strings.TrimSpace(*title) == "" ||
		summary == nil || strings.TrimSpace(*summary) == "" ||
		fetchedAt == nil || fetchedAt.IsZero() {
		write(w, 200, map[string]any{"candidates": []relatedCandidate{}})
		return
	}

	var sourceClaim string
	switch {
	case hasReceipt && claimToken != nil && *claimToken != "":
		sourceClaim = *claimToken
	case !anyReceipt:
		sourceClaim = topicshadow.LegacySnapshotClaim
	default:
		// An active topic_shadow_inputs receipt exists for this article, so a
		// legacy snapshot point must not substitute for it.
		write(w, 200, map[string]any{"candidates": []relatedCandidate{}})
		return
	}

	pointID := topicshadow.BuildPointID(sourceID, sourceClaim, *title, *summary)
	neighbors, err := s.Related.RelatedNeighbors(r.Context(), pointID, fetchedAt.UTC(), relatedCandidateLimit, relatedScoreThreshold)
	if err != nil {
		reject(w, 503, "Related news index unavailable")
		return
	}
	if len(neighbors) == 0 {
		write(w, 200, map[string]any{"candidates": []relatedCandidate{}})
		return
	}

	seenIDs := make(map[int64]struct{}, len(neighbors))
	candidateIDs := make([]int64, 0, len(neighbors))
	for _, n := range neighbors {
		if n.ArticleID <= 0 || n.ArticleID == sourceID {
			continue
		}
		if _, ok := seenIDs[n.ArticleID]; ok {
			continue
		}
		seenIDs[n.ArticleID] = struct{}{}
		candidateIDs = append(candidateIDs, n.ArticleID)
	}
	if len(candidateIDs) == 0 {
		write(w, 200, map[string]any{"candidates": []relatedCandidate{}})
		return
	}

	rows, err := s.Pool.Query(r.Context(), `
		SELECT a.id,
		       i.claim_token::text,
		       i.ready_at IS NOT NULL,
		       EXISTS (SELECT 1 FROM topic_shadow_inputs i2 WHERE i2.article_id = a.id),
		       a.title,
		       a.summary,
		       a.processing_state,
		       a.is_advertisement
		FROM articles a
		LEFT JOIN topic_shadow_inputs i
		  ON i.article_id = a.id AND i.claim_token = a.completed_processing_claim
		WHERE a.id = ANY($1::bigint[])`, candidateIDs)
	if err != nil {
		reject(w, 503, "Domain database is unavailable")
		return
	}
	defer rows.Close()

	type expectedVersion struct {
		claim   string
		pointID string
	}
	verifiedVersions := make(map[int64]expectedVersion, len(candidateIDs))
	for rows.Next() {
		var id int64
		var cClaim, cTitle, cSummary, cState *string
		var cHasReceipt, cAnyReceipt bool
		var cIsAd *bool
		if scanErr := rows.Scan(&id, &cClaim, &cHasReceipt, &cAnyReceipt, &cTitle, &cSummary, &cState, &cIsAd); scanErr != nil {
			reject(w, 503, "Domain database is unavailable")
			return
		}
		if cState == nil || *cState != "completed" || (cIsAd != nil && *cIsAd) ||
			cTitle == nil || strings.TrimSpace(*cTitle) == "" ||
			cSummary == nil || strings.TrimSpace(*cSummary) == "" {
			continue
		}
		var claim string
		switch {
		case cHasReceipt && cClaim != nil && *cClaim != "":
			claim = *cClaim
		case !cAnyReceipt:
			claim = topicshadow.LegacySnapshotClaim
		default:
			continue
		}
		verifiedVersions[id] = expectedVersion{
			claim:   claim,
			pointID: topicshadow.BuildPointID(id, claim, *cTitle, *cSummary),
		}
	}
	if rows.Err() != nil {
		reject(w, 503, "Domain database is unavailable")
		return
	}

	bestByArticle := make(map[int64]float64, len(neighbors))
	for _, n := range neighbors {
		if n.ArticleID <= 0 || n.ArticleID == sourceID || n.Score < relatedScoreThreshold {
			continue
		}
		expected, ok := verifiedVersions[n.ArticleID]
		if !ok {
			continue
		}
		if n.Claim != expected.claim || n.VersionID != expected.pointID {
			continue
		}
		if prev, exists := bestByArticle[n.ArticleID]; !exists || n.Score > prev {
			bestByArticle[n.ArticleID] = n.Score
		}
	}

	exp := s.nowUTC().Add(relatedTokenTTL)
	candidates := make([]relatedCandidate, 0, len(bestByArticle))
	for articleID, score := range bestByArticle {
		token, signErr := signRelatedToken(s.RelatedTokenKey, sourceID, articleID, score, exp)
		if signErr != nil {
			continue
		}
		candidates = append(candidates, relatedCandidate{
			ArticleID: articleID,
			Score:     math.Round(score*1e6) / 1e6,
			Token:     token,
		})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].Score != candidates[j].Score {
			return candidates[i].Score > candidates[j].Score
		}
		return candidates[i].ArticleID < candidates[j].ArticleID
	})
	if len(candidates) > relatedCandidateLimit {
		candidates = candidates[:relatedCandidateLimit]
	}
	write(w, 200, map[string]any{"candidates": candidates})
}

func (s *Server) relatedFeedbackCreate(w http.ResponseWriter, r *http.Request) {
	sourceID, err := strconv.ParseInt(r.PathValue("articleID"), 10, 64)
	if err != nil || sourceID < 1 {
		reject(w, 422, "Invalid article ID")
		return
	}
	if s.Pool == nil {
		reject(w, 503, "Domain database is unavailable")
		return
	}
	if len(s.RelatedTokenKey) == 0 {
		reject(w, 503, "Feedback unavailable")
		return
	}
	data := readAll(r)
	if len(data) == 0 || len(data) > 2048 || hasNullField(data) {
		reject(w, 422, "Invalid feedback request")
		return
	}
	var req struct {
		RelatedArticleID int64  `json:"related_article_id"`
		Token            string `json:"token"`
	}
	if decodeObject(data, &req) != nil || req.RelatedArticleID < 1 || req.RelatedArticleID == sourceID || strings.TrimSpace(req.Token) == "" {
		reject(w, 422, "Invalid feedback request")
		return
	}
	score, err := verifyRelatedToken(s.RelatedTokenKey, strings.TrimSpace(req.Token), sourceID, req.RelatedArticleID, s.nowUTC())
	if err != nil {
		if errors.Is(err, errRelatedTokenExpired) {
			reject(w, 403, "Feedback token expired")
			return
		}
		reject(w, 403, "Invalid feedback token")
		return
	}

	ctx := r.Context()
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		reject(w, 503, "Domain database is unavailable")
		return
	}
	defer tx.Rollback(ctx)

	var visibleCount int
	err = tx.QueryRow(ctx, `
		SELECT count(*) FROM (
			SELECT id FROM articles
			WHERE id IN ($1, $2)
			  AND processing_state = 'completed'
			  AND is_advertisement IS NOT TRUE
			ORDER BY id
			FOR SHARE
		) AS eligible`, sourceID, req.RelatedArticleID).Scan(&visibleCount)
	if err != nil {
		reject(w, 503, "Domain database is unavailable")
		return
	}
	if visibleCount != 2 {
		reject(w, 404, "Article not found")
		return
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO related_news_feedback (source_article_id, related_article_id, similarity_score)
		VALUES ($1, $2, $3)
		ON CONFLICT (source_article_id, related_article_id) DO NOTHING`,
		sourceID, req.RelatedArticleID, score)
	if err != nil {
		reject(w, 503, "Domain database is unavailable")
		return
	}
	if err := tx.Commit(ctx); err != nil {
		reject(w, 503, "Domain database is unavailable")
		return
	}
	write(w, 200, map[string]any{"saved": true})
}

type relatedFeedbackItem struct {
	SourceArticleID    int64      `json:"source_article_id"`
	SourceTitle        string     `json:"source_title"`
	SourceName         string     `json:"source_name"`
	SourcePublishedAt  *time.Time `json:"source_published_at,omitempty"`
	SourceFetchedAt    *time.Time `json:"source_fetched_at,omitempty"`
	RelatedArticleID   int64      `json:"related_article_id"`
	RelatedTitle       string     `json:"related_title"`
	RelatedSourceName  string     `json:"related_source_name"`
	RelatedPublishedAt *time.Time `json:"related_published_at,omitempty"`
	RelatedFetchedAt   *time.Time `json:"related_fetched_at,omitempty"`
	SimilarityScore    float64    `json:"similarity_score"`
	CreatedAt          time.Time  `json:"created_at"`
}

func (s *Server) relatedFeedbackList(w http.ResponseWriter, r *http.Request) {
	if s.Pool == nil {
		reject(w, 503, "Domain database is unavailable")
		return
	}
	q := r.URL.Query()
	for key, vals := range q {
		if (key != "limit" && key != "offset") || len(vals) != 1 {
			reject(w, 422, "Invalid query")
			return
		}
	}
	limit := 50
	if raw := q.Get("limit"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > 100 {
			reject(w, 422, "Invalid limit")
			return
		}
		limit = v
	}
	offset := 0
	if raw := q.Get("offset"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 0 || v > 100000 {
			reject(w, 422, "Invalid offset")
			return
		}
		offset = v
	}

	ctx := r.Context()
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		reject(w, 503, "Domain database is unavailable")
		return
	}
	defer tx.Rollback(ctx)

	var total int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM related_news_feedback`).Scan(&total); err != nil {
		reject(w, 503, "Domain database is unavailable")
		return
	}

	rows, err := tx.Query(ctx, `
		SELECT f.source_article_id,
		       COALESCE(sa.title, ''),
		       COALESCE(ss.name, ''),
		       sa.published_at AT TIME ZONE 'UTC', sa.fetched_at AT TIME ZONE 'UTC',
		       f.related_article_id,
		       COALESCE(ra.title, ''),
		       COALESCE(rs.name, ''),
		       ra.published_at AT TIME ZONE 'UTC', ra.fetched_at AT TIME ZONE 'UTC',
		       f.similarity_score,
		       f.created_at
		FROM related_news_feedback f
		JOIN articles sa ON sa.id = f.source_article_id
		LEFT JOIN sources ss ON ss.id = sa.source_id
		JOIN articles ra ON ra.id = f.related_article_id
		LEFT JOIN sources rs ON rs.id = ra.source_id
		ORDER BY f.created_at DESC, f.source_article_id DESC, f.related_article_id DESC
		LIMIT $1 OFFSET $2`, limit, offset)
	if err != nil {
		reject(w, 503, "Domain database is unavailable")
		return
	}
	defer rows.Close()

	items := make([]relatedFeedbackItem, 0, limit)
	for rows.Next() {
		var item relatedFeedbackItem
		if scanErr := rows.Scan(
			&item.SourceArticleID, &item.SourceTitle, &item.SourceName, &item.SourcePublishedAt, &item.SourceFetchedAt,
			&item.RelatedArticleID, &item.RelatedTitle, &item.RelatedSourceName, &item.RelatedPublishedAt, &item.RelatedFetchedAt,
			&item.SimilarityScore, &item.CreatedAt,
		); scanErr != nil {
			reject(w, 503, "Domain database is unavailable")
			return
		}
		items = append(items, item)
	}
	if rows.Err() != nil {
		reject(w, 503, "Domain database is unavailable")
		return
	}
	if err := tx.Commit(ctx); err != nil {
		reject(w, 503, "Domain database is unavailable")
		return
	}
	write(w, 200, map[string]any{
		"total":  total,
		"limit":  limit,
		"offset": offset,
		"items":  items,
	})
}
