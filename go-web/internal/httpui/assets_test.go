package httpui

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var staticRef = regexp.MustCompile(`(?:src|href)="(/static/[^"]+\.(?:css|js)(?:\?[^"]*)?)"`)
var hashedRef = regexp.MustCompile(`^/static/[^?]+\?v=[a-f0-9]{16}(?:&amp;locale=(?:ru|sr-Latn))?$`)

// staticRoot is a temp dir with symlinks resolved, as the /static/ handler
// compares resolved paths against its root.
func staticRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func writeStaticTree(t *testing.T, root, version string) {
	t.Helper()
	for _, asset := range []string{"css/dzarlax.css", "css/main.css", "css/editorial.css", "css/article-reader.css", "css/stories.css", "css/story-edition.css", "js/locale.js", "js/main.js", "js/stories.js", "js/article-reader.js"} {
		path := filepath.Join(root, filepath.FromSlash(asset))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(version+" "+asset), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func renderedStaticRefs(t *testing.T, mux *http.ServeMux, path string) []string {
	t.Helper()
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET %s = %d", path, w.Code)
	}
	var refs []string
	for _, m := range staticRef.FindAllStringSubmatch(w.Body.String(), -1) {
		refs = append(refs, m[1])
	}
	return refs
}

func TestPublicPagesLinkHashedAssets(t *testing.T) {
	root := staticRoot(t)
	writeStaticTree(t, root, "one")
	f := storyFake{&fakeReader{}}
	h := New(Config{Reader: &localizedStoryFake{storyFake: f}, TemplatesDir: "../../templates", StaticDir: root})
	mux := http.NewServeMux()
	h.Register(mux)
	h.RegisterStoryReader(mux, f)

	for _, page := range []string{"/", "/sr/", "/stories", "/stories?edition=2", "/sr/stories?edition=2"} {
		refs := renderedStaticRefs(t, mux, page)
		if len(refs) == 0 {
			t.Fatalf("%s links no static assets", page)
		}
		for _, ref := range refs {
			if !hashedRef.MatchString(ref) {
				t.Errorf("%s links %s without a content hash", page, ref)
			}
		}
	}
	main := func(page string) string {
		for _, ref := range renderedStaticRefs(t, mux, page) {
			if strings.HasPrefix(ref, "/static/js/main.js?") {
				return ref
			}
		}
		t.Fatalf("%s does not load main.js", page)
		return ""
	}
	ru, sr := main("/"), main("/sr/")
	if !strings.HasSuffix(ru, "&amp;locale=ru") || !strings.HasSuffix(sr, "&amp;locale=sr-Latn") {
		t.Fatalf("main.js must keep its locale: %s %s", ru, sr)
	}

	// A changed file gets a new URL on the next render.
	before := renderedStaticRefs(t, mux, "/")
	writeStaticTree(t, root, "two!")
	after := renderedStaticRefs(t, mux, "/")
	if len(before) != len(after) {
		t.Fatalf("asset lists differ: %v %v", before, after)
	}
	for i := range before {
		if before[i] == after[i] {
			t.Errorf("%s kept its URL after the file changed", before[i])
		}
	}
}

func TestStaticCacheControlFollowsHash(t *testing.T) {
	root := staticRoot(t)
	writeStaticTree(t, root, "one")
	h := New(Config{Reader: &fakeReader{}, TemplatesDir: "../../templates", StaticDir: root})
	mux := http.NewServeMux()
	h.Register(mux)
	get := func(path string) string {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s = %d", path, w.Code)
		}
		return w.Header().Get("Cache-Control")
	}
	const immutable = "public, max-age=31536000, immutable"
	for _, tc := range []struct{ asset, locale string }{{"css/main.css", ""}, {"js/main.js", "ru"}, {"js/main.js", "sr-Latn"}} {
		url := strings.ReplaceAll(h.assets.URL(tc.asset, tc.locale), "&amp;", "&")
		if got := get(url); got != immutable {
			t.Errorf("%s: Cache-Control %q, want %q", url, got, immutable)
		}
	}
	for _, path := range []string{"/static/css/main.css", "/static/css/main.css?v=0000000000000000", "/static/js/main.js?v=0000000000000000&locale=ru"} {
		if got := get(path); got != "no-cache" {
			t.Errorf("%s: Cache-Control %q, want no-cache", path, got)
		}
	}
	// main.js is translated per locale, so each locale needs its own URL.
	if h.assets.URL("js/main.js", "ru") == h.assets.URL("js/main.js", "sr-Latn") {
		t.Fatal("localized scripts need a URL per locale")
	}
}

func TestTemplatesLinkNoFixedStaticAssets(t *testing.T) {
	fixed := regexp.MustCompile(`["'(]/static/[^"')]+\.(?:css|js)`)
	err := filepath.Walk("../../templates", func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if m := fixed.Find(body); m != nil {
			t.Errorf("%s links %s; use {{asset \"...\"}}", path, m)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
