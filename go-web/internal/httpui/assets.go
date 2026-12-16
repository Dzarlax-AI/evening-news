package httpui

import (
	"crypto/sha256"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"
)

// Static CSS and JS are linked with a content hash (?v=...), so a deploy never
// pairs new HTML with stale cached assets: a changed file gets a new URL, and a
// URL whose hash matches the file on disk can be cached for a year.
//
// Templates parsed by loadTemplate call {{asset "css/main.css"}}. Pages served
// as raw HTML (login, setup, the legacy story reader, feed fragments) carry the
// same {{asset "..."}} markers and pass through expand.

// localizedAssets are rewritten per locale by the /static/ handler, so their
// hash covers the translated body and their URL carries the locale.
var localizedAssets = map[string]bool{"js/main.js": true, "js/onboarding.js": true}

var assetMarker = regexp.MustCompile(`\{\{\s*asset\s+"([^"]+)"\s*\}\}`)

type assetResolver struct {
	dir   string
	mu    sync.Mutex
	cache map[string]assetVersion
}

type assetVersion struct {
	size    int64
	modTime time.Time
	hash    string
}

func newAssetResolver(dir string) *assetResolver {
	return &assetResolver{dir: dir, cache: map[string]assetVersion{}}
}

// staticAssets serves the package-level pages (setup, login, API docs), which
// are registered without a Handler and use the same static root as news-web.
var staticAssets = newAssetResolver("../web/static")

func assetLocale(asset, locale string) string {
	if !localizedAssets[asset] {
		return ""
	}
	if locale != "sr-Latn" {
		return "ru"
	}
	return locale
}

// version returns the content hash of asset as served for locale.
func (a *assetResolver) version(asset, locale string) (string, bool) {
	locale = assetLocale(asset, locale)
	path := filepath.Join(a.dir, filepath.FromSlash(asset))
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return "", false
	}
	key := asset + "|" + locale
	a.mu.Lock()
	cached, ok := a.cache[key]
	a.mu.Unlock()
	if ok && cached.size == info.Size() && cached.modTime.Equal(info.ModTime()) {
		return cached.hash, true
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	if locale != "" {
		body = []byte(translateUISource(string(body), locale))
	}
	sum := sha256.Sum256(body)
	hash := fmt.Sprintf("%x", sum[:8])
	a.mu.Lock()
	a.cache[key] = assetVersion{size: info.Size(), modTime: info.ModTime(), hash: hash}
	a.mu.Unlock()
	return hash, true
}

// URL is the hashed URL of asset (a path under the static root, such as
// "css/main.css"). A missing file falls back to its plain URL.
func (a *assetResolver) URL(asset, locale string) string {
	path := "/static/" + asset
	separator := "?"
	if hash, ok := a.version(asset, locale); ok {
		path += separator + "v=" + hash
		separator = "&"
	}
	if l := assetLocale(asset, locale); l != "" {
		path += separator + "locale=" + url.QueryEscape(l)
	}
	return path
}

// expand replaces {{asset "..."}} markers in raw HTML with hashed URLs.
func (a *assetResolver) expand(source, locale string) string {
	return assetMarker.ReplaceAllStringFunc(source, func(marker string) string {
		return a.URL(assetMarker.FindStringSubmatch(marker)[1], locale)
	})
}

// cacheControl is the Cache-Control for a /static/ response: immutable when
// the request names the current hash, revalidated otherwise.
func (a *assetResolver) cacheControl(asset, locale, requested string) string {
	if requested != "" {
		if hash, ok := a.version(asset, locale); ok && hash == requested {
			return "public, max-age=31536000, immutable"
		}
	}
	return "no-cache"
}
