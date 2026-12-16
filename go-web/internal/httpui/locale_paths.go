package httpui

import (
	"context"
	"net/http"
	"net/url"
	"strings"
)

// serbianPathPrefix marks the Serbian (Latin) twin of a public reading page:
// /sr/, /sr/search, /sr/article/{id}, /sr/digest/{date}, /sr/stories.
// Russian pages keep their unprefixed paths.
const serbianPathPrefix = "/sr"

type serbianPathKey struct{}

func withSerbianPath(ctx context.Context) context.Context {
	return context.WithValue(ctx, serbianPathKey{}, true)
}

func hasSerbianPath(r *http.Request) bool {
	return r.Context().Value(serbianPathKey{}) != nil
}

// isPublicPagePath reports whether path is a public HTML reading page that has
// a /sr twin. API, admin, auth, setup and static paths never do.
func isPublicPagePath(path string) bool {
	switch path {
	case "/", "/list", "/search", "/stories", "/digest":
		return true
	}
	return strings.HasPrefix(path, "/article/") || strings.HasPrefix(path, "/digest/")
}

// isPublicPageEscaped classifies an escaped path (as in URL.EscapedPath) by its
// decoded form, so /%73earch is the same page as /search.
func isPublicPageEscaped(path string) bool {
	if plain, err := url.PathUnescape(path); err == nil {
		path = plain
	}
	return isPublicPagePath(path)
}

// localizedPagePath gives the path a reading page has in locale. path may be
// escaped; its escaping is kept in the result.
func localizedPagePath(locale, path string) string {
	if locale != "sr-Latn" || !isPublicPageEscaped(path) {
		return path
	}
	return serbianPathPrefix + path
}

// localizedPageURL builds a same-origin link to path in locale. Reading pages
// carry the language in the path; other pages keep the locale query parameter.
func localizedPageURL(locale, path string, query url.Values) string {
	q := url.Values{}
	for k, v := range query {
		if k != "locale" {
			q[k] = append([]string(nil), v...)
		}
	}
	if locale == "sr-Latn" && !isPublicPageEscaped(path) {
		q.Set("locale", locale)
	}
	out := localizedPagePath(locale, path)
	if encoded := q.Encode(); encoded != "" {
		out += "?" + encoded
	}
	return out
}

// serbianPrefix serves /sr/... by dispatching the unprefixed reading page with
// the Serbian locale. Explicit locale parameters are redirected away so every
// page has a single address.
func serbianPrefix(mux *http.ServeMux) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, serbianPathPrefix)
		if !isPublicPagePath(rest) {
			http.NotFound(w, r)
			return
		}
		query := r.URL.Query()
		if values, supplied := query["locale"]; supplied {
			if len(values) != 1 || (values[0] != "ru" && values[0] != "sr-Latn") {
				http.NotFound(w, r)
				return
			}
			http.Redirect(w, r, localizedPageURL(values[0], rest, query), http.StatusMovedPermanently)
			return
		}
		inner := r.WithContext(withSerbianPath(r.Context()))
		u := *r.URL
		u.Path, u.RawPath = rest, ""
		inner.URL = &u
		mux.ServeHTTP(w, inner)
	}
}

// redirectLegacySerbian moves old ?locale=sr-Latn page addresses to /sr/....
func redirectLegacySerbian(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !hasSerbianPath(r) && isPublicPagePath(r.URL.Path) {
			query := r.URL.Query()
			if values := query["locale"]; len(values) == 1 && values[0] == "sr-Latn" {
				http.Redirect(w, r, localizedPageURL("sr-Latn", r.URL.EscapedPath(), query), http.StatusMovedPermanently)
				return
			}
		}
		next(w, r)
	}
}
