package topicshadow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// LegacySnapshotClaim matches archive points indexed without an active
	// topic_shadow_inputs receipt.
	LegacySnapshotClaim = semanticSnapshotClaim

	defaultRelatedReadTimeout = 2500 * time.Millisecond
)

// RelatedReaderConfig configures a read-only Qdrant neighbor client for public
// related-article lookup. It never writes vectors or calls OpenAI/Jev.
type RelatedReaderConfig struct {
	QdrantURL  string
	Collection string
	QdrantKey  string
	HTTPClient *http.Client
}

// RelatedReader performs bounded, read-only Qdrant queries by existing point ID.
type RelatedReader struct {
	qdrantURL  string
	collection string
	qdrantKey  string
	httpClient *http.Client
}

func validatePrivateQdrantURL(raw string) (string, error) {
	q, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || q.Hostname() == "" || q.User != nil || q.RawQuery != "" || q.Fragment != "" || (q.Scheme != "http" && q.Scheme != "https") {
		return "", errors.New("invalid private Qdrant URL")
	}
	host := strings.ToLower(q.Hostname())
	ip := net.ParseIP(host)
	if !(host == "localhost" || host == "qdrant" || host == "infra-qdrant" || strings.HasSuffix(host, ".internal") || strings.HasSuffix(host, ".local") || ip != nil && (ip.IsPrivate() || ip.IsLoopback())) {
		return "", errors.New("Qdrant URL must be private")
	}
	return strings.TrimRight(strings.TrimSpace(raw), "/"), nil
}

// BuildPointID computes the deterministic Qdrant UUIDv5 point ID for a versioned
// article claim and truncated title/summary matching semantic indexing.
func BuildPointID(articleID int64, claim, title, summary string) string {
	return (IndexedArticle{
		ArticleID: articleID,
		Claim:     claim,
		Title:     truncateUTF8(title, 1024),
		Summary:   truncateUTF8(summary, 12000),
	}).PointID()
}

// NewRelatedReader validates the private Qdrant target and collection name.
func NewRelatedReader(cfg RelatedReaderConfig) (*RelatedReader, error) {
	collection := strings.TrimSpace(cfg.Collection)
	if !semanticCollectionName.MatchString(collection) {
		return nil, errors.New("invalid related Qdrant collection")
	}
	qdrantURL, err := validatePrivateQdrantURL(cfg.QdrantURL)
	if err != nil {
		return nil, err
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: defaultRelatedReadTimeout}
	}
	clientCopy := *client
	if clientCopy.Timeout <= 0 {
		clientCopy.Timeout = defaultRelatedReadTimeout
	}
	clientCopy.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &RelatedReader{
		qdrantURL:  qdrantURL,
		collection: collection,
		qdrantKey:  strings.TrimSpace(cfg.QdrantKey),
		httpClient: &clientCopy,
	}, nil
}

// RelatedNeighbors queries Qdrant for nearest neighbors within ±30 days of
// fetchedAt using an existing point ID. Missing points (HTTP 404) return an
// empty slice with nil error.
func (r *RelatedReader) RelatedNeighbors(ctx context.Context, pointID string, fetchedAt time.Time, limit int, scoreThreshold float64) ([]SemanticNeighbor, error) {
	if r == nil {
		return nil, nil
	}
	pointID = strings.TrimSpace(pointID)
	if pointID == "" || fetchedAt.IsZero() || limit < 1 || limit > 32 || math.IsNaN(scoreThreshold) || math.IsInf(scoreThreshold, 0) || scoreThreshold < -1 || scoreThreshold > 1 {
		return nil, errors.New("invalid related neighbor query")
	}
	body := map[string]any{
		"query":           pointID,
		"limit":           limit,
		"score_threshold": scoreThreshold,
		"with_payload":    true,
		"filter": map[string]any{
			"must": []any{
				map[string]any{
					"key": "fetched_at",
					"range": map[string]any{
						"gte": fetchedAt.Add(-30 * 24 * time.Hour).UTC().Format(time.RFC3339Nano),
						"lte": fetchedAt.Add(30 * 24 * time.Hour).UTC().Format(time.RFC3339Nano),
					},
				},
			},
		},
	}
	rawBody, err := json.Marshal(body)
	if err != nil {
		return nil, errors.New("invalid Qdrant query")
	}
	endpoint := r.qdrantURL + "/collections/" + r.collection + "/points/query"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawBody))
	if err != nil {
		return nil, errors.New("invalid Qdrant request")
	}
	req.Header.Set("Content-Type", "application/json")
	if r.qdrantKey != "" {
		req.Header.Set("api-key", r.qdrantKey)
	}
	resp, err := r.httpClient.Do(req)
	if err != nil {
		return nil, errors.New("Qdrant request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("Qdrant returned HTTP %d", resp.StatusCode)
	}
	var parsed struct {
		Result struct {
			Points []struct {
				ID      string  `json:"id"`
				Score   float64 `json:"score"`
				Payload struct {
					ArticleID   int64     `json:"article_id"`
					Claim       string    `json:"claim"`
					FetchedAt   time.Time `json:"fetched_at"`
					AvailableAt time.Time `json:"available_at"`
				} `json:"payload"`
			} `json:"points"`
		} `json:"result"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&parsed); err != nil {
		return nil, errors.New("invalid Qdrant response")
	}
	if len(parsed.Result.Points) > limit {
		return nil, errors.New("invalid Qdrant response")
	}
	out := make([]SemanticNeighbor, 0, len(parsed.Result.Points))
	for _, p := range parsed.Result.Points {
		if p.ID == "" || p.Payload.ArticleID <= 0 || p.Payload.Claim == "" || math.IsNaN(p.Score) || math.IsInf(p.Score, 0) || p.Score < -1 || p.Score > 1 {
			continue
		}
		if p.Score < scoreThreshold {
			continue
		}
		out = append(out, SemanticNeighbor{
			VersionID:   p.ID,
			ArticleID:   p.Payload.ArticleID,
			Claim:       p.Payload.Claim,
			FetchedAt:   p.Payload.FetchedAt,
			AvailableAt: p.Payload.AvailableAt,
			Score:       p.Score,
		})
	}
	return out, nil
}
