package httpui

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Dzarlax-AI/evening-news/go-web/internal/auth"
	"github.com/Dzarlax-AI/evening-news/go-web/internal/backend"
)

// RegisterBackend wires the explicitly supported private-backend operations.
// The durable job handler registers Telegram digest delivery.
func RegisterBackend(mux *http.ServeMux, service *auth.Service, ops backend.Operations, proxyCIDRs ...[]string) {
	var proxies []*net.IPNet
	if len(proxyCIDRs) > 0 {
		for _, raw := range proxyCIDRs[0] {
			_, block, err := net.ParseCIDR(raw)
			if err == nil {
				proxies = append(proxies, block)
			}
		}
	}
	h := &backendHandler{ops: ops, trustedProxies: proxies}
	admin := func(pattern string, fn http.HandlerFunc) { mux.Handle(pattern, RequireAPIAdmin(service, fn)) }
	admin("GET /api/v1/topics/pilot", h.storyPilotRead)
	admin("GET /api/v1/topics/archive", h.storyArchiveRead)
	admin("GET /api/v1/topics/library", h.storyLibraryRead)
	admin("GET /api/v1/topics/library/{id}", h.storyLibraryRead)
	admin("POST /api/v1/topics/library/{id}/review", h.storyLibraryReview)
	admin("GET /api/v1/topics", h.topicsRead)
	admin("GET /api/v1/related-feedback", h.relatedFeedbackList)
	admin("GET /api/v1/ai/settings", h.aiSettingsGet)
	admin("PUT /api/v1/ai/settings", h.aiSettingsPut)
	admin("GET /api/v1/credentials/{provider}", h.credential)
	admin("PUT /api/v1/credentials/{provider}", h.credential)
	admin("DELETE /api/v1/credentials/{provider}", h.credential)
	admin("GET /api/v1/configuration/readiness", h.configuration)
	admin("GET /api/v1/configuration/telegram", h.configuration)
	admin("PUT /api/v1/configuration/telegram", h.configuration)
	admin("GET /api/v1/configuration/viber", h.configuration)
	admin("PUT /api/v1/configuration/viber", h.configuration)
	admin("POST /api/v1/viber/verify", h.viberOperation)
	admin("POST /api/v1/viber/connect", h.viberOperation)
	admin("POST /api/v1/viber/test", h.viberOperation)
	admin("GET /api/v1/viber/preview", h.viberOperation)
	mux.HandleFunc("POST /integrations/viber/webhook", h.viberWebhook)
	admin("GET /api/v1/configuration/operational", h.configuration)
	admin("PUT /api/v1/configuration/operational", h.configuration)
	admin("POST /api/v1/categories/ai-category-analysis", h.analyzeCategories)
	admin("POST /api/v1/telegram/test", h.testTelegram)
	admin("GET /api/v1/system/process-monitor", h.processMonitor)
	admin("POST /api/v1/system/process-monitor/cleanup", h.cleanupProcesses)
	admin("POST /api/v1/system/migrations/run", h.runMigrations)
	admin("POST /api/v1/push/canary", h.pushCanary)
	mux.HandleFunc("POST /api/public/push/installations", h.push)
	mux.HandleFunc("PUT /api/public/push/installations/{id}", h.push)
	mux.HandleFunc("DELETE /api/public/push/installations/{id}", h.push)
	mux.HandleFunc("POST /api/public/push/installations/{id}/activate", h.push)
	mux.HandleFunc("PUT /api/public/push/installations/{id}/stories/{key}", h.push)
	mux.HandleFunc("DELETE /api/public/push/installations/{id}/stories/{key}", h.push)
	mux.HandleFunc("GET /api/public/push/installations/{id}/stories", h.push)
}

type backendHandler struct {
	ops            backend.Operations
	trustedProxies []*net.IPNet
}

func (h *backendHandler) configuration(w http.ResponseWriter, r *http.Request) {
	ops, ok := h.ops.(backend.ConfigurationOperations)
	if !ok {
		writeProblem(w, 503, "Private operation unavailable")
		return
	}
	group := strings.TrimPrefix(r.URL.Path, "/api/v1/configuration/")
	var body json.RawMessage
	if r.Method == http.MethodPut {
		r.Body = http.MaxBytesReader(w, r.Body, 8192)
		data, err := io.ReadAll(r.Body)
		if err != nil || !json.Valid(data) || hasDuplicateJSONKeys(data) {
			writeProblem(w, 422, "Invalid configuration")
			return
		}
		body = data
	}
	h.call(w, r, func(ctx context.Context) (json.RawMessage, error) {
		return ops.Configuration(ctx, r.Method, group, body)
	})
}

