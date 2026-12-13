package webbackend

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestStoryArchiveAccess(t *testing.T) {
	h := Boundary{Token: "test", Next: (&Server{Guard: testGuard{}}).Handler()}
	for _, tc := range []struct {
		token, method, query string
		want                 int
	}{
		{"other", "GET", "", 401},
		{"test", "POST", "", 405},
		{"test", "GET", "", 503},
		{"test", "GET", "?group=ready&offset=25&q=focus", 503},
		{"test", "GET", "?id=7", 503},
		{"test", "GET", "?q=" + url.QueryEscape(strings.Repeat("я", 200)), 503},
		{"test", "GET", "?q=" + url.QueryEscape(strings.Repeat("я", 201)), 422},
		{"test", "GET", "?q=%00", 422},
		{"test", "GET", "?q=%ff", 422},
		{"test", "GET", "?q=%zz", 422},
		{"test", "GET", "?id=0", 422},
		{"test", "GET", "?offset=-1", 422},
		{"test", "GET", "?offset=1000000000000000000000000", 422},
		{"test", "GET", "?q=a&q=b", 422},
		{"test", "GET", "?group=unknown", 422},
		{"test", "GET", "?group=", 422},
		{"test", "GET", "?id=7&debug=1", 422},
	} {
		r := httptest.NewRequest(tc.method, "/internal/web/v1/topics/archive"+tc.query, nil)
		r.Header.Set("Authorization", "Bearer "+tc.token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%s %.40s returned %d, expected %d", tc.method, tc.query, w.Code, tc.want)
		}
		if (tc.want == 422 || tc.want == 503) && w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatal("missing private cache policy")
		}
	}
}
