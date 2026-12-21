package processing

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-processing/internal/store"
)

func TestInputFingerprintMatchesPythonUTF8CanonicalEncoding(t *testing.T) {
	input := map[string]any{"title": "Заголовок", "content": "A <b> & \u2028middle\u2029", "url": "https://fixture.invalid/a"}
	const want = "2a85e4e5915452f0645d9a6dd3e962c5bd4634fabb88bd466770f5da19752a01"
	if got := InputFingerprint(input); got != want {
		t.Fatalf("fingerprint=%s want %s", got, want)
	}
}

func TestExtractUsesPythonCallbackInputAllowlists(t *testing.T) {
	var operations []map[string]any
	aiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode callback request: %v", err)
			return
		}
		operations = append(operations, req)
		result := map[string]any{"recorded": true}
		if req["operation"] == "extraction_context" {
			result = map[string]any{"selector": "article", "method": "readability"}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"version": req["version"], "run_id": req["run_id"], "article_id": req["article_id"],
			"article_attempt": req["article_attempt"], "input_fingerprint": req["input_fingerprint"],
			"operation": req["operation"], "result": result,
		})
	}))
	defer aiServer.Close()
	const articleURL = "https://fixture.invalid/story"
	extractorServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req map[string]any
		_ = json.Unmarshal(body, &req)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"contract_version": "1", "request_id": req["request_id"], "original_url": articleURL,
			"outcome": "success", "observations": []any{map[string]any{"selector": "article", "method": "http", "success": true}},
			"result": map[string]any{"content": syntheticExtractedArticle, "method_used": "readability", "selector_used": "article"},
		})
	}))
	defer extractorServer.Close()
	processor := &Processor{
		AI:        NewAIClient(aiServer.URL, "fixture-token"),
		Extractor: NewExtractorClient(extractorServer.URL, "fixture-token"),
	}
	article := store.Article{ID: 7, URL: articleURL, Title: "Fixture title", SourceType: "rss"}
	fence := store.Fence{RunID: "10000000-0000-4000-8000-000000000001", Envelope: store.Envelope{Version: 1}}
	_, err := processor.extract(context.Background(), fence, article, 1, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "original source body")
	if err != nil {
		t.Fatal(err)
	}
	if len(operations) != 2 {
		t.Fatalf("callback operations=%d want 2", len(operations))
	}
	contextInput := operations[0]["input"].(map[string]any)
	if len(contextInput) != 1 || contextInput["url"] != articleURL {
		t.Fatalf("extraction_context input violates callback allowlist: %#v", contextInput)
	}
	feedback := operations[1]["input"].(map[string]any)
	allowed := map[string]bool{"url": true, "method": true, "success": true, "selector_used": true, "observations": true, "content_length": true, "extraction_time_ms": true, "quality_score": true}
	for key := range feedback {
		if !allowed[key] {
			t.Fatalf("extraction_feedback input has unsupported key %q: %#v", key, feedback)
		}
	}
	if feedback["url"] != articleURL || feedback["method"] != "readability" || feedback["success"] != true {
		t.Fatalf("unexpected extraction feedback: %#v", feedback)
	}
}

