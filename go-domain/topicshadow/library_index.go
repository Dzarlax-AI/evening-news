package topicshadow

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// LibraryIndex isolates each replay from the live recommendations collection.
// Points contain only article IDs and availability times, never text.
type LibraryIndex struct{ s *SemanticIndex }

func NewLibraryIndex(raw, key string, run int64) (*LibraryIndex, error) {
	url, err := validatePrivateQdrantURL(raw)
	if err != nil || run < 1 {
		return nil, errors.New("invalid library endpoint")
	}
	// AI work between query and upsert can outlast Qdrant's idle window.
	transport := &http.Transport{IdleConnTimeout: 2 * time.Second, TLSHandshakeTimeout: 10 * time.Second}
	return &LibraryIndex{&SemanticIndex{cfg: SemanticIndexConfig{
		QdrantURL: url, QdrantKey: key, Collection: fmt.Sprintf("news_story_library_v1_%d", run),
		HTTPClient: &http.Client{Transport: transport, Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}}}, nil
}
func (l *LibraryIndex) Ready(ctx context.Context) (int, error) {
	s := l.s
	var exists struct{ Result struct{ Exists *bool } }
	if err := s.call(ctx, http.MethodGet, s.collection()+"/exists", s.cfg.QdrantKey, nil, &exists); err != nil {
		return 0, err
	}
	if exists.Result.Exists == nil {
		return 0, errors.New("missing collection status")
	}
	if !*exists.Result.Exists {
		if err := s.CreateCollection(ctx); err != nil {
			return 0, err
		}
	}
	if err := s.CheckCollection(ctx); err != nil {
		return 0, err
	}
	var count struct{ Result struct{ Count *int } }
	err := s.call(ctx, http.MethodPost, s.collection()+"/points/count", s.cfg.QdrantKey, map[string]bool{"exact": true}, &count)
	if err != nil {
		return 0, err
	}
	if count.Result.Count == nil || *count.Result.Count < 0 {
		return 0, errors.New("invalid point count")
	}
	return *count.Result.Count, nil
}

type LibraryPoint struct {
	ID      int64            `json:"id"`
	Vector  []float32        `json:"vector"`
	Payload map[string]int64 `json:"payload"`
}

func (l *LibraryIndex) Put(ctx context.Context, points []LibraryPoint) error {
	s := l.s
	for _, p := range points {
		if p.ID <= 0 || len(p.Vector) != semanticDimensions || p.Payload["ready"] <= 0 {
			return errors.New("invalid library point")
		}
	}
	var r struct{ Result struct{ Status string } }
	if err := s.call(ctx, http.MethodPut, s.collection()+"/points?wait=true", s.cfg.QdrantKey, map[string]any{"points": points}, &r); err != nil {
		return err
	}
	if r.Result.Status != "completed" {
		return errors.New("index write not confirmed")
	}
	return nil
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
