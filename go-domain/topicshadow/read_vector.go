package topicshadow

import (
	"context"
	"errors"
	"net/http"
	"time"
)

// SavedVector returns the already indexed exact claim only. No provider fallback.
func SavedVector(ctx context.Context, endpoint, collection, key string, a IndexedArticle) ([]float32, error) {
	base, err := validatePrivateQdrantURL(endpoint)
	if err != nil || !semanticCollectionName.MatchString(collection) {
		return nil, errors.New("invalid vector source")
	}
	a.Title = truncateUTF8(a.Title, 1024)
	a.Summary = truncateUTF8(a.Summary, 12000)
	client := &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	s := SemanticIndex{cfg: SemanticIndexConfig{QdrantURL: base, Collection: collection, HTTPClient: client}}
	var found struct {
		Result []semanticPoint `json:"result"`
	}
	id := a.PointID()
	if err = s.call(ctx, http.MethodPost, s.collection()+"/points", key, map[string]any{"ids": []string{id}, "with_payload": true, "with_vector": true}, &found); err != nil {
		return nil, err
	}
	if len(found.Result) == 0 {
		return nil, nil
	}
	x := found.Result[0]
	if x.ID != id || x.Payload.ArticleID != a.ArticleID || x.Payload.Claim != a.Claim || x.Payload.Model != semanticModel || len(x.Vector) != semanticDimensions {
		return nil, errors.New("incompatible vector")
	}
	vec := make([]float32, len(x.Vector))
	for i, n := range x.Vector {
		vec[i] = float32(n)
	}
	return vec, nil
}
