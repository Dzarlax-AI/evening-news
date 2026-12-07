package httpui

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Dzarlax-AI/evening-news/go-web/internal/repositories"
)

type mediaReader struct {
	fakeReader
	assets map[string]repositories.MediaAsset
	err    error
}

func (m *mediaReader) MediaAsset(_ context.Context, sha string) (repositories.MediaAsset, bool, error) {
	if m.err != nil {
		return repositories.MediaAsset{}, false, m.err
	}
	a, ok := m.assets[sha]
	return a, ok, nil
}

func TestMediaServesImmutableAssets(t *testing.T) {
	sha := strings.Repeat("a", 64)
	reader := &mediaReader{assets: map[string]repositories.MediaAsset{sha: {ContentType: "image/png", Bytes: []byte("png-bytes")}}}
	mux := http.NewServeMux()
	New(Config{Reader: reader}).Register(mux)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/media/"+sha+".png", nil))
	if rec.Code != 200 || rec.Body.String() != "png-bytes" || rec.Header().Get("Content-Type") != "image/png" ||
		rec.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("response %d %q %v", rec.Code, rec.Body.String(), rec.Header())
	}

	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/media/"+sha+".png", nil)
	req.Header.Set("If-None-Match", `"`+sha+`"`)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
		t.Fatalf("conditional response %d", rec.Code)
	}

	for _, header := range []string{"*", `"other", "` + sha + `"`, `W/"` + sha + `"`} {
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodGet, "/media/"+sha+".png", nil)
		req.Header.Set("If-None-Match", header)
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotModified {
			t.Errorf("If-None-Match %s = %d", header, rec.Code)
		}
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/media/"+sha+".png", nil)
	req.Header.Set("If-None-Match", `"other"`)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("non-matching tag = %d", rec.Code)
	}

	for _, path := range []string{"/media/" + sha + ".jpg", "/media/" + strings.Repeat("b", 64) + ".png", "/media/" + sha + ".svg", "/media/" + strings.ToUpper(sha) + ".png", "/media/..%2Fetc.png"} {
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s = %d", path, rec.Code)
		}
	}

	reader.err = errors.New("database unavailable")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/media/"+sha+".png", nil))
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("database failure = %d %v", rec.Code, rec.Header())
	}
}

func TestMediaWithoutAssetReaderIsNotFound(t *testing.T) {
	mux := http.NewServeMux()
	New(Config{Reader: &fakeReader{}}).Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/media/"+strings.Repeat("a", 64)+".png", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status %d", rec.Code)
	}
}
