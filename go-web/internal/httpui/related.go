package httpui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-web/internal/backend"
	"github.com/Dzarlax-AI/evening-news/go-web/internal/repositories"
	"github.com/Dzarlax-AI/evening-news/go-web/internal/transport"
)

const (
	relatedMaxDisplayItems     = 3
	relatedMaxFeedbackBody     = 2048
	relatedDefaultRateMax      = 20
	relatedDefaultRateWindow   = time.Minute
	relatedRateMaxTrackedAddrs = 10000
)

// RelatedConfig wires the public related-news lookup and guest feedback endpoints.
type RelatedConfig struct {
	Reader            PublicReader
	Ops               backend.RelatedOperations
	TrustedProxyCIDRs []string
	RateLimitMax      int
	RateLimitWindow   time.Duration
	Now               func() time.Time
}

type relatedHandler struct {
	reader         PublicReader
	ops            backend.RelatedOperations
	trustedProxies []*net.IPNet
	limiter        *ipWindowLimiter
}

// RegisterRelated registers the public related-article lookup and guest
// "not related" feedback routes.
func RegisterRelated(mux *http.ServeMux, cfg RelatedConfig) {
	var proxies []*net.IPNet
	for _, raw := range cfg.TrustedProxyCIDRs {
		if _, block, err := net.ParseCIDR(raw); err == nil {
			proxies = append(proxies, block)
		}
	}
	maxReq := cfg.RateLimitMax
	if maxReq <= 0 {
		maxReq = relatedDefaultRateMax
	}
	window := cfg.RateLimitWindow
	if window <= 0 {
		window = relatedDefaultRateWindow
	}
	h := &relatedHandler{
		reader:         cfg.Reader,
		ops:            cfg.Ops,
		trustedProxies: proxies,
		limiter:        newIPWindowLimiter(maxReq, window, cfg.Now),
	}
	mux.HandleFunc("GET /api/public/article/{articleID}/related", h.publicRelated)
	mux.HandleFunc("POST /api/public/article/{articleID}/related/feedback", h.publicFeedback)
}

type relatedItemResponse struct {
	ID          int64  `json:"id"`
	Title       string `json:"title"`
	SourceName  string `json:"source_name"`
	PublishedAt string `json:"published_at,omitempty"`
	ArticleURL  string `json:"article_url"`
	Token       string `json:"token"`
}