func TestExtractorClientSendsBoundedContractAndPreservesObservations(t *testing.T) {
	url := "https://fixture.invalid/story"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/extract" || r.Header.Get("Authorization") != "Bearer fixture-token" || r.Header.Get("Accept-Encoding") != "identity" {
			t.Errorf("unexpected extractor request: %s %s", r.Method, r.URL.Path)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode extractor request: %v", err)
			return
		}
		if body["url"] != url || body["strategy"] != "auto" || body["source_type"] != "article" || body["use_browser"] != false || body["max_bytes"] != float64(5*1024*1024) || body["max_chars"] != float64(1000) || body["learned_selector"] != "article" || body["learned_method"] != "http" {
			t.Errorf("unexpected extractor request payload: %#v", body)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"contract_version": "1", "request_id": body["request_id"], "original_url": url,
			"final_url": url, "outcome": "success",
			"result":       map[string]any{"content": syntheticExtractedArticle, "title": "fixture", "media": []any{map[string]any{"type": "image", "url": "https://fixture.invalid/image.jpg", "data": map[string]any{"article_body_scope": "outside", "width": 300}}}, "method": "http", "method_used": "http", "selector_used": "article"},
			"observations": []any{map[string]any{"selector": "article", "method": "http", "success": true}},
		})
	}))
	defer server.Close()
	c := NewExtractorClient(server.URL, "fixture-token")
	c.MaxChars = 1000
	out, err := c.Extract(context.Background(), url, "title", "rss", "article", "http", 1000)
	if err != nil {
		t.Fatal(err)
	}
	if out.Content != syntheticExtractedArticle || len(out.MediaFiles) != 1 || out.MethodUsed != "http" || len(out.Observations) != 1 || !out.Observations[0].Success {
		t.Fatalf("extraction result lost fields: %#v", out)
	}
	mediaData, ok := out.MediaFiles[0]["data"].(map[string]any)
	if !ok || mediaData["article_body_scope"] != "outside" || mediaData["width"] != float64(300) {
		t.Fatalf("extraction result lost media metadata: %#v", out.MediaFiles[0])
	}
}

func TestExtractorClientRejectsCorrelationMismatchAndRedirects(t *testing.T) {
	url := "https://fixture.invalid/story"
	t.Run("mismatched request id", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"contract_version": "1", "request_id": "different", "original_url": url, "outcome": "success", "result": map[string]any{"content": "fixture content"}})
		}))
		defer server.Close()
		_, err := NewExtractorClient(server.URL, "fixture-token").Extract(context.Background(), url, "title", "rss", "", "", 1000)
		if err == nil || !isFatal(err) {
			t.Fatalf("mismatched request id should be a fatal protocol error: %v", err)
		}
	})
	t.Run("no redirect following", func(t *testing.T) {
		targetHits := 0
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { targetHits++ }))
		defer target.Close()
		redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, http.StatusFound) }))
		defer redirect.Close()
		out, err := NewExtractorClient(redirect.URL, "fixture-token").Extract(context.Background(), url, "title", "rss", "", "", 1000)
		if err != nil || out.Error != "http_error" || targetHits != 0 {
			t.Fatalf("redirect should be rejected without contacting its target: err=%v target_hits=%d", err, targetHits)
		}
	})
}

func TestExtractorClientRetries429OnlyWithinTotalBudget(t *testing.T) {
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		_ = json.NewEncoder(w).Encode(map[string]any{"contract_version": "1", "request_id": body["request_id"], "original_url": "https://fixture.invalid/a", "outcome": "success", "result": map[string]any{"content": syntheticExtractedArticle}})
	}))
	defer server.Close()
	c := NewExtractorClient(server.URL, "fixture-token")
	c.TotalBudget = time.Second
	c.AttemptTimeout = time.Second
	out, err := c.Extract(context.Background(), "https://fixture.invalid/a", "title", "rss", "", "", 1000)
	if err != nil || out.Content != syntheticExtractedArticle || calls != 2 {
		t.Fatalf("busy retry failed within budget: out=%#v calls=%d err=%v", out, calls, err)
	}
}

func TestExtractorClientUsesNativeBrowserOnlyAfterEligibleHTTPFailure(t *testing.T) {
	var browserCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["use_browser"] == true {
			browserCalls++
			_ = json.NewEncoder(w).Encode(map[string]any{"contract_version": "1", "request_id": body["request_id"], "original_url": body["url"], "outcome": "success", "result": map[string]any{"content": syntheticExtractedArticle}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"contract_version": "1", "request_id": body["request_id"], "original_url": body["url"], "outcome": "failed", "error": map[string]any{"code": "challenge", "retryable": false}, "result": map[string]any{}})
	}))
	defer server.Close()
	c := NewExtractorClient(server.URL, "fixture-token")
	c.UseBrowser = true
	out, err := c.Extract(context.Background(), "https://fixture.invalid/a", "title", "rss", "article", "learned_pattern_browser_rendering", 1000)
	if err != nil || out.Content != syntheticExtractedArticle || browserCalls != 1 {
		t.Fatalf("eligible browser retry failed: out=%#v browser_calls=%d err=%v", out, browserCalls, err)
	}
}

