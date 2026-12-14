package webbackend

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestStoryLibraryAccess(t *testing.T) {
	h := Boundary{Token: "test", Next: (&Server{Guard: testGuard{}}).Handler()}
	body := `{"action":"detach","run_id":1,"revision":1,"article_id":4}`
	for _, tc := range []struct {
		token, method, path, body string
		want                      int
	}{
		{"other", "GET", "", "", 401},
		{"other", "GET", "?group=proposals", "", 401},
		{"test", "GET", "?group=proposals", "", 503},
		{"test", "GET", "?group=proposals&from=2026-01-01", "", 422},
		{"test", "GET", "/3?group=proposals", "", 422},
		{"other", "POST", "/2/review", body, 401},
		{"test", "POST", "/2", body, 405},
		{"test", "GET", "/2/review", "", 405},
		{"test", "GET", "", "", 503},
		{"test", "GET", "?group=revived&offset=25&q=title&from=2026-03-29&to=2026-03-29", "", 503},
		{"test", "GET", "/3?as_of=2026-02-03", "", 503},
		{"test", "GET", "/3?from=2026-02-03", "", 422},
		{"test", "GET", "/0", "", 422},
		{"test", "GET", "/+1", "", 422},
		{"test", "GET", "?id=5", "", 422},
		{"test", "GET", "?as_of=2026-02-29", "", 422},
		{"test", "GET", "?from=2026-02-04&to=2026-02-03", "", 422},
		{"test", "GET", "?from=2026-02-04&as_of=2026-02-03", "", 422},
		{"test", "GET", "?group=revived&group=ready", "", 422},
		{"test", "GET", "?offset=-2", "", 422},
		{"test", "GET", "?q=%00", "", 422},
		{"test", "POST", "/2/review", body, 503},
		{"test", "POST", "/2/review?as_of=2026-01-02", body, 422},
		{"test", "POST", "/0/review", body, 422},
		{"test", "POST", "/2/review", strings.Replace(body, "detach", "merge", 1), 422},
		{"test", "POST", "/2/review", strings.Replace(body, `"revision":1`, `"revision":0`, 1), 422},
		{"test", "POST", "/2/review", strings.Replace(body, `"run_id":1,`, "", 1), 422},
		{"test", "POST", "/2/review", strings.Replace(body, "{", `{"extra":0,`, 1), 422},
		{"test", "POST", "/2/review", strings.Replace(body, "{", `{"revision":2,`, 1), 422},
	} {
		r := httptest.NewRequest(tc.method, "/internal/web/v1/topics/library"+tc.path, strings.NewReader(tc.body))
		r.Header.Set("Authorization", "Bearer "+tc.token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%s %s returned %d, expected %d", tc.method, tc.path, w.Code, tc.want)
		}
		if (tc.want == 422 || tc.want == 503) && w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatal("missing cache policy")
		}
	}
}

func TestStoryLibraryBelgradeDay(t *testing.T) {
	for date, duration := range map[string]time.Duration{"2026-03-29": 23 * time.Hour, "2026-10-25": 25 * time.Hour} {
		q, ok := parseLibraryQuery("as_of="+date+"&from="+date+"&to="+date, "")
		if !ok || !q.Until.Equal(q.Before) || q.Until.Sub(q.From) != duration {
			t.Errorf("wrong local bounds %s", date)
		}
	}
}
