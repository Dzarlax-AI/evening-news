package airuntime

import (
	"context"
	"encoding/json"
	"github.com/Dzarlax-AI/evening-news/go-domain/telegramdelivery"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type telegramRoundTrip func(*http.Request) (*http.Response, error)

func (f telegramRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestAlertSettingsUnavailableUsesConfiguredServiceOnce(t *testing.T) {
	s := NewServer(Config{RPS: 3, TelegramToken: "fixture", TelegramMain: "main-default", TelegramService: "service-default", TelegramEndpoint: "https://fixture.invalid"}, nil)
	calls := 0
	s.client = &http.Client{Transport: telegramRoundTrip(func(r *http.Request) (*http.Response, error) {
		calls++
		var payload map[string]any
		if json.NewDecoder(r.Body).Decode(&payload) != nil || payload["chat_id"] != "service-default" {
			t.Error("wrong logical destination")
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":{"message_id":1}}`)), Request: r}, nil
	})}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	result, err := s.SendServiceTest(ctx, "synthetic alert")
	if err != nil || result.State != telegramdelivery.Sent || calls != 1 {
		t.Fatalf("state=%s posts=%d err=%v", result.State, calls, err)
	}
}
