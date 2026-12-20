package airuntime

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-domain/analysis"
	ai "github.com/Dzarlax-AI/go-ai"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func response(status int, headers http.Header, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: headers, Body: io.NopCloser(strings.NewReader(body)), Request: nil}
}

func TestLegacyUsageAccountingFixtureParity(t *testing.T) {
	data, err := os.ReadFile("../../tests/fixtures/ai-runtime-v1/legacy_usage.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Rates struct {
			Input  float64 `json:"input_per_1m"`
			Output float64 `json:"output_per_1m"`
			Cached float64 `json:"cached_per_1m"`
		} `json:"rates"`
		Cases []struct {
			Name     string         `json:"name"`
			Usage    map[string]any `json:"usage"`
			Expected map[string]any `json:"expected_insert"`
		} `json:"cases"`
	}
	if err = json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	config := Config{InputRate: fixture.Rates.Input, OutputRate: fixture.Rates.Output, CachedRate: fixture.Rates.Cached}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			get := func(key string) int { v, _ := tc.Usage[key].(float64); return int(v) }
			accounting := get("prompt_tokens") + get("completion_tokens")
			if total, ok := tc.Usage["total_tokens"].(float64); ok && total > 0 {
				accounting = int(total)
			}
			rec := usageRecord{domain: "fixture.invalid", analysisType: "synthetic_analysis", usage: analysis.Usage{PromptTokens: get("prompt_tokens"), CompletionTokens: get("completion_tokens"), CachedTokens: get("cached_tokens"), TotalTokens: get("total_tokens")}, accountingTokens: accounting, accountingTokenSet: true}
			actual := usageInsert(rec, config)
			want := tc.Expected
			if actual["domain"] != want["domain"] || actual["analysis_type"] != want["analysis_type"] || actual["tokens_used"] != int(want["tokens_used"].(float64)) {
				t.Fatalf("insert mismatch got=%#v want=%#v", actual, want)
			}
			if math.Abs(actual["cost"].(float64)-want["cost"].(float64)) > 1e-12 {
				t.Fatalf("cost=%v want=%v", actual["cost"], want["cost"])
			}
			gotJSON, _ := json.Marshal(actual["result"])
			wantJSON, _ := json.Marshal(want["result"])
			if !reflect.DeepEqual(gotJSON, wantJSON) {
				t.Fatalf("token detail got=%s want=%s", gotJSON, wantJSON)
			}
		})
	}
}

func TestSharedPermitAndProviderUseOneWindow(t *testing.T) {
	limiter := NewSlidingWindow(2)
	s := NewServer(Config{APIKey: "test", Endpoint: "https://fixture.invalid/v1/models", Model: "gemini-2", RPS: 2}, nil)
	s.limiter = limiter
	s.client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return response(200, nil, `{"candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"ok"}]}}],"usageMetadata":{}}`), nil
	})}
	request := generateRequest{Prompt: "x", Options: generateOptions{Temperature: .1, MaxTokens: 20}}
	start := time.Now()
	done := make(chan error, 1)
	snap, err := s.snapshot(context.Background(), "text")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, err := s.generateWithSnapshot(context.Background(), snap, request); done <- err }()
	if err := limiter.Acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := limiter.Acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed < 900*time.Millisecond {
		t.Fatalf("third admission did not wait for shared window: %v", elapsed)
	}
}

func TestProviderCancellationDoesNotReplay(t *testing.T) {
	var calls atomic.Int32
	s := NewServer(Config{APIKey: "test", Endpoint: "https://fixture.invalid/v1/models", Model: "gemini-2", RPS: 10}, nil)
	s.client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		<-req.Context().Done()
		return nil, req.Context().Err()
	})}
	req := generateRequest{Prompt: "x", Options: generateOptions{Temperature: .1, MaxTokens: 20}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	snap, err := s.snapshot(ctx, "text")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, err := s.generateWithSnapshot(ctx, snap, req); done <- err }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel outcome=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("provider request did not cancel")
	}
	if calls.Load() != 1 {
		t.Fatalf("provider request replayed %d times", calls.Load())
	}
}

