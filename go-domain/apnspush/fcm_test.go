package apnspush

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func fixtureFCMCredential(t *testing.T) []byte {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal("key generation failed")
	}
	raw, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal("key encoding failed")
	}
	b, _ := json.Marshal(map[string]string{
		"client_email": "push@fixture-project.iam.gserviceaccount.com", "project_id": "fixture-project",
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: raw})),
	})
	return b
}

func fakeFCM(t *testing.T, send http.HandlerFunc) (*FCMSender, *atomic.Int32) {
	t.Helper()
	s, err := NewFCMSender(fixtureFCMCredential(t))
	if err != nil || s.sendURL != "https://fcm.googleapis.com/v1/projects/fixture-project/messages:send" {
		t.Fatal("invalid provider setup")
	}
	var exchanges atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" {
			t.Error("wrong grant")
		}
		parts := strings.Split(r.FormValue("assertion"), ".")
		if len(parts) != 3 {
			t.Error("invalid assertion")
			return
		}
		digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
		signature, _ := base64.RawURLEncoding.DecodeString(parts[2])
		if rsa.VerifyPKCS1v15(&s.credential.Key.PublicKey, crypto.SHA256, digest[:], signature) != nil {
			t.Error("bad assertion signature")
		}
		var claims struct {
			Iss, Scope, Aud string
			Iat, Exp        int64
		}
		b, _ := base64.RawURLEncoding.DecodeString(parts[1])
		if json.Unmarshal(b, &claims) != nil || claims.Aud != s.tokenURL || claims.Iss != s.credential.ClientEmail || claims.Scope != messagingScope || claims.Exp-claims.Iat != 3600 {
			t.Error("bad assertion claims")
		}
		fmt.Fprintf(w, `{"access_token":"fixture-%d","expires_in":3600}`, exchanges.Add(1))
	})
	mux.HandleFunc("POST /send", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != fmt.Sprintf("Bearer fixture-%d", exchanges.Load()) || r.Header.Get("Content-Type") != "application/json" {
			t.Error("incorrect FCM headers")
		}
		send(w, r)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	s.client = server.Client()
	s.tokenURL = server.URL + "/token"
	s.sendURL = server.URL + "/send"
	return s, &exchanges
}

const (
	senderMismatch = `{"error":{"status":"PERMISSION_DENIED","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"SENDER_ID_MISMATCH"}]}}`
	badToken       = `{"error":{"status":"INVALID_ARGUMENT","message":"The registration token is not a valid FCM registration token","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"INVALID_ARGUMENT"}]}}`
	badPayload     = `{"error":{"status":"INVALID_ARGUMENT","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"INVALID_ARGUMENT"},{"@type":"type.googleapis.com/google.rpc.BadRequest","fieldViolations":[{"field":"message.data[0].value"}]}]}}`
	unregistered   = `{"error":{"details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"UNREGISTERED"}]}}`
)

func TestFCMTokenRefreshAndErrorClassification(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	type outcome struct {
		code            int
		body, after     string
		invalid, config bool
		delay           time.Duration
	}
	replies := make(chan outcome, 1)
	s, n := fakeFCM(t, func(w http.ResponseWriter, r *http.Request) {
		out := <-replies
		if out.after != "" {
			w.Header().Set("Retry-After", out.after)
		}
		w.WriteHeader(out.code)
		io.WriteString(w, out.body)
	})
	s.now = func() time.Time { return now }
	req := pushRequest{token: []byte("synthetic"), payload: []byte(`{"type":"installation_challenge"}`), expires: now.Add(2 * time.Hour)}
	for i, out := range []outcome{
		{code: 200}, {code: 200}, {code: 200},
		{code: 400, body: badToken, invalid: true},
		{code: 400, body: badPayload},
		{code: 400, body: `{"error":{"details":[{"@type":"type.googleapis.com/google.rpc.BadRequest","fieldViolations":[{"field":"message.token"}]}]}}`, invalid: true},
		{code: 400, body: `{"error":{"details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"INVALID_ARGUMENT"}]}}`},
		{code: 404, body: unregistered, invalid: true}, {code: 404, body: "{}"},
		{code: 429, delay: time.Minute},
		{code: 429, after: "invalid", delay: time.Minute},
		{code: 429, after: "0"},
		{code: 429, after: "3", delay: 3 * time.Second},
		{code: 429, after: "3601", delay: 3601 * time.Second},
		{code: 503},
		{code: 503, after: now.Add(time.Hour + 42*time.Second).Format(http.TimeFormat), delay: 42 * time.Second},
		{code: 403, body: senderMismatch},
		{code: 401, body: senderMismatch, config: true, delay: time.Minute},
		{code: 403, body: `{"error":{"message":"SENDER_ID_MISMATCH"}}`, config: true, delay: time.Minute},
	} {
		if i == 2 {
			now = now.Add(time.Hour)
		}
		replies <- out
		res, err := s.send(context.Background(), req)
		if err != nil || res.Status != out.code || res.InvalidToken != out.invalid || res.ConfigFailure != out.config || res.RetryAfter != out.delay {
			t.Fatalf("case %d: unexpected result", i)
		}
		if (i == 1 && n.Load() != 1) || (i == 2 && n.Load() != 2) {
			t.Fatal("token cache did not refresh at expiry")
		}
		if out.body == senderMismatch && out.code == 403 && (!s.configuredFor("fcm") || res.shouldRetry()) {
			t.Fatal("token-specific mismatch must only reject this message")
		}
		if out.config {
			if s.configuredFor("fcm") {
				t.Fatal("provider did not pause")
			}
			now = now.Add(time.Minute)
		}
	}
	if n.Load() != 3 {
		t.Fatal("authorization failure did not evict token")
	}
}

func TestFCMOAuthFailureBeforeDispatch(t *testing.T) {
	s, _ := fakeFCM(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected dispatch") })
	for _, code := range []int{429, 500, 502, 503, 504} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if code != 429 {
					w.Header().Set("Retry-After", "45")
				}
				w.WriteHeader(code)
			}))
			defer broken.Close()
			s.tokenURL = broken.URL
			result, err := s.send(context.Background(), pushRequest{})
			want := 45 * time.Second
			if code == 429 {
				want = time.Minute
			}
			if err != nil || result.Status != code || !result.shouldRetry() || result.RetryAfter != want || result.InvalidToken {
				t.Fatal("OAuth failure misclassified")
			}
		})
	}
}

func TestAPNsGatewayErrorsRemainRetryable(t *testing.T) {
	for _, code := range []int{502, 504} {
		if !(Result{Status: code}).shouldRetry() {
			t.Fatalf("APNs %d must remain retryable", code)
		}
	}
}
