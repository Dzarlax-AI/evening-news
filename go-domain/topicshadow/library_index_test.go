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
	created := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("api-key") != "fixture" || !strings.HasPrefix(r.URL.Path, "/collections/news_story_library_v1_42") {
			t.Error("wrong collection or credential")
		}
		switch strings.TrimPrefix(r.URL.Path, "/collections/news_story_library_v1_42") {
		case "/exists":
			io.WriteString(w, `{"result":{"exists":false}}`)
		case "":
			if r.Method == "PUT" {
				created = true
				return
			}
			io.WriteString(w, `{"result":{"config":{"params":{"vectors":{"size":1536,"distance":"Cosine"}}}}}`)
		case "/points/count":
			io.WriteString(w, `{"result":{"count":2}}`)
		case "/points":
			if r.URL.Query().Get("wait") != "true" {
				t.Error("not synchronous")
			}
			io.WriteString(w, `{"result":{"status":"completed"}}`)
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
	if n, e := idx.Ready(t.Context()); e != nil || n != 2 || !created {
		t.Fatal("collection not ready", e)
	}
	v := make([]float32, 1536)
	v[0] = 1
	if err = idx.Put(t.Context(), []LibraryPoint{{ID: 7, Vector: v, Payload: map[string]int64{"ready": at.UnixMicro()}}}); err != nil {
		t.Fatal(err)
	}
	ids, e := idx.Before(t.Context(), v, at)
	if e != nil || len(ids) != 1 || ids[0] != 7 {
		t.Fatal("missing neighbor", e)
	}
}
