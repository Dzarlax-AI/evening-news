package airuntime

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-domain/analysis"
	"github.com/Dzarlax-AI/evening-news/go-domain/credentialstore"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Config struct {
	Prices                                                                                                       map[string]ModelPrice
	DatabaseURL, APIKey, Endpoint, Model, LocalCategory                                                          string
	ActiveProvider, OpenAIKey, OpenAIEndpoint, OpenAIArticleModel, OpenAIDigestModel, OpenAITextModel, TextModel string
	RPS                                                                                                          int
	InputRate, OutputRate, CachedRate                                                                            float64
	TelegramToken, TelegramMain, TelegramService                                                                 string
	TelegramEndpoint                                                                                             string
	DigestModel, SiteBase                                                                                        string
	TelegramRich                                                                                                 bool
}

func DomainConfigFromEnv() (Config, error) {
	return DomainConfigFromLookup(os.Getenv, os.LookupEnv)
}

// DomainConfigFromLookup loads a managed service-scoped source without environment mutation.
func DomainConfigFromLookup(get func(string) string, lookup func(string) (string, bool)) (Config, error) {
	c := Config{DatabaseURL: normalizeDSN(get("DATABASE_URL")), APIKey: get("GEMINI_API_KEY"), Endpoint: get("GEMINI_API_ENDPOINT"), Model: get("SUMMARIZATION_MODEL"), LocalCategory: get("LOCAL_CATEGORY"), RPS: 3}
	c.ActiveProvider = get("AI_PROVIDER")
	if c.ActiveProvider == "" {
		c.ActiveProvider = "gemini"
	}
	c.OpenAIKey = get("OPENAI_API_KEY")
	c.OpenAIEndpoint = "https://api.openai.com/v1"
	c.OpenAIArticleModel = get("OPENAI_ARTICLE_MODEL")
	c.OpenAIDigestModel = get("OPENAI_DIGEST_MODEL")
	c.OpenAITextModel = get("OPENAI_TEXT_MODEL")
	c.TextModel = get("TEXT_MODEL")
	c.Endpoint = strings.TrimSuffix(c.Endpoint, "/%s:generateContent")
	if c.Endpoint == "" {
		c.Endpoint = "https://generativelanguage.googleapis.com/v1/models"
	}
	if c.Model == "" {
		c.Model = "gemini-3.5-flash-lite"
	}
	c.TelegramToken = get("TELEGRAM_TOKEN")
	c.TelegramMain = get("TELEGRAM_CHAT_ID")
	c.TelegramService = get("TELEGRAM_SERVICE_CHAT_ID")
	c.TelegramEndpoint = "https://api.telegram.org"
	if get("NEWS_FIXTURE_MODE") == "1" {
		fixtureEndpoint := get("NEWS_TEST_TELEGRAM_ENDPOINT")
		u, err := url.Parse(fixtureEndpoint)
		if err != nil || u.Scheme != "http" || (u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost" && u.Hostname() != "fixture-services") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return c, errors.New("ai_runtime_fixture_configuration")
		}
		c.TelegramEndpoint = fixtureEndpoint
	}

	c.DigestModel = get("DIGEST_MODEL")
	c.SiteBase = get("SITE_BASE_URL")
	if c.DigestModel == "" {
		c.DigestModel = "gemini-3.5-flash-lite"
	}
	if c.SiteBase == "" {
		c.SiteBase = "https://news.dzarlax.dev"
	}
	c.TelegramRich = true
	if raw, present := lookup("TELEGRAM_RICH_MESSAGES_ENABLED"); present {
		switch strings.ToLower(raw) {
		case "1", "true", "yes", "on", "y", "t":
			c.TelegramRich = true
		case "0", "false", "no", "off", "n", "f":
			c.TelegramRich = false
		default:
			return c, errors.New("ai_runtime_telegram_rich_configuration")
		}
	}
	if c.DatabaseURL == "" || c.Endpoint == "" || c.Model == "" {
		return c, errors.New("ai_runtime_missing_configuration")
	}
	if c.ActiveProvider != "gemini" && c.ActiveProvider != "openai" {
		return c, errors.New("ai_runtime_provider_configuration")
	}
	if err := validateGeminiEndpoint(c.Endpoint, get("NEWS_FIXTURE_MODE") == "1"); err != nil {
		return c, errors.New("ai_runtime_provider_configuration")
	}
	if _, err := providerURL(c.Endpoint, c.Model); err != nil {
		return c, errors.New("ai_runtime_provider_configuration")
	}
	if raw := get("RPS"); raw != "" {
		n, e := strconv.Atoi(raw)
		if e != nil || n < 1 {
			return c, errors.New("ai_runtime_rps_configuration")
		}
		c.RPS = n
	}
	if raw := get("AI_MODEL_PRICES"); raw != "" {
		if json.Unmarshal([]byte(raw), &c.Prices) != nil {
			return c, errors.New("ai_runtime_price_configuration")
		}
		for key, p := range c.Prices {
			if key == "" || !p.valid() {
				return c, errors.New("ai_runtime_price_configuration")
			}
		}
	}
	c.InputRate = parseRate(get("AI_INPUT_COST_PER_1M"))
	c.OutputRate = parseRate(get("AI_OUTPUT_COST_PER_1M"))
	c.CachedRate = parseRate(get("AI_CACHED_INPUT_COST_PER_1M"))
	return c, nil
}