func TestExtractorClientRetriesInvalidSuccessfulContentOnlyWithNativeBrowser(t *testing.T) {
	const url = "https://fixture.invalid/a"
	t.Run("native enabled retries once", func(t *testing.T) {
		var usesBrowser []bool
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			useBrowser, _ := body["use_browser"].(bool)
			usesBrowser = append(usesBrowser, useBrowser)
			content := "Enable JavaScript and cookies"
			if useBrowser {
				content = syntheticExtractedArticle
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"contract_version": "1", "request_id": body["request_id"], "original_url": url, "outcome": "success", "observations": []any{map[string]any{"selector": "article", "method": "readability", "success": true}}, "result": map[string]any{"content": content}})
		}))
		defer server.Close()
		client := NewExtractorClient(server.URL, "fixture-token")
		client.UseBrowser = true
		result, err := client.Extract(context.Background(), url, "title", "rss", "", "", 1000)
		if err != nil || result.Error != "" || result.Content != syntheticExtractedArticle || len(usesBrowser) != 2 || usesBrowser[0] || !usesBrowser[1] || len(result.Observations) != 2 || result.Observations[0].Success || !result.Observations[1].Success {
			t.Fatalf("invalid successful HTTP content did not receive one native retry: result=%#v uses_browser=%v err=%v", result, usesBrowser, err)
		}
	})
	t.Run("native disabled reports invalid content", func(t *testing.T) {
		var calls int
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			_ = json.NewEncoder(w).Encode(map[string]any{"contract_version": "1", "request_id": body["request_id"], "original_url": url, "outcome": "success", "result": map[string]any{"content": "Enable JavaScript and cookies"}})
		}))
		defer server.Close()
		result, err := NewExtractorClient(server.URL, "fixture-token").Extract(context.Background(), url, "title", "rss", "", "", 1000)
		if err != nil || result.Error != "invalid_content" || result.Outcome != "rejected" || calls != 1 {
			t.Fatalf("invalid HTTP content was not classified without native retry: result=%#v calls=%d err=%v", result, calls, err)
		}
	})
	t.Run("invalid native result is a single clean rejection", func(t *testing.T) {
		var usesBrowser []bool
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			useBrowser, _ := body["use_browser"].(bool)
			usesBrowser = append(usesBrowser, useBrowser)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"contract_version": "1", "request_id": body["request_id"], "original_url": url,
				"outcome": "success", "observations": []any{map[string]any{"selector": "article", "method": "readability", "success": true}},
				"result": map[string]any{"content": "Enable JavaScript and cookies", "title": "Unusable title", "publication_date": "2026-01-01", "image_url": "https://fixture.invalid/bad.jpg", "media": []any{map[string]any{"type": "image", "url": "https://fixture.invalid/bad.jpg"}}, "method": "readability", "selector_used": "article"},
			})
		}))
		defer server.Close()
		client := NewExtractorClient(server.URL, "fixture-token")
		client.UseBrowser = true
		result, err := client.Extract(context.Background(), url, "title", "rss", "", "", 1000)
		if err != nil || result.Error != "invalid_content" || result.Outcome != "rejected" || result.Content != "" || result.Title != "" || result.PublicationDate != "" || result.ImageURL != "" || len(result.MediaFiles) != 0 {
			t.Fatalf("invalid native content metadata leaked through: result=%#v err=%v", result, err)
		}
		if len(usesBrowser) != 2 || usesBrowser[0] || !usesBrowser[1] || len(result.Observations) != 2 || result.Observations[0].Success || result.Observations[1].Success {
			t.Fatalf("invalid native response did not stop after one retry with failed observations: result=%#v uses_browser=%v", result, usesBrowser)
		}
		if result.MethodUsed != "readability" || result.SelectorUsed != "article" {
			t.Fatalf("feedback metadata was not retained: %#v", result)
		}
	})
	t.Run("typed provider failure is unchanged", func(t *testing.T) {
		var calls int
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			_ = json.NewEncoder(w).Encode(map[string]any{"contract_version": "1", "request_id": body["request_id"], "original_url": url, "outcome": "failed", "error": map[string]any{"code": "provider_unavailable", "retryable": true}, "result": map[string]any{}})
		}))
		defer server.Close()
		client := NewExtractorClient(server.URL, "fixture-token")
		client.UseBrowser = true
		result, err := client.Extract(context.Background(), url, "title", "rss", "", "", 1000)
		if err != nil || result.Error != "provider_unavailable" || calls != 1 {
			t.Fatalf("typed provider failure was changed or retried: result=%#v calls=%d err=%v", result, calls, err)
		}
	})
}