func TestAdmissionCancellationAndBreakerThreshold(t *testing.T) {
	limiter := NewSlidingWindow(1)
	if err := limiter.Acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := limiter.Acquire(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancelled admission error=%v", err)
	}
	b := NewBreaker()
	for i := 0; i < 5; i++ {
		_, _ = b.Do(context.Background(), func() (any, error) { return nil, errors.New("synthetic") })
	}
	state, count := b.Snapshot()
	if state != "open" || count != 5 {
		t.Fatalf("breaker state=%s failures=%d", state, count)
	}
	if _, err := b.Do(context.Background(), func() (any, error) { return nil, nil }); err == nil || !strings.HasPrefix(err.Error(), "breaker_open:") {
		t.Fatalf("open breaker admitted request: %v", err)
	}
}

func TestSlidingWindowWaitUsesExactRemainderAndCanceledAcquireDoesNotConsume(t *testing.T) {
	limiter := NewSlidingWindow(1)
	base := time.Unix(100, 0)
	now := base.Add(600 * time.Millisecond)
	limiter.now = func() time.Time { return now }
	limiter.calls = []time.Time{base}
	var waits []time.Duration
	limiter.wait = func(_ context.Context, d time.Duration) error { waits = append(waits, d); now = now.Add(d); return nil }
	if err := limiter.Acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(waits) != 1 || waits[0] != 400*time.Millisecond {
		t.Fatalf("waits=%v want exactly 400ms", waits)
	}
	empty := NewSlidingWindow(1)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := empty.Acquire(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-cancelled acquire=%v", err)
	}
	if len(empty.calls) != 0 {
		t.Fatalf("pre-cancelled acquire consumed permit: %v", empty.calls)
	}
}

func TestDomainPreservesAuthorityAndGenericRequiresStatus200(t *testing.T) {
	if got := domainFor("https://News.Example:8443/story%2"); got != "News.Example:8443" {
		t.Fatalf("domain=%q", got)
	}
	var calls atomic.Int32
	s := NewServer(Config{APIKey: "test", Endpoint: "https://fixture.invalid/v1/models", Model: "gemini-2", RPS: 10}, nil)
	s.client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return response(http.StatusCreated, nil, `{"candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"unexpected"}]}}]}`), nil
	})}
	req := generateRequest{Prompt: "x", Options: generateOptions{Temperature: .1, MaxTokens: 20}}
	snap, err := s.snapshot(context.Background(), "text")
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.generateWithSnapshot(context.Background(), snap, req)
	var pf *ai.Error
	if !errors.As(err, &pf) || pf.StatusCode != http.StatusCreated {
		t.Fatalf("201 status outcome=%v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("non-200 response retried %d times", calls.Load())
	}
}

func TestGenerateTextDirectStatusAndAccounting(t *testing.T) {
	for _, status := range []int{200, 204, 304} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			s := NewServer(Config{APIKey: "fixture", Endpoint: "https://fixture.invalid/v1/models", Model: "fixture-model", RPS: 10}, nil)
			calls := 0
			s.client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				calls++
				if status != 200 {
					return response(status, nil, ""), nil
				}
				return response(status, nil, `{"candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"generated"}]}}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":1}}`), nil
			})}
			domain := "https://news.example/" + strings.Repeat("a", 400)
			if _, err := s.GenerateText(context.Background(), "fixture", domain); err == nil {
				t.Fatal("missing deadline accepted")
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			text, err := s.GenerateText(ctx, "fixture", domain)
			if calls != 1 {
				t.Fatalf("provider calls=%d", calls)
			}
			if status == 200 {
				if err != nil || text != "generated" || len(s.usage) != 1 || (<-s.usage).domain != domain {
					t.Fatal("generation or usage domain changed")
				}
			} else {
				var failure *ai.Error
				if !errors.As(err, &failure) || failure.StatusCode != status || len(s.usage) != 0 {
					t.Fatalf("status %d lost or billed", status)
				}
			}
		})
	}
}