func (h *backendHandler) credential(w http.ResponseWriter, r *http.Request) {
	ops, ok := h.ops.(backend.CredentialOperations)
	if !ok {
		writeProblem(w, 503, "Private operation unavailable")
		return
	}
	provider := r.PathValue("provider")
	if provider != "gemini" && provider != "openai" && provider != "telegram" && provider != "viber" && provider != "apns" && provider != "fcm" && provider != "jev" {
		writeProblem(w, 422, "Invalid provider")
		return
	}
	var body json.RawMessage
	if r.Method != http.MethodGet {
		r.Body = http.MaxBytesReader(w, r.Body, 8192)
		data, err := io.ReadAll(r.Body)
		if err != nil || !json.Valid(data) || hasDuplicateJSONKeys(data) {
			writeProblem(w, 422, "Invalid credential request")
			return
		}
		body = data
	}
	h.call(w, r, func(ctx context.Context) (json.RawMessage, error) {
		out, err := ops.Credential(ctx, r.Method, provider, body)
		if err != nil {
			return nil, err
		}
		var meta struct {
			Provider   string `json:"provider"`
			Revision   int64  `json:"revision"`
			Configured bool   `json:"configured"`
		}
		if json.Unmarshal(out, &meta) != nil || meta.Provider != provider || meta.Revision < 0 {
			return nil, &backend.APIError{Status: 502, Detail: "Invalid credential metadata"}
		}
		return json.Marshal(meta)
	})
}