// Only explicit fixture mode permits a local test upstream. Management settings
// never carry endpoints, so a saved profile cannot change this boundary.
func validateGeminiEndpoint(raw string, fixture bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "/v1/models" && u.Path != "/v1beta/models") {
		return errors.New("invalid_endpoint")
	}
	if u.Scheme == "https" && u.Host == "generativelanguage.googleapis.com" {
		return nil
	}
	if fixture && u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "::1" || u.Hostname() == "localhost" || u.Hostname() == "fixture-services") {
		return nil
	}
	return errors.New("invalid_endpoint")
}
func parseRate(s string) float64 {
	v, e := strconv.ParseFloat(s, 64)
	if e != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	return v
}
func normalizeDSN(s string) string {
	return strings.Replace(s, "postgresql+asyncpg://", "postgres://", 1)
}

type Server struct {
	credentials   *credentialstore.Store
	config        Config
	db            *pgxpool.Pool
	limiter       *SlidingWindow
	breaker       *Breaker
	openAIBreaker *Breaker
	metadata      *MetadataStore
	client        *http.Client
	usage         chan usageRecord
	workers       sync.WaitGroup
	closing       chan struct{}
	drainOnce     sync.Once
	closeOnce     sync.Once
	digest        *digestRegistry
	usageMu       sync.RWMutex
	usageClosed   bool
	usageFailed   atomic.Uint64
	usageDropped  atomic.Uint64
	usagePending  atomic.Int64
	draining      atomic.Bool
}

const articleAnalysisType = "combined_analysis"

type usageRecord struct {
	domain, analysisType string
	usage                analysis.Usage
	accountingTokens     int
	accountingTokenSet   bool
}

func NewServer(c Config, db *pgxpool.Pool) *Server {
	s := &Server{config: c, db: db, limiter: NewSlidingWindow(c.RPS), breaker: NewBreaker(), openAIBreaker: NewBreaker(), metadata: NewMetadataStore(db), client: &http.Client{}, usage: make(chan usageRecord, 64), closing: make(chan struct{}), digest: &digestRegistry{}}
	return s
}

// SetCredentialStore enables managed credential resolution before serving requests.
func (s *Server) SetCredentialStore(store *credentialstore.Store) { s.credentials = store }

// DirectReady reports whether the direct runtime is still accepting work.
func (s *Server) DirectReady() bool { return !s.draining.Load() }

func (s *Server) BeginDrain() {
	s.draining.Store(true)
	s.drainOnce.Do(func() { close(s.closing) })
}

// InvalidateCategories refreshes metadata after a web-side category change.
func (s *Server) InvalidateCategories() { s.metadata.Invalidate() }

// ArticleInput is the direct in-process input for article analysis.
type ArticleInput struct {
	Title, Content, URL string
	SourceType          string
	OriginalContext     *string
	MaxTextChars        int
	Locales             []string
	Model               string
}

