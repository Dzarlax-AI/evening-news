package topicshadow

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestNewRelatedReaderValidation(t *testing.T) {
	if _, err := NewRelatedReader(RelatedReaderConfig{
		QdrantURL:  "https://public.example.com",
		Collection: "news_topic_shadow_pilot",
	}); err == nil {
		t.Fatal("expected public Qdrant URL to be rejected")
	}
	if _, err := NewRelatedReader(RelatedReaderConfig{
		QdrantURL:  "http://127.0.0.1:6333",
		Collection: "bad_collection",
	}); err == nil {
		t.Fatal("expected invalid collection name to be rejected")
	}
	if _, err := NewRelatedReader(RelatedReaderConfig{
		QdrantURL:  "http://127.0.0.1:6333",
		Collection: "news_topic_shadow_pilot",
	}); err != nil {
		t.Fatalf("expected valid private Qdrant config to succeed: %v", err)
	}
}

func TestRelatedReaderQueryAndDegrade(t *testing.T) {
	fetchedAt := time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)
	pointID := BuildPointID(16572, LegacySnapshotClaim, "Европарламент ответил", "Полный текст ответа.")

	var capturedPath, capturedKey string
	var capturedBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.Path
		capturedKey = r.Header.Get("api-key")
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		capturedBody = body
		switch body["query"] {
		case "missing-point":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"status":{"error":"Not found"}}`))
		case "error-point":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{
					"points": []map[string]any{
						{
							"id":    BuildPointID(16363, LegacySnapshotClaim, "Жалоба Сербии", "Текст жалобы."),
							"score": 0.81,
							"payload": map[string]any{
								"article_id":   16363,
								"claim":        LegacySnapshotClaim,
								"fetched_at":   fetchedAt.Add(-72 * time.Hour).Format(time.RFC3339Nano),
								"available_at": fetchedAt.Add(-72 * time.Hour).Format(time.RFC3339Nano),
							},
						},
						{
							"id":    "low-score-id",
							"score": 0.60,
							"payload": map[string]any{
								"article_id":   16999,
								"claim":        LegacySnapshotClaim,
								"fetched_at":   fetchedAt.Add(24 * time.Hour).Format(time.RFC3339Nano),
								"available_at": fetchedAt.Add(24 * time.Hour).Format(time.RFC3339Nano),
							},
						},
					},
				},
			})
		}
	}))
	defer server.Close()

	reader, err := NewRelatedReader(RelatedReaderConfig{
		QdrantURL:  server.URL,
		Collection: "news_topic_shadow_pilot",
		QdrantKey:  "secret-qdrant-key",
	})
	if err != nil {
		t.Fatal(err)
	}

	got, err := reader.RelatedNeighbors(context.Background(), pointID, fetchedAt, 32, 0.65)
	if err != nil {
		t.Fatalf("RelatedNeighbors failed: %v", err)
	}
	if capturedPath != "/collections/news_topic_shadow_pilot/points/query" {
		t.Fatalf("unexpected path: %s", capturedPath)
	}
	if capturedKey != "secret-qdrant-key" {
		t.Fatalf("unexpected api-key: %q", capturedKey)
	}
	filterJSON, _ := json.Marshal(capturedBody["filter"])
	filterStr := string(filterJSON)
	if strings.Contains(filterStr, "available_at") {
		t.Fatalf("related query must not filter by available_at: %s", filterStr)
	}
	wantGte := fetchedAt.Add(-30 * 24 * time.Hour).Format(time.RFC3339Nano)
	wantLte := fetchedAt.Add(30 * 24 * time.Hour).Format(time.RFC3339Nano)
	if !strings.Contains(filterStr, wantGte) || !strings.Contains(filterStr, wantLte) {
		t.Fatalf("expected ±30d fetched_at filter [%s, %s], got %s", wantGte, wantLte, filterStr)
	}
	if len(got) != 1 || got[0].ArticleID != 16363 || got[0].Score != 0.81 {
		t.Fatalf("expected 1 neighbor above threshold, got %+v", got)
	}

	missing, err := reader.RelatedNeighbors(context.Background(), "missing-point", fetchedAt, 32, 0.65)
	if err != nil || len(missing) != 0 {
		t.Fatalf("expected 404 point to degrade to empty slice, got len=%d err=%v", len(missing), err)
	}

	if _, err := reader.RelatedNeighbors(context.Background(), "error-point", fetchedAt, 32, 0.65); err == nil {
		t.Fatal("expected HTTP 500 to return an error")
	}
}