func (h *backendHandler) call(w http.ResponseWriter, r *http.Request, fn func(context.Context) (json.RawMessage, error)) {
	if h.ops == nil {
		writeProblem(w, http.StatusServiceUnavailable, "Private operation unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 70*time.Second)
	defer cancel()
	out, err := fn(ctx)
	if err != nil {
		writeBackendError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(out)
}
func (h *backendHandler) analyzeCategories(w http.ResponseWriter, r *http.Request) {
	var in backend.CategoryAnalysisRequest
	if err := decodeBackendJSON(w, r, &in); err != nil {
		writeProblem(w, 422, "Invalid request body")
		return
	}
	if in.Limit == 0 {
		in.Limit = 50
	}
	if in.IncludeExamples == nil {
		v := true
		in.IncludeExamples = &v
	}
	if in.ConfidenceThreshold == nil {
		v := .7
		in.ConfidenceThreshold = &v
	}
	if in.Limit < 1 || in.Limit > 50 || *in.ConfidenceThreshold < 0 || *in.ConfidenceThreshold > 1 {
		writeProblem(w, 422, "Invalid category analysis options")
		return
	}
	h.call(w, r, func(ctx context.Context) (json.RawMessage, error) { return h.ops.AnalyzeCategories(ctx, in) })
}
func (h *backendHandler) testTelegram(w http.ResponseWriter, r *http.Request) {
	h.call(w, r, func(ctx context.Context) (json.RawMessage, error) { return h.ops.TestTelegram(ctx) })
}
func (h *backendHandler) processMonitor(w http.ResponseWriter, r *http.Request) {
	h.call(w, r, func(ctx context.Context) (json.RawMessage, error) { return h.ops.ProcessMonitor(ctx) })
}
func (h *backendHandler) cleanupProcesses(w http.ResponseWriter, r *http.Request) {
	h.call(w, r, func(ctx context.Context) (json.RawMessage, error) { return h.ops.CleanupProcesses(ctx) })
}
func (h *backendHandler) runMigrations(w http.ResponseWriter, r *http.Request) {
	h.call(w, r, func(ctx context.Context) (json.RawMessage, error) { return h.ops.RunMigrations(ctx) })
}

func decodeBackendJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	decoder := json.NewDecoder(r.Body)
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return errors.New("request must contain one JSON value")
	}
	return nil
}
func writeBackendError(w http.ResponseWriter, err error) {
	var apiErr *backend.APIError
	if errors.As(err, &apiErr) {
		writeProblem(w, apiErr.Status, apiErr.Detail)
		return
	}
	if errors.Is(err, backend.ErrUnavailable) {
		writeProblem(w, http.StatusServiceUnavailable, "Private operation unavailable")
		return
	}
	writeProblem(w, http.StatusBadGateway, "Private operation failed")
}

func (h *backendHandler) storyPilotRead(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if r.URL.RawQuery != "" {
		writeProblem(w, 422, "Invalid query")
		return
	}
	ops, ok := h.ops.(interface {
		StoryPilot(context.Context) (json.RawMessage, error)
	})
	if !ok {
		writeProblem(w, 503, "Private operation unavailable")
		return
	}
	h.call(w, r, ops.StoryPilot)
}

func storyArchiveQuery(raw string) (string, bool) {
	return storyQuery(raw, false, false)
}

func storyQuery(raw string, library, detail bool) (string, bool) {
	if len(raw) > 4096 {
		return "", false
	}
	q, err := url.ParseQuery(raw)
	if err != nil {
		return "", false
	}
	for k, values := range q {
		if len(values) != 1 || (detail && k != "as_of") {
			return "", false
		}
		v := values[0]
		switch k {
		case "group":
			switch v {
			case "ready", "forming", "review", "single", "merged":
			case "proposals":
				if !library || len(q) != 1 {
					return "", false
				}
			case "revived":
				if !library {
					return "", false
				}
			default:
				return "", false
			}
		case "q":
			if !utf8.ValidString(v) || utf8.RuneCountInString(v) > 200 || strings.ContainsRune(v, 0) {
				return "", false
			}
		case "as_of", "from", "to":
			date, err := time.Parse(time.DateOnly, v)
			if !library || err != nil || date.Year() == 0 {
				return "", false
			}
		case "offset", "id":
			if library && k == "id" {
				return "", false
			}
			n, err := strconv.ParseUint(v, 10, 63)
			if err != nil || (k == "id" && n == 0) {
				return "", false
			}
		default:
			return "", false
		}
	}
	if (q.Has("to") && q.Get("from") > q.Get("to")) || (q.Has("as_of") && q.Get("from") > q.Get("as_of")) {
		return "", false
	}
	if q.Has("id") {
		q = url.Values{"id": q["id"]}
	}
	return q.Encode(), true
}

func (h *backendHandler) storyArchiveRead(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	q, valid := storyArchiveQuery(r.URL.RawQuery)
	if !valid {
		writeProblem(w, 422, "Invalid query")
		return
	}
	ops, ok := h.ops.(interface {
		StoryArchive(context.Context, string) (json.RawMessage, error)
	})
	if !ok {
		writeProblem(w, 503, "Private operation unavailable")
		return
	}
	h.call(w, r, func(ctx context.Context) (json.RawMessage, error) { return ops.StoryArchive(ctx, q) })
}

func (h *backendHandler) topicsRead(w http.ResponseWriter, r *http.Request) {
	ops, ok := h.ops.(interface {
		Topics(context.Context, string) (json.RawMessage, error)
	})
	if !ok {
		writeProblem(w, 503, "Private operation unavailable")
		return
	}
	q := r.URL.Query()
	for key := range q {
		if key != "state" && key != "q" && key != "id" && key != "limit" && key != "offset" {
			writeProblem(w, 422, "Invalid query")
			return
		}
		if len(q[key]) != 1 {
			writeProblem(w, 422, "Invalid query")
			return
		}
	}
	if len(r.URL.RawQuery) > 1024 {
		writeProblem(w, 422, "Invalid query")
		return
	}
	h.call(w, r, func(ctx context.Context) (json.RawMessage, error) { return ops.Topics(ctx, q.Encode()) })
}

func (h *backendHandler) relatedFeedbackList(w http.ResponseWriter, r *http.Request) {
	ops, ok := h.ops.(backend.RelatedOperations)
	if !ok {
		writeProblem(w, 503, "Private operation unavailable")
		return
	}
	q := r.URL.Query()
	for key, vals := range q {
		if (key != "limit" && key != "offset") || len(vals) != 1 {
			writeProblem(w, 422, "Invalid query")
			return
		}
	}
	if len(r.URL.RawQuery) > 256 {
		writeProblem(w, 422, "Invalid query")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	h.call(w, r, func(ctx context.Context) (json.RawMessage, error) { return ops.ListRelatedFeedback(ctx, q.Encode()) })
}

func (h *backendHandler) storyLibraryRead(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	detail := r.PathValue("id") != ""
	var id int64
	if detail {
		n, err := strconv.ParseUint(r.PathValue("id"), 10, 63)
		if err != nil || n == 0 {
			writeProblem(w, 422, "Invalid story ID")
			return
		}
		id = int64(n)
	}
	q, valid := storyQuery(r.URL.RawQuery, true, detail)
	if !valid {
		writeProblem(w, 422, "Invalid query")
		return
	}
	ops, ok := h.ops.(interface {
		StoryLibrary(context.Context, int64, string) (json.RawMessage, error)
	})
	if !ok {
		writeProblem(w, 503, "Private operation unavailable")
		return
	}
	h.call(w, r, func(ctx context.Context) (json.RawMessage, error) { return ops.StoryLibrary(ctx, id, q) })
}

func (h *backendHandler) storyLibraryReview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if hasCrossSiteOrigin(r) {
		writeProblem(w, 403, "Cross-site request rejected")
		return
	}
	id, err := strconv.ParseUint(r.PathValue("id"), 10, 63)
	if err != nil || id == 0 || r.URL.RawQuery != "" {
		writeProblem(w, 422, "Invalid review request")
		return
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		writeProblem(w, 415, "Expected JSON")
		return
	}
	var in backend.StoryReview
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
	dec.DisallowUnknownFields()
	if dec.Decode(&in) != nil || dec.Decode(new(any)) != io.EOF || in.RunID <= 0 || in.ArticleID <= 0 || in.Revision <= 0 || (in.Action != "confirm" && in.Action != "detach") {
		writeProblem(w, 422, "Invalid review")
		return
	}
	ops, ok := h.ops.(interface {
		ReviewStory(context.Context, int64, backend.StoryReview) (json.RawMessage, error)
	})
	if !ok {
		writeProblem(w, 503, "Private operation unavailable")
		return
	}
	h.call(w, r, func(ctx context.Context) (json.RawMessage, error) { return ops.ReviewStory(ctx, int64(id), in) })
}