type generateOptions struct {
	Temperature float64
	MaxTokens   int
}
type generateRequest struct {
	Prompt  string
	Options generateOptions
}

// AnalyzeArticle shares the runtime's limiter, circuit breaker, metadata and
// usage accounting with all other operations in this process.
func (s *Server) AnalyzeArticle(ctx context.Context, input ArticleInput) (map[string]any, *analysis.Usage, error) {
	if s.draining.Load() {
		return nil, nil, &providerFailure{code: "runtime_draining"}
	}
	deadline, ok := ctx.Deadline()
	if !ok || !deadline.After(time.Now()) {
		return nil, nil, &providerFailure{code: "invalid_input"}
	}
	// Match the former bridge's maximum per-call deadline and cancel direct
	// calls as soon as the runtime begins draining.
	ctx, cancel := context.WithTimeout(ctx, 240*time.Second)
	stop := make(chan struct{})
	go func() {
		select {
		case <-s.closing:
			cancel()
		case <-ctx.Done():
		case <-stop:
		}
	}()
	defer func() { close(stop); cancel() }()
	return s.analyzeArticle(ctx, input)
}

func (s *Server) analyzeArticle(ctx context.Context, input ArticleInput) (map[string]any, *analysis.Usage, error) {
	snap, err := s.snapshot(ctx, "article")
	if err != nil {
		return nil, nil, err
	}
	input.Model = snap.model
	cats, local := s.metadata.Load(ctx)
	if input.MaxTextChars == 0 {
		input.MaxTextChars = 100000
	}
	if input.MaxTextChars > 1000000 {
		return nil, nil, &providerFailure{code: "resource_limit"}
	}
	version := 1
	if len(input.Locales) > 0 {
		version = 2
	}
	req := analysis.Request{Version: version, Locales: input.Locales, Title: input.Title, Content: input.Content, URL: input.URL, SourceType: input.SourceType, OriginalContext: input.OriginalContext, Categories: cats, LocalCategory: local, ConfiguredLocalCategory: s.config.LocalCategory, Model: input.Model, Endpoint: s.config.Endpoint, MaxTextChars: input.MaxTextChars}
	resultMap, usage, err := analysis.Analyze(ctx, req, analysis.ProviderConfig{Provider: snap.provider, Model: snap.model, Revision: snap.revision})
	if err != nil {
		return nil, nil, err
	}
	value := analysisOutput{resultMap, usage}
	result := value
	if result.usage != nil {
		s.enqueueUsage(usageRecord{domain: domainFor(input.URL), analysisType: articleAnalysisType, usage: *result.usage})
	}
	return result.result, result.usage, nil
}

type analysisOutput struct {
	result map[string]any
	usage  *analysis.Usage
}

func domainFor(raw string) string {
	scheme := strings.Index(raw, "://")
	if scheme <= 0 {
		return "unknown"
	}
	rest := raw[scheme+3:]
	end := strings.IndexAny(rest, "/?#")
	if end < 0 {
		end = len(rest)
	}
	if end == 0 {
		return "unknown"
	}
	return rest[:end]
}

type generateOutput struct {
	text               string
	usage              analysis.Usage
	accountingTokens   int
	accountingTokenSet bool
}
type providerFailure struct {
	code       string
	status     *int
	retryAfter *float64
	retryable  bool
}

