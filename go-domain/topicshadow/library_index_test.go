package topicshadow

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestLibraryIsolatedIndex(t *testing.T) {
	if _, err := NewLibraryIndex("https://example.org", "", 1); err == nil {
		t.Fatal("public endpoint allowed")
	}
	at := time.Now().UTC()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("api-key") != "fixture" || !strings.HasPrefix(r.URL.Path, "/collections/news_story_library_v1_42") {
			t.Error("wrong collection or credential")
		}
		switch strings.TrimPrefix(r.URL.Path, "/collections/news_story_library_v1_42") {
		case "/points/query":
			var q struct {
				Filter struct {
					Must []struct {
						Key   string
						Range struct{ Lt int64 }
					}
				}
			}
			if json.NewDecoder(r.Body).Decode(&q) != nil || len(q.Filter.Must) != 1 || q.Filter.Must[0].Key != "ready" || q.Filter.Must[0].Range.Lt != at.UnixMicro() {
				t.Error("missing time fence")
			}
			io.WriteString(w, `{"result":{"points":[{"id":7}]}}`)
		default:
			t.Error("unexpected route")
		}
	}))
	defer server.Close()
	idx, err := NewLibraryIndex(server.URL, "fixture", 42)
	if err != nil {
		t.Fatal(err)
	}
	v := make([]float32, 1536)
	v[0] = 1
	ids, e := idx.Before(t.Context(), v, at)
	if e != nil || len(ids) != 1 || ids[0] != 7 {
		t.Fatal("missing neighbor", e)
	}
}
