package storylibrary

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-domain/topicshadow"
)

func TestIndexRetryPolicy(t *testing.T) {
	for _, tt := range []struct {
		name   string
		status int
		hint   string
		want   []time.Duration
		fence  bool
	}{
		{"busy", 429, "5", []time.Duration{5 * time.Second, 5 * time.Second, 8 * time.Second}, false},
		{"unavailable", 503, "", []time.Duration{time.Second, 3 * time.Second, 8 * time.Second}, false},
		{"too_long", 429, "120", nil, false},
		{"permission", 403, "", nil, false},
		{"invalid", 400, "", nil, false},
		{"lease_lost", 502, "", []time.Duration{time.Second}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Retry-After", tt.hint)
				w.WriteHeader(tt.status)
			}))
			defer server.Close()
			idx, err := topicshadow.NewLibraryIndex(server.URL, "fixture", 1)
			if err != nil {
				t.Fatal(err)
			}
			var waits []time.Duration
			calls, guards := 0, 0
			renew := func(context.Context) error {
				guards++
				if tt.fence {
					return errFence
				}
				return nil
			}
			wait := func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
			err = retryIndex(t.Context(), "ready", renew, wait, func(ctx context.Context) error { calls++; _, e := idx.Ready(ctx); return e })
			want := errIndex
			expected := 1 + len(tt.want)
			if tt.fence {
				want = errFence
				expected = 1
			}
			if !errors.Is(err, want) || !slices.Equal(waits, tt.want) || calls != expected || guards != len(tt.want) {
				t.Fatal(err, calls, guards, waits)
			}
		})
	}
}

func TestInterruptedCollectionCreation(t *testing.T) {
	var creates atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/collections/news_story_library_v1_1/exists":
			json.NewEncoder(w).Encode(map[string]any{"result": map[string]bool{"exists": creates.Load() != 0}})
		case "/collections/news_story_library_v1_1":
			if r.Method == "PUT" {
				creates.Add(1)
				w.WriteHeader(503)
				return
			}
			io.WriteString(w, `{"result":{"config":{"params":{"vectors":{"size":1536,"distance":"Cosine"}}}}}`)
		case "/collections/news_story_library_v1_1/points/count":
			io.WriteString(w, `{"result":{"count":0}}`)
		default:
			t.Error("unexpected route")
		}
	}))
	defer srv.Close()
	idx, err := topicshadow.NewLibraryIndex(srv.URL, "fixture", 1)
	if err != nil {
		t.Fatal(err)
	}
	err = retryIndex(t.Context(), "ready", func(context.Context) error { return nil }, func(context.Context, time.Duration) error { return nil }, func(ctx context.Context) error { _, e := idx.Ready(ctx); return e })
	if err != nil || creates.Load() != 1 {
		t.Fatal("duplicate create", err)
	}
}

func TestCancelledIndexCall(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := retryIndex(ctx, "query", nil, nil, func(context.Context) error { t.Fatal("attempt after cancel"); return nil })
	if !errors.Is(err, context.Canceled) || !errors.Is(waitIndex(ctx, time.Minute), context.Canceled) {
		t.Fatal("ignored shutdown")
	}
}

// Simulate a committed upsert whose response never reaches the client.
func lostAck(t *testing.T) func(context.Context, []topicshadow.LibraryPoint) error {
	t.Helper()
	var writes atomic.Int32
	var first atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if writes.Add(1) == 1 {
			first.Store(string(b))
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close()
			return
		}
		if string(b) != first.Load() {
			t.Error("retry changed point")
		}
		io.WriteString(w, `{"result":{"status":"completed"}}`)
	}))
	t.Cleanup(func() {
		srv.Close()
		if writes.Load() != 2 {
			t.Error("expected exactly two upserts", writes.Load())
		}
	})
	idx, err := topicshadow.NewLibraryIndex(srv.URL, "fixture", 1)
	if err != nil {
		t.Fatal(err)
	}
	return func(ctx context.Context, pts []topicshadow.LibraryPoint) error {
		p := pts[0]
		p.Vector = make([]float32, 1536)
		p.Vector[0] = 1
		return idx.Put(ctx, []topicshadow.LibraryPoint{p})
	}
}