func (e *providerFailure) Error() string { return e.code }
func providerURL(base, model string) (string, error) {
	if model == "" || len(model) > 128 || strings.ContainsAny(model, "/?#") {
		return "", errors.New("invalid")
	}
	u, e := url.Parse(base)
	if e != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("invalid")
	}
	if strings.Contains(strings.ToLower(model), "gemini-3") {
		u.Path = strings.Replace(u.Path, "/v1/models", "/v1beta/models", 1)
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/" + url.PathEscape(model) + ":generateContent"
	return u.String(), nil
}
func (s *Server) enqueueUsage(record usageRecord) {
	s.usageMu.RLock()
	defer s.usageMu.RUnlock()
	if s.usageClosed {
		s.usageDropped.Add(1)
		return
	}
	s.usagePending.Add(1)
	select {
	case s.usage <- record:
	default:
		s.usagePending.Add(-1)
		s.usageDropped.Add(1)
	}
}
func (s *Server) StartUsageWorkers(n int) {
	if n < 1 {
		n = 1
	}
	for i := 0; i < n; i++ {
		s.workers.Add(1)
		go func() {
			defer s.workers.Done()
			for rec := range s.usage {
				s.storeUsage(rec)
				s.usagePending.Add(-1)
			}
		}()
	}
}
func (s *Server) storeUsage(rec usageRecord) {
	if s.db == nil {
		return
	}
	values := usageInsert(rec, s.config)
	details, _ := json.Marshal(values["result"])
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := s.db.Exec(ctx, `INSERT INTO ai_usage_tracking (domain, analysis_type, tokens_used, credits_cost, analysis_result, created_at) VALUES ($1,$2,$3,$4,$5,$6)`, rec.domain, rec.analysisType, values["tokens_used"], values["cost"], details, time.Now().UTC()); err != nil {
		s.usageFailed.Add(1)
	}
}

type ModelPrice struct {
	Input, Output, CachedInput *float64 `json:"-"`
}

func (p *ModelPrice) UnmarshalJSON(data []byte) error {
	var v struct {
		Input       *float64 `json:"input"`
		Output      *float64 `json:"output"`
		CachedInput *float64 `json:"cached_input"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	p.Input, p.Output, p.CachedInput = v.Input, v.Output, v.CachedInput
	return nil
}
func (p ModelPrice) valid() bool {
	for _, v := range []*float64{p.Input, p.Output, p.CachedInput} {
		if v == nil || *v < 0 || math.IsNaN(*v) || math.IsInf(*v, 0) {
			return false
		}
	}
	return true
}
func usageInsert(rec usageRecord, c Config) map[string]any {
	u := rec.usage
	var tokens any
	var cost any
	if u.Normalized == nil {
		n := rec.accountingTokens
		if !rec.accountingTokenSet {
			n = u.TotalTokens
			if n == 0 {
				n = u.PromptTokens + u.CompletionTokens
			}
		}
		tokens = n
		cost = (float64(u.PromptTokens)*c.InputRate + float64(u.CompletionTokens)*c.OutputRate + float64(u.CachedTokens)*c.CachedRate) / 1_000_000
	} else {
		n := u.Normalized
		if n.TotalTokens != nil {
			tokens = *n.TotalTokens
		} else if n.InputTokens != nil && n.OutputTokens != nil {
			tokens = *n.InputTokens + *n.OutputTokens
		}
		price, ok := c.Prices[u.Provider+"/"+u.Model]
		if !ok && u.RequestedModel != "" {
			price, ok = c.Prices[u.Provider+"/"+u.RequestedModel]
		}
		if ok && price.valid() && n.InputTokens != nil && n.OutputTokens != nil && n.CachedInputTokens != nil && *n.CachedInputTokens <= *n.InputTokens {
			cost = (float64(*n.InputTokens-*n.CachedInputTokens)**price.Input + float64(*n.CachedInputTokens)**price.CachedInput + float64(*n.OutputTokens)**price.Output) / 1_000_000
		}
	}
	var result any = map[string]int{"prompt_tokens": u.PromptTokens, "completion_tokens": u.CompletionTokens, "cached_tokens": u.CachedTokens}
	if u.Normalized != nil {
		result = map[string]any{"provider": u.Provider, "requested_model": u.RequestedModel, "model": u.Model, "profile_revision": u.ProfileRevision, "normalized_usage": u.Normalized, "cost_estimate": cost, "prompt_tokens": u.PromptTokens, "completion_tokens": u.CompletionTokens, "cached_tokens": u.CachedTokens}
	}
	return map[string]any{"domain": rec.domain, "analysis_type": rec.analysisType, "tokens_used": tokens, "cost": cost, "result": result}
}

func (s *Server) CloseUsage(timeout time.Duration) {
	s.closeOnce.Do(func() {
		s.usageMu.Lock()
		s.usageClosed = true
		close(s.usage)
		s.usageMu.Unlock()
	})
	done := make(chan struct{})
	go func() { s.workers.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(timeout):
	}
}
