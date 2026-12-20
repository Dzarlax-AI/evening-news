package httpui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Dzarlax-AI/evening-news/go-web/internal/auth"
	"github.com/Dzarlax-AI/evening-news/go-web/internal/transport"
)

func TestPushPlatformForwarding(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111111"
	ops := &fakePushOps{fakeBackendOps: &fakeBackendOps{raw: json.RawMessage(`{}`)}, status: 200}
	mux := http.NewServeMux()
	RegisterBackend(mux, auth.New(auth.Config{Username: "a", Password: "b", JWTSecret: "signing-key"}), ops)
	wrapped, _ := (transport.Policy{Development: true}).Wrap(mux)
	for _, method := range []string{"POST", "PUT"} {
		path := "/api/public/push/installations"
		prefix := `{"installation_id":"` + id + `",`
		if method == "PUT" {
			path += "/" + id
			prefix = `{"expected_version":1,`
		}
		for _, tc := range []struct {
			fields, token, environment string
			want                       int
		}{
			{"", "ff", "production", 200}, {`"platform":"ios",`, "ff", "production", 200},
			{`"platform":"android",`, strings.Repeat("61", 512), "production", 200},
			{`"platform":"android",`, strings.Repeat("61", 513), "production", 400},
			{`"platform":"android",`, "ff", "production", 400}, {`"platform":"android",`, "AB", "production", 400},
			{`"platform":"",`, "61", "production", 400}, {`"platform":"fcm",`, "61", "production", 400},
			{`"platform":null,`, "61", "production", 400}, {`"platform":"android","platform":"ios",`, "61", "production", 400},
			{"", "ff", "sandbox", 200},
			{`"platform":"ios",`, "ff", "sandbox", 200},
			{`"platform":"android",`, "61", "sandbox", 400},
		} {
			body := prefix + tc.fields + `"device_token":"` + tc.token + `","locale":"ru","environment":"` + tc.environment + `"}`
			req := httptest.NewRequest(method, "https://news.test"+path, strings.NewReader(body))
			req.RemoteAddr = "127.0.0.1:1234"
			req.Header.Set("Authorization", "Bearer "+strings.Repeat("A", 43))
			w := httptest.NewRecorder()
			ops.body = nil
			wrapped.ServeHTTP(w, req)
			if w.Code != tc.want || (tc.want == 200 && string(ops.body) != body) || (tc.want == 400 && ops.body != nil) {
				t.Fatalf("%s %s: HTTP %d, want %d", method, tc.fields, w.Code, tc.want)
			}
		}
	}
}