func TestCategoryMetadataCacheExpiryAndFallback(t *testing.T) {
	store := NewMetadataStore(nil)
	got, local := store.Load(context.Background())
	if local != "" || len(got) != 5 || got[0].Name != "Business" || got[4].Name != "Other" {
		t.Fatalf("fallback metadata=%#v local=%q", got, local)
	}
	now := time.Unix(100, 0)
	store.now = func() time.Time { return now }
	calls := 0
	name := "Local"
	store.load = func(context.Context) ([]analysis.CategoryMetadata, *string, error) {
		calls++
		return []analysis.CategoryMetadata{{Name: "Local", DisplayName: "Local display", Examples: []string{"Example"}}}, &name, nil
	}
	got, local = store.Load(context.Background())
	if calls != 1 || local != "Local" || got[0].Examples[0] != "Example" {
		t.Fatalf("loaded metadata=%#v local=%q calls=%d", got, local, calls)
	}
	got[0].Examples[0] = "caller mutation"
	cached, _ := store.Load(context.Background())
	if calls != 1 || cached[0].Examples[0] != "Example" {
		t.Fatalf("cache not isolated: %#v calls=%d", cached, calls)
	}
	now = now.Add(301 * time.Second)
	store.Load(context.Background())
	if calls != 2 {
		t.Fatalf("expired cache load calls=%d", calls)
	}
	store.Invalidate()
	store.Load(context.Background())
	if calls != 3 {
		t.Fatalf("invalidated cache load calls=%d", calls)
	}
}

func TestCanceledMetadataRefreshWaiterDoesNotWaitForDatabaseLoad(t *testing.T) {
	store := NewMetadataStore(nil)
	entered := make(chan struct{})
	release := make(chan struct{})
	store.load = func(ctx context.Context) ([]analysis.CategoryMetadata, *string, error) {
		select {
		case <-entered:
		default:
			close(entered)
		}
		select {
		case <-release:
			return []analysis.CategoryMetadata{{Name: "Loaded", DisplayName: "Loaded"}}, nil, nil
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
	first := make(chan struct{})
	go func() { store.Load(context.Background()); close(first) }()
	<-entered
	ctx, cancel := context.WithCancel(context.Background())
	second := make(chan struct{})
	go func() { store.Load(ctx); close(second) }()
	cancel()
	select {
	case <-second:
	case <-time.After(time.Second):
		t.Fatal("canceled waiter remained blocked behind metadata refresh")
	}
	select {
	case <-first:
		t.Fatal("database refresh was unexpectedly unblocked")
	default:
	}
	close(release)
	select {
	case <-first:
	case <-time.After(time.Second):
		t.Fatal("metadata refresh did not finish")
	}
}

func TestMetadataInvalidationDuringRefreshDoesNotPublishStaleSnapshot(t *testing.T) {
	store := NewMetadataStore(nil)
	entered := make(chan struct{})
	release := make(chan struct{})
	calls := 0
	name := "Old"
	store.load = func(context.Context) ([]analysis.CategoryMetadata, *string, error) {
		calls++
		if calls == 1 {
			close(entered)
			<-release
			return []analysis.CategoryMetadata{{Name: "Old", DisplayName: "Old"}}, &name, nil
		}
		return []analysis.CategoryMetadata{{Name: "New", DisplayName: "New"}}, nil, nil
	}
	done := make(chan struct{})
	go func() { store.Load(context.Background()); close(done) }()
	<-entered
	store.Invalidate()
	close(release)
	<-done
	got, _ := store.Load(context.Background())
	if calls != 2 || got[0].Name != "New" {
		t.Fatalf("in-flight stale load was cached after invalidation: calls=%d result=%#v", calls, got)
	}
}

func TestAnalyzeArticleDirectUsesSharedRuntime(t *testing.T) {
	s := NewServer(Config{APIKey: "fixture", Endpoint: "https://fixture.invalid/v1/models", Model: "fixture-model", RPS: 100}, nil)
	var calls atomic.Int32
	s.client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		return response(200, nil, `{"candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"{\"summary\":\"ok\",\"categories\":[\"Business\"],\"is_advertisement\":false}"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":20}}`), nil
	})}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	result, usage, err := s.AnalyzeArticle(ctx, ArticleInput{Title: "Fixture", Content: strings.Repeat("synthetic content ", 6), URL: "https://example.test/story"})
	if err != nil || result["summary"] != "ok" || usage == nil || calls.Load() != 1 {
		t.Fatalf("result=%v usage=%v calls=%d err=%v", result, usage, calls.Load(), err)
	}
	if len(s.usage) != 1 {
		t.Fatalf("usage events = %d", len(s.usage))
	}
}