func TestExtractorClientInvalidContentNativeRetryRequiresEligibleHTTPSURL(t *testing.T) {
	for _, rawURL := range []string{"http://fixture.invalid/a", "https://fixture.invalid:8443/a"} {
		t.Run(rawURL, func(t *testing.T) {
			var usesBrowser []bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				useBrowser, _ := body["use_browser"].(bool)
				usesBrowser = append(usesBrowser, useBrowser)
				_ = json.NewEncoder(w).Encode(map[string]any{"contract_version": "1", "request_id": body["request_id"], "original_url": rawURL, "outcome": "success", "result": map[string]any{"content": "Enable JavaScript and cookies"}})
			}))
			defer server.Close()
			client := NewExtractorClient(server.URL, "fixture-token")
			client.UseBrowser = true
			result, err := client.Extract(context.Background(), rawURL, "title", "rss", "", "", 1000)
			if err != nil || result.Error != "invalid_content" || len(usesBrowser) != 1 || usesBrowser[0] {
				t.Fatalf("ineligible URL triggered native retry: result=%#v uses_browser=%v err=%v", result, usesBrowser, err)
			}
		})
	}
}

func TestExtractorClientDoesNotRetryBusyAfterRetryAfterExceedsBudget(t *testing.T) {
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Header().Set("Retry-After", "2")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()
	c := NewExtractorClient(server.URL, "fixture-token")
	c.TotalBudget = 50 * time.Millisecond
	c.AttemptTimeout = 20 * time.Millisecond
	start := time.Now()
	out, err := c.Extract(context.Background(), "https://fixture.invalid/a", "title", "rss", "", "", 1000)
	if err != nil || out.Error != "busy" || calls != 1 || time.Since(start) > time.Second {
		t.Fatalf("busy retry exceeded budget: out=%#v calls=%d elapsed=%s err=%v", out, calls, time.Since(start), err)
	}
}

func TestAIClientStaleFenceIsFatal(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusConflict) }))
	defer server.Close()
	c := NewAIClient(server.URL, "fixture-token")
	f := store.Fence{RunID: "10000000-0000-4000-8000-000000000001"}
	a := store.Article{ID: 7}
	_, err := c.Call(context.Background(), f, a, 1, "fingerprint", "analyze", map[string]any{"title": "", "content": "", "url": ""})
	if err == nil || !isFatal(err) {
		t.Fatalf("stale callback fence must abort the run: %v", err)
	}
}

