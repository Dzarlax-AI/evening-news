package webbackend

import (
	"net/http/httptest"
	"testing"
)

func TestStoryPilotAccess(t *testing.T) {
	h := Boundary{Token: "test", Next: (&Server{Guard: testGuard{}}).Handler()}
	for _, tc := range []struct {
		token, method, query string
		want                 int
	}{
		{"other", "GET", "", 401},
		{"test", "GET", "?debug=true", 422},
		{"test", "GET", "", 503},
		{"test", "POST", "", 405},
	} {
		r := httptest.NewRequest(tc.method, "/internal/web/v1/topics/pilot"+tc.query, nil)
		r.Header.Set("Authorization", "Bearer "+tc.token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%s %s status %d, want %d", tc.method, tc.query, w.Code, tc.want)
		}
	}
}
