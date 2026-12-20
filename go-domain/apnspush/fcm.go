package apnspush

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-domain/credentialstore"
)

const (
	googleTokenURL = "https://oauth2.googleapis.com/token"
	messagingScope = "https://www.googleapis.com/auth/firebase.messaging"
)

// One sender per credential revision. The endpoints are injectable in tests
// only. Never follow redirects carrying a JWT, token or notification body.
type FCMSender struct {
	credential        credentialstore.FCMCredential
	client            *http.Client
	tokenURL, sendURL string
	now               func() time.Time

	mu                     sync.Mutex
	access                 string
	refreshAt, pausedUntil time.Time
}

func NewFCMSender(raw []byte) (*FCMSender, error) {
	c, err := credentialstore.ParseFCMCredential(raw)
	if err != nil {
		return nil, err
	}
	return &FCMSender{
		credential: c, now: time.Now, tokenURL: googleTokenURL,
		sendURL: "https://fcm.googleapis.com/v1/projects/" + c.ProjectID + "/messages:send",
		client:  &http.Client{Timeout: 15 * time.Second, Transport: http.DefaultTransport.(*http.Transport).Clone(), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}, nil
}
func (s *FCMSender) CloseIdleConnections() { s.client.CloseIdleConnections() }
func (s *FCMSender) configuredFor(provider string) bool {
	if provider != "fcm" || s == nil || s.credential.Key == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.now().Before(s.pausedUntil)
}

func (s *FCMSender) assertion(now time.Time) (string, error) {
	enc := base64.RawURLEncoding.EncodeToString
	claims, _ := json.Marshal(map[string]any{"iss": s.credential.ClientEmail, "scope": messagingScope, "aud": s.tokenURL, "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()})
	input := enc([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + enc(claims)
	sum := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, s.credential.Key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return input + "." + enc(sig), nil
}

// A failed exchange never submitted a push. Keep it distinct from an
// ambiguous messages:send transport failure.
func (s *FCMSender) accessToken(ctx context.Context) (string, Result) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if s.access != "" && now.Before(s.refreshAt) {
		return s.access, Result{}
	}
	assertion, err := s.assertion(now)
	if err != nil {
		return "", Result{ConfigFailure: true}
	}
	form := url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"}, "assertion": {assertion}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", Result{ConfigFailure: true}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := s.client.Do(req)
	if err != nil {
		return "", Result{Retryable: true}
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", Result{Status: resp.StatusCode, ConfigFailure: resp.StatusCode != 429 && resp.StatusCode < 500, RetryAfter: fcmRetryAfter(resp, s.now())}
	}
	var reply struct {
		Access   string `json:"access_token"`
		Lifetime int64  `json:"expires_in"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 16384)).Decode(&reply) != nil || reply.Access == "" || strings.ContainsAny(reply.Access, " \r\n\t") || reply.Lifetime <= 0 {
		return "", Result{Retryable: true}
	}
	s.access = reply.Access
	ttl := time.Duration(min(reply.Lifetime, 3600)) * time.Second
	s.refreshAt = now.Add(ttl - min(ttl/10, time.Minute))
	return s.access, Result{}
}

func (s *FCMSender) send(ctx context.Context, r pushRequest) (Result, error) {
	token, res := s.accessToken(ctx)
	if token != "" {
		now := s.now()
		if !r.expires.After(now) {
			return Result{}, nil
		}
		payload, err := fcmPayload(r, now)
		if err != nil {
			return Result{}, nil
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.sendURL, bytes.NewReader(payload))
		if err != nil {
			return Result{ConfigFailure: true}, nil
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := s.client.Do(req)
		if err != nil {
			return Result{}, errors.New("FCM transport outcome unknown")
		}
		defer resp.Body.Close()
		res.Status = resp.StatusCode
		// A gateway can lose the upstream acknowledgement after submission.
		// This rule applies only to messages:send, never to the OAuth exchange.
		if res.Status == http.StatusBadGateway || res.Status == http.StatusGatewayTimeout {
			return res, errors.New("FCM gateway outcome unknown")
		}
		res.RetryAfter = fcmRetryAfter(resp, s.now())
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 16384))
		res.InvalidToken, res.ConfigFailure = classifyFCMError(res.Status, body)
	}
	if res.ConfigFailure {
		s.mu.Lock()
		s.access = ""
		res.RetryAfter = max(time.Minute, res.RetryAfter)
		s.pausedUntil = s.now().Add(res.RetryAfter)
		s.mu.Unlock()
	}
	return res, nil
}

func fcmRetryAfter(resp *http.Response, now time.Time) time.Duration {
	value := resp.Header.Get("Retry-After")
	// No job lives longer than one day. Saturate larger delays beyond expiry.
	if n, err := strconv.ParseUint(value, 10, 64); err == nil {
		return time.Duration(min(n, 86400)) * time.Second
	}
	if at, err := http.ParseTime(value); err == nil {
		return min(24*time.Hour, max(0, at.Sub(now)))
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return time.Minute
	}
	return 0
}

func classifyFCMError(status int, raw []byte) (invalidToken, configFailure bool) {
	configFailure = status == 401 || status == 403
	if status != 400 && status != 404 && status != 403 {
		return false, configFailure
	}
	var reply struct {
		Error struct {
			Message string
			Details []struct {
				Type            string `json:"@type"`
				ErrorCode       string
				FieldViolations []struct{ Field string }
			}
		}
	}
	if json.Unmarshal(raw, &reply) != nil {
		return false, configFailure
	}
	tokenField, invalid := false, false
	for _, detail := range reply.Error.Details {
		switch detail.Type {
		case "type.googleapis.com/google.firebase.fcm.v1.FcmError":
			if status == 403 && detail.ErrorCode == "SENDER_ID_MISMATCH" {
				return false, false
			}
			if status == 404 && detail.ErrorCode == "UNREGISTERED" {
				return true, false
			}
			invalid = detail.ErrorCode == "INVALID_ARGUMENT"
		case "type.googleapis.com/google.rpc.BadRequest":
			if status != 400 {
				continue
			}
			for _, v := range detail.FieldViolations {
				if v.Field != "message.token" {
					return false, configFailure
				}
				tokenField = true
			}
		}
	}
	// Generic INVALID_ARGUMENT also covers malformed data and invalid TTL.
	return status == 400 && (tokenField || (invalid && reply.Error.Message == "The registration token is not a valid FCM registration token")), configFailure
}

// Reuse the queue's localized alert and resolved live story key. Decode
// integers directly to avoid losing precision on 64-bit navigation keys.
func fcmPayload(r pushRequest, now time.Time) ([]byte, error) {
	var p struct {
		APS                       struct{ Alert struct{ Title, Body string } }
		Type, Locale, Date, Nonce string
		InstallationID            string `json:"installation_id"`
		SubscriptionVersion       int64  `json:"subscription_version"`
		EditionID                 string `json:"edition_id"`
		Key, Version              int64
		Test                      bool
	}
	if json.Unmarshal(r.payload, &p) != nil {
		return nil, ErrRequest
	}
	data := map[string]string{"type": p.Type}
	android := map[string]any{"ttl": itoa64(max(0, int64(r.expires.Sub(now)/time.Second))) + "s"}
	message := map[string]any{"token": string(r.token), "data": data, "android": android}
	switch p.Type {
	case "installation_challenge":
		data["installation_id"] = p.InstallationID
		data["subscription_version"] = itoa64(p.SubscriptionVersion)
		data["nonce"] = p.Nonce
	case "story_update", "digest_ready":
		data["version"] = itoa64(p.Version)
		data["locale"] = p.Locale
		channel, tag := "digests", "digest-"+r.collapse
		if p.Type == "story_update" {
			channel, tag = "stories", r.collapse
			data["key"] = itoa64(p.Key)
		} else {
			data["edition_id"] = p.EditionID
			data["date"] = p.Date
			if p.Test {
				data["test"] = "true"
				tag = "test-" + tag
			}
		}
		message["notification"] = map[string]string{"title": p.APS.Alert.Title, "body": p.APS.Alert.Body}
		android["notification"] = map[string]string{"channel_id": channel, "tag": tag}
	default:
		return nil, ErrRequest
	}
	return json.Marshal(map[string]any{"message": message})
}