func TestExtractorClientOptionalEditorialMediaRetry(t *testing.T) {
	const article = "https://fixture.invalid/story"
	const photo = "https://fixture.invalid/editorial.jpg"
	const audio = "https://fixture.invalid/narration.mp3"
	for _, tc := range []struct {
		name             string
		pending, enabled bool
		calls            int
		wantRendered     bool
	}{
		{"recovered", true, true, 2, true},
		{"busy", true, true, 2, false},
		{"timeout", true, true, 2, false},
		{"resource_limit", true, true, 2, false},
		{"incomplete", true, true, 2, false},
		{"different_page", true, true, 2, false},
		{"invalid_rendered_content", true, true, 2, false},
		{"missing_original_audio", true, true, 2, false},
		{"disabled", true, false, 1, false},
		{"no_placeholder", false, true, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				calls++
				result := map[string]any{"content": syntheticExtractedArticle, "title": "Bridge repairs", "pending_editorial_media": tc.pending, "method": "enhanced_selectors"}
				media := func(kind, url string, order int) map[string]any {
					return map[string]any{"type": kind, "url": url, "data": map[string]any{"editorial_order": order}}
				}
				files := []map[string]any{media("audio", audio, 1)}
				reply := map[string]any{"contract_version": "1", "request_id": body["request_id"], "original_url": article, "final_url": article, "outcome": "success", "result": result}
				if body["use_browser"] == true {
					result["pending_editorial_media"] = tc.name == "incomplete"
					result["method"] = "browser_rendering"
					switch tc.name {
					case "busy", "resource_limit":
						code := "native_browser_busy"
						if tc.name == "resource_limit" {
							code = "resource_limit"
						}
						reply["outcome"] = "rejected"
						reply["error"] = map[string]any{"code": code, "retryable": tc.name == "busy"}
					case "timeout":
						<-r.Context().Done()
						return
					case "different_page":
						reply["final_url"] = "https://fixture.invalid/other"
					case "invalid_rendered_content":
						result["content"] = syntheticExtractedArticle + " " + strings.Repeat("a", 2000)
					case "missing_original_audio":
						files = nil
					}
					files = append(files, media("image", photo, 2))
				}
				result["media"] = files
				_ = json.NewEncoder(w).Encode(reply)
			}))
			defer server.Close()
			client := NewExtractorClient(server.URL, "fixture-token")
			client.UseBrowser = tc.enabled
			client.AttemptTimeout = 400 * time.Millisecond
			client.TotalBudget = 2 * time.Second
			got, err := client.Extract(context.Background(), article, "", "telegram", "", "", 10000)
			if err != nil || got.Error != "" || got.Content != syntheticExtractedArticle || (got.Method == "browser_rendering") != tc.wantRendered ||
				len(got.MediaFiles) == 0 || got.MediaFiles[0]["url"] != audio {
				t.Fatalf("optional retry returned method=%s error=%q media_count=%d err=%v", got.Method, got.Error, len(got.MediaFiles), err)
			}
			server.Close()
			if calls != tc.calls {
				t.Fatalf("attempts=%d want %d", calls, tc.calls)
			}
		})
	}
}

func TestExtractorClientTreatsTruncatedBodyAsRetryable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Promise more bytes than are sent, then drop the connection so the
		// client's body read fails mid-stream.
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", "4096")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"contract_version":"1",`))
		if hijacker, ok := w.(http.Hijacker); ok {
			if conn, _, err := hijacker.Hijack(); err == nil {
				_ = conn.Close()
			}
		}
	}))
	defer server.Close()
	out, err := NewExtractorClient(server.URL, "fixture-token").Extract(context.Background(), "https://fixture.invalid/story", "title", "rss", "", "", 1000)
	if errors.Is(err, ErrResourceLimit) {
		t.Fatal("a truncated extractor body must not be reported as a resource limit")
	}
	if err != nil || out.Error != "extraction_unavailable" || !out.Retryable {
		t.Fatalf("truncated body should be a retryable extraction_unavailable outcome: out=%#v err=%v", out, err)
	}
}

func TestFeedAccessFailures(t *testing.T) {
	for _, tc := range []struct {
		code               string
		status             int
		fallback, terminal bool
	}{
		{"native_browser_http_rejected", 403, true, true}, {"native_browser_http_rejected", 503, false, false},
		{"upstream_http_rejected", 451, true, false}, {"upstream_auth_required", 401, true, true},
		{"access_denied", 0, true, false}, {"upstream_http_rejected", 404, false, false},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			json.NewEncoder(w).Encode(map[string]any{"contract_version": "1", "request_id": body["request_id"], "original_url": body["url"], "outcome": "failed", "error": map[string]any{"code": tc.code, "upstream_status": tc.status, "retryable": tc.status >= 500}})
		}))
		c := NewExtractorClient(server.URL, "fixture-token")
		out, err := c.Extract(context.Background(), "https://fixture.invalid/a", "title", "rss", "", "", 1000)
		server.Close()
		if err != nil || out.Terminal != tc.terminal || feedAccessRefused(out) != tc.fallback {
			t.Errorf("classification %s %d", tc.code, tc.status)
		}
	}
}