func TestAnalyzeArticleCarriesTelegramSourceContextAndAdmission(t *testing.T) {
	original := "Synthetic Telegram source text with no useful context."
	s := NewServer(Config{APIKey: "fixture", Endpoint: "https://fixture.invalid/v1/models", Model: "fixture-model", RPS: 100}, nil)
	s.client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		var body map[string]any
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			return nil, err
		}
		prompt := body["contents"].([]any)[0].(map[string]any)["parts"].([]any)[0].(map[string]any)["text"].(string)
		if !strings.Contains(prompt, original) || !strings.Contains(prompt, "TELEGRAM CONTENT ADMISSION") {
			return nil, errors.New("telegram source context missing from analysis prompt")
		}
		analysisJSON, _ := json.Marshal(map[string]any{"summary": "ok", "categories": []string{"Other"}, "is_advertisement": false,
			"content_admission": map[string]string{"verdict": "exclude", "reason": "Reaction without context"}})
		providerJSON, _ := json.Marshal(map[string]any{"candidates": []any{map[string]any{"finishReason": "STOP", "content": map[string]any{"parts": []any{map[string]string{"text": string(analysisJSON)}}}}},
			"usageMetadata": map[string]int{"promptTokenCount": 10, "candidatesTokenCount": 20}})
		return response(200, nil, string(providerJSON)), nil
	})}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	result, _, err := s.AnalyzeArticle(ctx, ArticleInput{Title: "Synthetic Telegram post", Content: "brief notice", URL: "https://example.test/story", SourceType: "telegram", OriginalContext: &original})
	if err != nil {
		t.Fatal(err)
	}
	admission, ok := result["content_admission"].(map[string]any)
	if !ok || admission["verdict"] != "exclude" || admission["reason"] != "Reaction without context" {
		t.Fatalf("content_admission = %#v result=%#v", result["content_admission"], result)
	}
}

func TestDirectAnalyzeCancelsOnDrain(t *testing.T) {
	s := NewServer(Config{APIKey: "fixture", Endpoint: "https://fixture.invalid/v1/models", Model: "fixture-model", RPS: 100}, nil)
	started := make(chan struct{})
	s.client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		close(started)
		<-req.Context().Done()
		return nil, req.Context().Err()
	})}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	finished := make(chan error, 1)
	go func() {
		_, _, err := s.AnalyzeArticle(ctx, ArticleInput{Title: "Fixture", Content: strings.Repeat("synthetic content ", 6), URL: "https://example.test/story"})
		finished <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("provider did not start")
	}
	s.draining.Store(true)
	close(s.closing)
	select {
	case err := <-finished:
		if err == nil {
			t.Fatal("draining call succeeded")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("drain did not cancel call")
	}
	if _, _, err := s.AnalyzeArticle(ctx, ArticleInput{}); err == nil {
		t.Fatal("accepted call after drain")
	}
}

func TestAnalyzeCallbackPreservesProviderFallback(t *testing.T) {
	s := NewServer(Config{APIKey: "fixture", Endpoint: "https://fixture.invalid/v1/models", Model: "fixture-model", RPS: 100}, nil)
	s.client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return response(429, http.Header{"Retry-After": []string{"12"}}, `{}`), nil
	})}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	got, err := s.AnalyzeCallback(ctx, ArticleInput{Title: "Fixture", Content: strings.Repeat("synthetic content ", 6), URL: "https://example.test/story"})
	if err != nil || got["_processing_error"] != "APIError" || got["_processing_terminal"] != false || got["category"] != "Other" {
		t.Fatalf("fallback=%v err=%v", got, err)
	}
	retry, ok := got["_retry_after_seconds"].(*float64)
	if !ok || retry == nil || *retry != 12 {
		t.Fatalf("retry=%v", got["_retry_after_seconds"])
	}
}

