package httpui

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-web/internal/backend"
	"github.com/Dzarlax-AI/evening-news/go-web/internal/repositories"
)

func TestRelatedRateLimiterAtCapacity(t *testing.T) {
	now := time.Now()
	limiter := newIPWindowLimiter(2, time.Minute, func() time.Time { return now })
	for i := range relatedRateMaxTrackedAddrs {
		if allowed, _ := limiter.Allow(strconv.Itoa(i)); !allowed {
			t.Fatalf("failed to track bucket %d", i)
		}
	}
	if allowed, _ := limiter.Allow("new"); allowed {
		t.Fatal("accepted a new address at capacity")
	}
	if allowed, _ := limiter.Allow("0"); !allowed {
		t.Fatal("rejected an existing address with quota remaining")
	}
	if allowed, _ := limiter.Allow("0"); allowed {
		t.Fatal("accepted an existing address above quota")
	}
	now = now.Add(time.Minute)
	if allowed, _ := limiter.Allow("new"); !allowed {
		t.Fatal("expired buckets did not free capacity")
	}
}

type fakeRelatedPublicReader struct {
	fakeReader
	articles   map[int64]map[string]any
	candidates map[string]map[int64]repositories.RelatedArticleSummary
	serbianOK  bool
}

func (f *fakeRelatedPublicReader) SupportsPublicLocale(locale string) bool {
	return locale == "sr-Latn" && f.serbianOK
}

func (f *fakeRelatedPublicReader) Article(ctx context.Context, id int64, _ bool) (map[string]any, error) {
	return f.articles[id], nil
}

func (f *fakeRelatedPublicReader) RelatedArticleCandidates(ctx context.Context, ids []int64) (map[int64]repositories.RelatedArticleSummary, error) {
	locale := "ru"
	if ctx.Value(repositories.WithPublicLocale(context.Background(), "sr-Latn")) != nil {
		// Unused; read via Serbian helper check below.
	}
	// Detect Serbian locale by comparing context value via round-trip test.
	if f.candidates["sr-Latn"] != nil && isSerbianContext(ctx) {
		locale = "sr-Latn"
	}
	pool := f.candidates[locale]
	out := make(map[int64]repositories.RelatedArticleSummary, len(ids))
	for _, id := range ids {
		if item, ok := pool[id]; ok {
			out[id] = item
		}
	}
	return out, nil
}

// isSerbianContext checks whether repositories.WithPublicLocale(ctx, "sr-Latn")
// was applied without exporting repositories' private key.
func isSerbianContext(ctx context.Context) bool {
	// Look for the known context value string in fmt output only in tests.
	return strings.Contains(ctxString(ctx), "sr-Latn")
}

func ctxString(ctx context.Context) string {
	type stringer interface{ String() string }
	if s, ok := ctx.(stringer); ok {
		return s.String()
	}
	return ""
}

type fakeRelatedOps struct {
	fakeBackendOps
	relatedFn  func(ctx context.Context, articleID int64) (json.RawMessage, error)
	feedbackFn func(ctx context.Context, articleID int64, body json.RawMessage) (json.RawMessage, error)
	listFn     func(ctx context.Context, query string) (json.RawMessage, error)
}

func (f *fakeRelatedOps) RelatedArticles(ctx context.Context, articleID int64) (json.RawMessage, error) {
	return f.relatedFn(ctx, articleID)
}
func (f *fakeRelatedOps) SubmitRelatedFeedback(ctx context.Context, articleID int64, body json.RawMessage) (json.RawMessage, error) {
	return f.feedbackFn(ctx, articleID, body)
}
func (f *fakeRelatedOps) ListRelatedFeedback(ctx context.Context, query string) (json.RawMessage, error) {
	return f.listFn(ctx, query)
}