func (h *relatedHandler) publicRelated(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Add("Vary", "Cookie")

	locale, valid := requestLocale(r)
	if !valid {
		http.NotFound(w, r)
		return
	}
	if locale == "sr-Latn" {
		localized, ok := h.reader.(repositories.LocalizedPublicReader)
		if !ok || !localized.SupportsPublicLocale(locale) {
			http.Error(w, "Srpski prikaz trenutno nije dostupan.", http.StatusServiceUnavailable)
			return
		}
		r = r.WithContext(repositories.WithPublicLocale(r.Context(), locale))
	}

	articleID, err := strconv.ParseInt(r.PathValue("articleID"), 10, 64)
	if err != nil || articleID < 1 {
		writeProblem(w, http.StatusNotFound, "Article not found")
		return
	}
	empty := map[string]any{"items": []relatedItemResponse{}}
	if h.reader == nil || h.ops == nil {
		writeJSON(w, http.StatusOK, empty)
		return
	}
	candidateReader, ok := h.reader.(repositories.RelatedArticleReader)
	if !ok {
		writeJSON(w, http.StatusOK, empty)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()

	// Verify the source article is publicly visible and not an advertisement in
	// the requested locale before looking up neighbors.
	sourceArticle, err := h.reader.Article(ctx, articleID, false)
	if err != nil || sourceArticle == nil || sourceArticle["is_advertisement"] == true {
		writeJSON(w, http.StatusOK, empty)
		return
	}

	raw, err := h.ops.RelatedArticles(ctx, articleID)
	if err != nil {
		// Degrade cleanly when Qdrant or the domain index is unavailable.
		writeJSON(w, http.StatusOK, empty)
		return
	}
	var domainResp struct {
		Candidates []struct {
			ArticleID int64   `json:"article_id"`
			Score     float64 `json:"score"`
			Token     string  `json:"token"`
		} `json:"candidates"`
	}
	if json.Unmarshal(raw, &domainResp) != nil || len(domainResp.Candidates) == 0 {
		writeJSON(w, http.StatusOK, empty)
		return
	}

	ids := make([]int64, 0, len(domainResp.Candidates))
	seen := make(map[int64]struct{}, len(domainResp.Candidates))
	for _, c := range domainResp.Candidates {
		if c.ArticleID < 1 || c.ArticleID == articleID || strings.TrimSpace(c.Token) == "" {
			continue
		}
		if _, dup := seen[c.ArticleID]; dup {
			continue
		}
		seen[c.ArticleID] = struct{}{}
		ids = append(ids, c.ArticleID)
	}
	if len(ids) == 0 {
		writeJSON(w, http.StatusOK, empty)
		return
	}

	visible, err := candidateReader.RelatedArticleCandidates(ctx, ids)
	if err != nil || len(visible) == 0 {
		writeJSON(w, http.StatusOK, empty)
		return
	}

	type selectedEntry struct {
		summary repositories.RelatedArticleSummary
		token   string
		sortAt  time.Time
	}
	selected := make([]selectedEntry, 0, relatedMaxDisplayItems)
	picked := make(map[int64]struct{}, relatedMaxDisplayItems)
	for _, c := range domainResp.Candidates {
		if len(selected) >= relatedMaxDisplayItems {
			break
		}
		if c.ArticleID < 1 || c.ArticleID == articleID || strings.TrimSpace(c.Token) == "" {
			continue
		}
		if _, exists := picked[c.ArticleID]; exists {
			continue
		}
		summary, ok := visible[c.ArticleID]
		if !ok {
			continue
		}
		var sortAt time.Time
		if summary.PublishedAt != nil {
			sortAt = summary.PublishedAt.UTC()
		} else if summary.FetchedAt != nil {
			sortAt = summary.FetchedAt.UTC()
		}
		selected = append(selected, selectedEntry{summary: summary, token: c.Token, sortAt: sortAt})
		picked[c.ArticleID] = struct{}{}
	}
	if len(selected) == 0 {
		writeJSON(w, http.StatusOK, empty)
		return
	}

	sort.Slice(selected, func(i, j int) bool {
		if !selected[i].sortAt.Equal(selected[j].sortAt) {
			if selected[i].sortAt.IsZero() {
				return false
			}
			if selected[j].sortAt.IsZero() {
				return true
			}
			return selected[i].sortAt.Before(selected[j].sortAt)
		}
		return selected[i].summary.ID < selected[j].summary.ID
	})

	items := make([]relatedItemResponse, 0, len(selected))
	for _, entry := range selected {
		articleURL := fmt.Sprintf("/article/%d", entry.summary.ID)
		if locale == "sr-Latn" {
			articleURL += "?locale=sr-Latn"
		}
		published := ""
		if !entry.sortAt.IsZero() {
			published = entry.sortAt.Format(time.RFC3339)
		}
		items = append(items, relatedItemResponse{
			ID:          entry.summary.ID,
			Title:       entry.summary.Title,
			SourceName:  entry.summary.SourceName,
			PublishedAt: published,
			ArticleURL:  articleURL,
			Token:       entry.token,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *relatedHandler) publicFeedback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")

	if hasCrossSiteOrigin(r) {
		writeProblem(w, http.StatusForbidden, "Cross-site request rejected")
		return
	}
	if site := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); site != "" && site != "same-origin" {
		writeProblem(w, http.StatusForbidden, "Cross-site request rejected")
		return
	}

	articleID, err := strconv.ParseInt(r.PathValue("articleID"), 10, 64)
	if err != nil || articleID < 1 {
		writeProblem(w, http.StatusUnprocessableEntity, "Invalid article ID")
		return
	}
	if h.ops == nil {
		writeProblem(w, http.StatusServiceUnavailable, "Feedback unavailable")
		return
	}

	clientIP, validIP := transport.CanonicalClientIP(r, h.trustedProxies)
	if !validIP {
		writeProblem(w, http.StatusBadRequest, "Invalid client address")
		return
	}
	if allowed, retryAfter := h.limiter.Allow(clientIP.String()); !allowed {
		secs := int(retryAfter.Seconds())
		if secs < 1 {
			secs = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		writeProblem(w, http.StatusTooManyRequests, "Too many feedback requests")
		return
	}

	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, relatedMaxFeedbackBody))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeProblem(w, http.StatusRequestEntityTooLarge, "Feedback request too large")
			return
		}
		writeProblem(w, http.StatusUnprocessableEntity, "Invalid feedback request")
		return
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(trimmed) || hasDuplicateJSONKeys(trimmed) || hasNullJSONField(trimmed) {
		writeProblem(w, http.StatusUnprocessableEntity, "Invalid feedback request")
		return
	}
	var in struct {
		RelatedArticleID int64  `json:"related_article_id"`
		Token            string `json:"token"`
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeProblem(w, http.StatusUnprocessableEntity, "Invalid feedback request")
		return
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		writeProblem(w, http.StatusUnprocessableEntity, "Invalid feedback request")
		return
	}
	in.Token = strings.TrimSpace(in.Token)
	if in.RelatedArticleID < 1 || in.RelatedArticleID == articleID || in.Token == "" || len(in.Token) > 256 {
		writeProblem(w, http.StatusUnprocessableEntity, "Invalid feedback request")
		return
	}

	payload, err := json.Marshal(in)
	if err != nil {
		writeProblem(w, http.StatusUnprocessableEntity, "Invalid feedback request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	out, err := h.ops.SubmitRelatedFeedback(ctx, articleID, payload)
	if err != nil {
		var apiErr *backend.APIError
		if errors.As(err, &apiErr) {
			switch apiErr.Status {
			case http.StatusForbidden:
				writeProblem(w, http.StatusForbidden, "Feedback link expired or invalid")
			case http.StatusNotFound:
				writeProblem(w, http.StatusNotFound, "Article not found")
			case http.StatusUnprocessableEntity:
				writeProblem(w, http.StatusUnprocessableEntity, "Invalid feedback request")
			default:
				writeProblem(w, http.StatusServiceUnavailable, "Feedback unavailable")
			}
			return
		}
		writeProblem(w, http.StatusServiceUnavailable, "Feedback unavailable")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(out)
}

type ipRateBucket struct {
	windowStart time.Time
	count       int
}

type ipWindowLimiter struct {
	mu      sync.Mutex
	max     int
	window  time.Duration
	now     func() time.Time
	buckets map[string]ipRateBucket
}

func newIPWindowLimiter(max int, window time.Duration, now func() time.Time) *ipWindowLimiter {
	if now == nil {
		now = time.Now
	}
	return &ipWindowLimiter{
		max:     max,
		window:  window,
		now:     now,
		buckets: make(map[string]ipRateBucket),
	}
}

func (l *ipWindowLimiter) Allow(key string) (bool, time.Duration) {
	now := l.now().UTC()
	l.mu.Lock()
	defer l.mu.Unlock()

	b, exists := l.buckets[key]
	if !exists && len(l.buckets) >= relatedRateMaxTrackedAddrs {
		for k, b := range l.buckets {
			if now.Sub(b.windowStart) >= l.window {
				delete(l.buckets, k)
			}
		}
		if len(l.buckets) >= relatedRateMaxTrackedAddrs {
			// Bound memory even under wide-source floods.
			return false, l.window
		}
	}

	if !exists || now.Sub(b.windowStart) >= l.window {
		l.buckets[key] = ipRateBucket{windowStart: now, count: 1}
		return true, 0
	}
	if b.count >= l.max {
		return false, l.window - now.Sub(b.windowStart)
	}
	b.count++
	l.buckets[key] = b
	return true, 0
}
