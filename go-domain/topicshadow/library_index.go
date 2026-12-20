package topicshadow

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// LibraryIndex reads an existing replay collection without modifying it.
// Points contain only article IDs and availability times, never text.
type LibraryIndex struct{ s *SemanticIndex }

func NewLibraryIndex(raw, key string, run int64) (*LibraryIndex, error) {
	url, err := validatePrivateQdrantURL(raw)
	if err != nil || run < 1 {
		return nil, errors.New("invalid library endpoint")
	}
	transport := &http.Transport{IdleConnTimeout: 2 * time.Second, TLSHandshakeTimeout: 10 * time.Second}
	return &LibraryIndex{&SemanticIndex{cfg: SemanticIndexConfig{
		QdrantURL: url, QdrantKey: key, Collection: fmt.Sprintf("news_story_library_v1_%d", run),
		HTTPClient: &http.Client{Transport: transport, Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}}}, nil
}

func (l *LibraryIndex) Before(ctx context.Context, v []float32, at time.Time) ([]int64, error) {
	s := l.s
	if len(v) != semanticDimensions {
		return nil, errors.New("invalid query vector")
	}
	req := map[string]any{"query": v, "limit": 32, "with_payload": false, "filter": map[string]any{"must": []any{map[string]any{"key": "ready", "range": map[string]int64{"lt": at.UnixMicro()}}}}}
	var r struct {
		Result struct{ Points []struct{ ID int64 } }
	}
	if err := s.call(ctx, http.MethodPost, s.collection()+"/points/query", s.cfg.QdrantKey, req, &r); err != nil {
		return nil, err
	}
	if r.Result.Points == nil {
		return nil, errors.New("missing query result")
	}
	var ids []int64
	for _, p := range r.Result.Points {
		ids = append(ids, p.ID)
	}
	return ids, nil
}