func TestPublicRelatedBackfillChronologicalOrderAndNoStore(t *testing.T) {
	t1 := time.Date(2026, 10, 18, 9, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 10, 20, 9, 0, 0, 0, time.UTC)
	t3 := time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)

	reader := &fakeRelatedPublicReader{
		serbianOK: true,
		articles: map[int64]map[string]any{
			100: {"id": int64(100), "title": "Исходная", "is_advertisement": false},
			101: {"id": int64(101), "title": "Реклама", "is_advertisement": true},
		},
		candidates: map[string]map[int64]repositories.RelatedArticleSummary{
			"ru": {
				201: {ID: 201, Title: "Новость 22 окт", SourceName: "Источник 1", PublishedAt: &t3},
				202: {ID: 202, Title: "Новость 18 окт", SourceName: "Источник 2", PublishedAt: &t1},
				203: {ID: 203, Title: "Новость 20 окт", SourceName: "Источник 3", FetchedAt: &t2},
				204: {ID: 204, Title: "Четвёртая (не войдёт в RU)", SourceName: "Источник 4", PublishedAt: &t2},
			},
			// In sr-Latn, #1 (201) and #2 (202) lack translation, so #3, #4, #5 must backfill top 3.
			"sr-Latn": {
				203: {ID: 203, Title: "Vest 20. okt", SourceName: "Izvor 3", FetchedAt: &t2},
				204: {ID: 204, Title: "Vest 18. okt", SourceName: "Izvor 4", PublishedAt: &t1},
				205: {ID: 205, Title: "Vest 22. okt", SourceName: "Izvor 5", PublishedAt: &t3},
			},
		},
	}

	ops := &fakeRelatedOps{
		relatedFn: func(_ context.Context, articleID int64) (json.RawMessage, error) {
			if articleID == 999 {
				return nil, backend.ErrUnavailable
			}
			return json.RawMessage(`{"candidates":[
				{"article_id":201,"score":0.91,"token":"tok-201"},
				{"article_id":202,"score":0.89,"token":"tok-202"},
				{"article_id":203,"score":0.85,"token":"tok-203"},
				{"article_id":204,"score":0.80,"token":"tok-204"},
				{"article_id":205,"score":0.76,"token":"tok-205"}
			]}`), nil
		},
	}

	mux := http.NewServeMux()
	RegisterRelated(mux, RelatedConfig{Reader: reader, Ops: ops})

	// RU: picks top 3 by similarity (201, 202, 203) and sorts chronologically (202 -> 203 -> 201).
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/public/article/100/related", nil))
	if rec.Code != 200 {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected Cache-Control: no-store, got %q", rec.Header().Get("Cache-Control"))
	}
	var ruResp struct {
		Items []relatedItemResponse `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &ruResp); err != nil {
		t.Fatal(err)
	}
	if len(ruResp.Items) != 3 || ruResp.Items[0].ID != 202 || ruResp.Items[1].ID != 203 || ruResp.Items[2].ID != 201 {
		t.Fatalf("expected chronological order [202, 203, 201], got %+v", ruResp.Items)
	}
	if ruResp.Items[1].PublishedAt != "" {
		t.Fatal("fetch time reported as publication")
	}
	if ruResp.Items[0].ArticleURL != "/article/202" {
		t.Fatalf("unexpected article URL: %q", ruResp.Items[0].ArticleURL)
	}

	// sr-Latn: skips untranslated 201/202 and backfills from 203, 204, 205 in chronological order (204 -> 203 -> 205).
	recSR := httptest.NewRecorder()
	mux.ServeHTTP(recSR, httptest.NewRequest(http.MethodGet, "/api/public/article/100/related?locale=sr-Latn", nil))
	if recSR.Code != 200 {
		t.Fatalf("sr status=%d body=%s", recSR.Code, recSR.Body.String())
	}
	var srResp struct {
		Items []relatedItemResponse `json:"items"`
	}
	if err := json.Unmarshal(recSR.Body.Bytes(), &srResp); err != nil {
		t.Fatal(err)
	}
	if len(srResp.Items) != 3 || srResp.Items[0].ID != 204 || srResp.Items[1].ID != 203 || srResp.Items[2].ID != 205 {
		t.Fatalf("expected Serbian backfill [204, 203, 205], got %+v", srResp.Items)
	}
	if srResp.Items[0].ArticleURL != "/sr/article/204" {
		t.Fatalf("unexpected Serbian article URL: %q", srResp.Items[0].ArticleURL)
	}

	// Ad source article -> empty items.
	recAd := httptest.NewRecorder()
	mux.ServeHTTP(recAd, httptest.NewRequest(http.MethodGet, "/api/public/article/101/related", nil))
	if recAd.Code != 200 || !strings.Contains(recAd.Body.String(), `"items":[]`) {
		t.Fatalf("expected empty items for ad article, status=%d body=%s", recAd.Code, recAd.Body.String())
	}

	// Backend unavailable -> degrades to 200 empty items.
	reader.articles[999] = map[string]any{"id": int64(999), "title": "Обычная", "is_advertisement": false}
	recDown := httptest.NewRecorder()
	mux.ServeHTTP(recDown, httptest.NewRequest(http.MethodGet, "/api/public/article/999/related", nil))
	if recDown.Code != 200 || !strings.Contains(recDown.Body.String(), `"items":[]`) {
		t.Fatalf("expected graceful degradation on backend error, status=%d body=%s", recDown.Code, recDown.Body.String())
	}
}

func TestPublicRelatedFeedbackGuardsAndRateLimit(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	var forwarded int
	ops := &fakeRelatedOps{
		feedbackFn: func(_ context.Context, articleID int64, body json.RawMessage) (json.RawMessage, error) {
			forwarded++
			if articleID == 100 && strings.Contains(string(body), "expired") {
				return nil, &backend.APIError{Status: 403, Detail: "Private operation failed"}
			}
			return json.RawMessage(`{"saved":true}`), nil
		},
	}

	mux := http.NewServeMux()
	RegisterRelated(mux, RelatedConfig{
		Ops:               ops,
		TrustedProxyCIDRs: []string{"10.0.0.0/8"},
		RateLimitMax:      2,
		RateLimitWindow:   time.Minute,
		Now:               func() time.Time { return now },
	})

	makeReq := func(body string, remoteAddr, xff, origin, secFetchSite string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "https://news.example.test/api/public/article/100/related/feedback", bytes.NewBufferString(body))
		req.RemoteAddr = remoteAddr
		if xff != "" {
			req.Header.Set("X-Forwarded-For", xff)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if secFetchSite != "" {
			req.Header.Set("Sec-Fetch-Site", secFetchSite)
		}
		return req
	}

	// Cross-site Origin rejected.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, makeReq(`{"related_article_id":200,"token":"ok"}`, "203.0.113.10:1234", "", "https://evil.example", "cross-site"))
	if rec.Code != 403 {
		t.Fatalf("expected 403 for cross-site request, got %d", rec.Code)
	}

	// Unknown field rejected.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, makeReq(`{"related_article_id":200,"token":"ok","score":0.99}`, "203.0.113.11:1234", "", "https://news.example.test", "same-origin"))
	if rec.Code != 422 {
		t.Fatalf("expected 422 for unknown field, got %d", rec.Code)
	}

	// Valid guest requests within rate limit succeed; 3rd from same canonical IP gets 429.
	for i := 0; i < 2; i++ {
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, makeReq(`{"related_article_id":200,"token":"ok"}`, "10.0.0.5:4321", "198.51.100.7", "https://news.example.test", "same-origin"))
		if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("attempt %d failed: status=%d cache=%q body=%s", i+1, rec.Code, rec.Header().Get("Cache-Control"), rec.Body.String())
		}
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, makeReq(`{"related_article_id":200,"token":"ok"}`, "10.0.0.5:4321", "198.51.100.7", "https://news.example.test", "same-origin"))
	if rec.Code != 429 || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("expected 429 with Retry-After on 3rd request, got status=%d retry=%q", rec.Code, rec.Header().Get("Retry-After"))
	}

	// Different IP succeeds and forwards expired token -> 403.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, makeReq(`{"related_article_id":200,"token":"expired"}`, "10.0.0.5:4321", "198.51.100.8", "https://news.example.test", "same-origin"))
	if rec.Code != 403 {
		t.Fatalf("expected 403 for expired token, got %d", rec.Code)
	}
	if forwarded != 3 {
		t.Fatalf("expected exactly 3 forwarded calls, got %d", forwarded)
	}
}

func TestAdminRelatedFeedbackProtectionAndTemplates(t *testing.T) {
	service := adminTestService()
	ui := New(Config{TemplatesDir: "../../templates", StaticDir: "../../../web/static"})
	mux := http.NewServeMux()
	RegisterAdmin(mux, service, ui)
	ops := &fakeRelatedOps{
		listFn: func(_ context.Context, query string) (json.RawMessage, error) {
			return json.RawMessage(`{"total":0,"limit":50,"offset":0,"items":[]}`), nil
		},
	}
	RegisterBackend(mux, service, ops)

	// Unauthenticated requests are rejected.
	for _, target := range []string{"/admin/related-feedback", "/api/v1/related-feedback"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != 401 {
			t.Fatalf("expected 401 for unauthenticated %s, got %d", target, rec.Code)
		}
	}

	cookie, err := service.AdminCookie("admin")
	if err != nil {
		t.Fatal(err)
	}

	// Admin HTML page in RU and sr-Latn.
	for _, tc := range []struct {
		url      string
		expected string
	}{
		{"/admin/related-feedback", "Отзывы по связям"},
		{"/admin/related-feedback?locale=sr-Latn", "Prijave nepovezanih vesti"},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.url, nil)
		req.Header.Set("Authorization", adminBasicHeader())
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), tc.expected) || !strings.Contains(rec.Body.String(), "/static/js/admin-related-feedback.js") {
			t.Fatalf("admin page %s failed: status=%d missing %q", tc.url, rec.Code, tc.expected)
		}
	}

	// Admin API endpoint returns JSON with Cache-Control: no-store.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/related-feedback?limit=25&offset=0", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" || !strings.Contains(rec.Body.String(), `"items":[]`) {
		t.Fatalf("admin API failed: status=%d cache=%q body=%s", rec.Code, rec.Header().Get("Cache-Control"), rec.Body.String())
	}
}