func TestGenerateTextDirectSharesUsageAndCancellation(t *testing.T) {
	s := NewServer(Config{APIKey: "fixture", Endpoint: "https://fixture.invalid/v1/models", Model: "fixture-model", RPS: 100}, nil)
	var request map[string]any
	s.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		_ = json.NewDecoder(r.Body).Decode(&request)
		return response(200, nil, `{"candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"fixture result"}]}}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":3}}`), nil
	})}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	text, err := s.GenerateText(ctx, "fixture prompt", "example.test")
	if err != nil || text != "fixture result" || len(s.usage) != 1 {
		t.Fatalf("text=%q usage=%d err=%v", text, len(s.usage), err)
	}
	settings := request["generationConfig"].(map[string]any)
	if settings["temperature"] != 0.1 || settings["maxOutputTokens"] != float64(2000) {
		t.Fatalf("settings=%v", settings)
	}
	s.BeginDrain()
	if _, err = s.GenerateText(ctx, "fixture prompt", "example.test"); err == nil {
		t.Fatal("accepted call after drain")
	}
}

func TestDomainTelegramRichBooleanEnvironment(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://fixture:fixture@localhost/test")
	t.Setenv("GEMINI_API_KEY", "fixture-key")
	t.Setenv("GEMINI_API_ENDPOINT", "https://generativelanguage.googleapis.com/v1/models")
	t.Setenv("SUMMARIZATION_MODEL", "fixture-model")
	t.Setenv("NEWS_FIXTURE_MODE", "0")
	for _, tc := range []struct {
		value string
		want  bool
		valid bool
	}{{"true", true, true}, {"False", false, true}, {"0", false, true}, {"NO", false, true}, {"off", false, true}, {"n", false, true}, {"f", false, true}, {"1", true, true}, {"YES", true, true}, {"on", true, true}, {"y", true, true}, {"t", true, true}, {"", false, false}, {"unknown", false, false}, {" true ", false, false}} {
		t.Run(tc.value, func(t *testing.T) {
			t.Setenv("TELEGRAM_RICH_MESSAGES_ENABLED", tc.value)
			cfg, err := DomainConfigFromEnv()
			if (err == nil) != tc.valid || (err == nil && cfg.TelegramRich != tc.want) {
				t.Fatalf("value=%q rich=%v err=%v", tc.value, cfg.TelegramRich, err)
			}
		})
	}
	t.Setenv("TELEGRAM_RICH_MESSAGES_ENABLED", "true")
	if err := os.Unsetenv("TELEGRAM_RICH_MESSAGES_ENABLED"); err != nil {
		t.Fatal(err)
	}
	cfg, err := DomainConfigFromEnv()
	if err != nil || !cfg.TelegramRich {
		t.Fatalf("default rich=%v error=%v", cfg.TelegramRich, err)
	}
}

func TestModelPricesEnvironmentValidation(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://fixture:fixture@localhost/test")
	t.Setenv("GEMINI_API_KEY", "fixture")
	t.Setenv("GEMINI_API_ENDPOINT", "https://generativelanguage.googleapis.com/v1/models")
	t.Setenv("SUMMARIZATION_MODEL", "fixture-model")
	t.Setenv("AI_PROVIDER", "gemini")
	t.Setenv("NEWS_FIXTURE_MODE", "0")
	t.Setenv("RPS", "3")
	t.Setenv("TELEGRAM_RICH_MESSAGES_ENABLED", "true")
	for _, tc := range []struct {
		name, raw string
		valid     bool
	}{
		{"empty", "", true},
		{"valid", `{"openai/example":{"input":1,"output":2,"cached_input":0.5}}`, true},
		{"malformed", `{not-json`, false},
		{"missing rate", `{"openai/example":{"input":1,"output":2}}`, false},
		{"negative rate", `{"openai/example":{"input":-1,"output":2,"cached_input":0.5}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AI_MODEL_PRICES", tc.raw)
			_, err := DomainConfigFromEnv()
			if tc.valid && err != nil {
				t.Fatalf("valid price config rejected: %v", err)
			}
			if !tc.valid && (err == nil || err.Error() != "ai_runtime_price_configuration") {
				t.Fatalf("invalid price config result: %v", err)
			}
		})
	}
}
