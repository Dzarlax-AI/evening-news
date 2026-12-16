package httpui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func serbianPathMux() *http.ServeMux {
	f := storyFake{&fakeReader{article: map[string]any{"title": "Naslov", "summary": "Sažetak", "is_advertisement": false}}}
	reader := &localizedStoryFake{storyFake: f}
	mux := http.NewServeMux()
	h := testHandler(reader)
	h.Register(mux)
	h.RegisterStoryReader(mux, f)
	return mux
}

type localizedStoryFake struct{ storyFake }

func (*localizedStoryFake) SupportsPublicLocale(locale string) bool { return locale == "sr-Latn" }

func TestLegacySerbianPageURLsRedirectToPrefix(t *testing.T) {
	mux := serbianPathMux()
	for path, want := range map[string]string{
		"/?locale=sr-Latn":               "/sr/",
		"/list?locale=sr-Latn":           "/sr/list",
		"/search?q=cloud&locale=sr-Latn": "/sr/search?q=cloud",
		"/article/5?locale=sr-Latn":      "/sr/article/5",
		"/digest/2026-10-26?locale=sr-Latn&edition=8c93bb34-383d-449c-9e85-28aa9121a4fe": "/sr/digest/2026-10-26?edition=8c93bb34-383d-449c-9e85-28aa9121a4fe",
		"/stories?edition=2&locale=sr-Latn":                                              "/sr/stories?edition=2",
		"/sr/search?q=cloud&locale=ru":                                                   "/search?q=cloud",
		"/sr/article/5?locale=sr-Latn":                                                   "/sr/article/5",
		"/sr":                                                                            "/sr/",
	} {
		w := request(mux, "GET", path)
		if w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != want {
			t.Errorf("%s: status=%d location=%q, want %q", path, w.Code, w.Header().Get("Location"), want)
		}
	}
}

func TestSerbianRedirectLeavesAPIAndStaticAlone(t *testing.T) {
	mux := serbianPathMux()
	for _, path := range []string{"/api/public/feed?locale=sr-Latn", "/api/public/stories?locale=ru", "/static/js/main.js?locale=sr-Latn", "/?locale=ru"} {
		if w := request(mux, "GET", path); w.Code == http.StatusMovedPermanently {
			t.Errorf("%s was redirected to %q", path, w.Header().Get("Location"))
		}
	}
	for _, path := range []string{"/sr/api/public/feed", "/sr/static/js/main.js", "/sr/admin", "/sr/login", "/sr/sr/", "/sr/news", "/sr/search?locale=bad"} {
		if w := request(mux, "GET", path); w.Code != http.StatusNotFound {
			t.Errorf("%s: status=%d, want 404", path, w.Code)
		}
	}
}

func TestSerbianPrefixServesSerbianPages(t *testing.T) {
	mux := serbianPathMux()
	home := request(mux, "GET", "/sr/")
	body := home.Body.String()
	if home.Code != http.StatusOK || !strings.Contains(body, `lang="sr-Latn"`) || !strings.Contains(body, `rel="canonical" href="/sr/"`) ||
		!strings.Contains(body, `hreflang="ru" href="/"`) || !strings.Contains(body, `hreflang="sr-Latn" href="/sr/"`) ||
		!strings.Contains(body, `href="/sr/search"`) || strings.Contains(body, `?locale=sr-Latn" class`) || strings.Contains(body, `href="/search?locale`) {
		t.Fatalf("Serbian home: status=%d body=%s", home.Code, body)
	}
	search := request(mux, "GET", "/sr/search?q=cloud")
	if !strings.Contains(search.Body.String(), `rel="canonical" href="/sr/search?q=cloud"`) || !strings.Contains(search.Body.String(), `hreflang="ru" href="/search?q=cloud"`) {
		t.Fatalf("Serbian search metadata: %s", search.Body.String())
	}
	ru := request(mux, "GET", "/search?q=cloud")
	if !strings.Contains(ru.Body.String(), `lang="ru"`) || !strings.Contains(ru.Body.String(), `rel="canonical" href="/search?q=cloud"`) || !strings.Contains(ru.Body.String(), `hreflang="sr-Latn" href="/sr/search?q=cloud"`) {
		t.Fatalf("Russian search metadata: %s", ru.Body.String())
	}
	article := request(mux, "GET", "/sr/article/1")
	if article.Code != http.StatusOK || !strings.Contains(article.Body.String(), `lang="sr-Latn"`) || !strings.Contains(article.Body.String(), `rel="canonical" href="/sr/article/1"`) || !strings.Contains(article.Body.String(), `class="editorial-back" href="/sr/"`) {
		t.Fatalf("Serbian article: status=%d body=%s", article.Code, article.Body.String())
	}
	stories := request(mux, "GET", "/sr/stories?edition=2")
	if stories.Code != http.StatusOK || !strings.Contains(stories.Body.String(), `<html lang="sr-Latn">`) {
		t.Fatalf("Serbian stories: status=%d", stories.Code)
	}
	if w := request(mux, "GET", "/stories?edition=2"); !strings.Contains(w.Body.String(), `<html lang="ru">`) {
		t.Fatal("Russian stories lost their language")
	}
}

func TestLegacySerbianRedirectWithEscapedPath(t *testing.T) {
	h := redirectLegacySerbian(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) })
	for in, want := range map[string]string{
		"/%73earch?locale=sr-Latn": "/sr/%73earch",
		"/search?locale=sr-Latn":   "/sr/search",
	} {
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest(http.MethodGet, in, nil))
		if rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != want {
			t.Fatalf("%s: %d %q", in, rec.Code, rec.Header().Get("Location"))
		}
	}
}
