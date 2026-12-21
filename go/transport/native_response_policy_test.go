package transport

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

const wantNativePolicy = "worker-src 'none'; connect-src https:; sandbox allow-scripts allow-same-origin " +
	"allow-forms allow-downloads allow-top-navigation allow-modals allow-orientation-lock " +
	"allow-pointer-lock allow-presentation allow-storage-access-by-user-activation"

// TestNativeWorkerPolicyPreservesResponse retains publisher status, headers and policies when
// constructing the added worker restriction.
func TestNativeWorkerPolicyPreservesResponse(t *testing.T) {
	status := 200
	headers := []nativeResponseHeader{{"Content-Type", "text/html; charset=utf-8"}, {"Content-Encoding", "gzip"}, {"Content-Length", "1234"}, {"Set-Cookie", "first=one"}, {"Set-Cookie", "second=two"}, {"Content-Security-Policy", "default-src 'self'"}}
	original := append([]nativeResponseHeader(nil), headers...)
	params, err := nativeWorkerPolicyParams(nativeFetchPaused{ID: "document", ResourceType: "Document", ResponseStatusCode: &status, ResponseStatusText: "Publisher phrase", ResponseHeaders: headers})
	if err != nil {
		t.Fatal(err)
	}
	if params["responseCode"] != 200 || params["responsePhrase"] != "Publisher phrase" {
		t.Fatal("status changed")
	}
	got := params["responseHeaders"].([]nativeResponseHeader)
	if !reflect.DeepEqual(got[:len(headers)], original) || !reflect.DeepEqual(headers, original) || got[len(headers)] != (nativeResponseHeader{"Content-Security-Policy", wantNativePolicy}) {
		t.Fatal("publisher headers changed or worker policy missing")
	}
	raw, _ := json.Marshal(params)
	for _, forbidden := range []string{"body", "postData", "url"} {
		var keys map[string]any
		json.Unmarshal(raw, &keys)
		if _, ok := keys[forbidden]; ok {
			t.Fatal("response body/request rewrite")
		}
	}
}

func TestNativeResponseWithoutDocument(t *testing.T) {
	location := []nativeResponseHeader{{"lOcAtIoN", "/next"}}
	for status := 300; status < 400; status++ {
		redirect := status == 301 || status == 302 || status == 303 || status == 307 || status == 308
		if nativeResponseWithoutDocument(status, location) != redirect ||
			nativeResponseWithoutDocument(status, nil) ||
			nativeResponseWithoutDocument(status, []nativeResponseHeader{{"Location", " \t"}}) {
			t.Errorf("incorrect document bypass for status %d", status)
		}
	}
	if !nativeResponseWithoutDocument(204, nil) || !nativeResponseWithoutDocument(205, nil) {
		t.Error("bodyless response requires replay")
	}
}

func TestNativePublisherHeaderBoundary(t *testing.T) {
	// The original combined limit allowed 65,476 bytes of publisher names and values.
	for _, size := range []int{65476, 65477} {
		f := newNativeFixture(t)
		w := f.worker(t)
		if err := w.Probe(context.Background()); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		f.responsePolicy = true
		f.pausedHeaders = []nativeResponseHeader{{"X", strings.Repeat("a", size-1)}}
		f.mu.Unlock()
		doc, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
		f.mu.Lock()
		replies := len(f.responseSessions)
		f.mu.Unlock()
		if size > 65476 {
			if !errors.Is(err, ErrNativePolicy) || !errors.Is(err, ErrNativeOwnershipLost) ||
				nativeEventReason(err) != "response_policy_invalid" || w.Ready() || len(doc.HTML) != 0 || replies != 0 {
				t.Fatalf("oversized response did not fail closed: err=%v ready=%t replies=%d", err, w.Ready(), replies)
			}
		} else if err != nil || !w.Ready() || doc.StatusCode != 200 || replies != 1 {
			t.Fatalf("boundary response failed: err=%v replies=%d", err, replies)
		}
	}
}

// This fixture checks installation and notification handling. Only the live
// browser test can establish whether a popup request reached the origin.
func TestNativePopupNotificationAfterDocumentReplay(t *testing.T) {
	for _, tc := range []struct {
		name, opener string
		sessions     []string
	}{
		{"main", "main-request", []string{"owned-session"}},
		{"same-session-302", "child-request", []string{"owned-session", "owned-session"}},
		{"separate-session-302", "child-request", []string{"owned-session", "child-session-0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNativeFixture(t)
			w := f.worker(t)
			if err := w.Probe(context.Background()); err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			f.responsePolicy = true
			f.popupOnFulfill = tc.opener
			if tc.opener == "child-request" {
				f.childStatus = 302 // Renderable without Location. Parent stays 200.
				if tc.sessions[1] == "child-session-0" {
					f.childEvents = []nativeFixtureChild{{kind: "iframe", paused: true}}
				}
			}
			f.mu.Unlock()

			doc, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{})
			if !errors.Is(err, ErrNativeUnsupported) || nativeEventReason(err) != "popup_denied" || len(doc.HTML) != 0 {
				t.Fatalf("unexpected popup outcome: %v, reason %q", err, nativeEventReason(err))
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if !reflect.DeepEqual(f.responseSessions, tc.sessions) {
				t.Fatalf("unexpected document replays: %v", f.responseSessions)
			}
			var policies []string
			for _, raw := range f.popupHeaders.([]any) {
				header := raw.(map[string]any)
				if header["name"] == "Content-Security-Policy" {
					policies = append(policies, header["value"].(string))
				}
			}
			if !reflect.DeepEqual(policies, []string{"default-src 'self'", wantNativePolicy}) {
				t.Fatal("opener replay missing popup sandbox or changed publisher headers")
			}
		})
	}
}

// TestNativeWorkerPolicyRejectsAmbiguousResponse refuses malformed response metadata before
// bounded body replay.
func TestNativeWorkerPolicyRejectsAmbiguousResponse(t *testing.T) {
	for _, mode := range []string{"no_status", "no_headers", "wrong_type", "header_name", "header_value", "header_count", "phrase", "failed_response"} {
		t.Run(mode, func(t *testing.T) {
			status := 200
			ev := nativeFetchPaused{ID: "document", ResourceType: "Document", ResponseStatusCode: &status, ResponseHeaders: []nativeResponseHeader{}}
			switch mode {
			case "no_status":
				ev.ResponseStatusCode = nil
			case "no_headers":
				ev.ResponseHeaders = nil
			case "wrong_type":
				ev.ResourceType = "Script"
			case "header_name":
				ev.ResponseHeaders = []nativeResponseHeader{{"Bad\nName", "value"}}
			case "header_value":
				ev.ResponseHeaders = []nativeResponseHeader{{"X-Publisher", "bad\r\nInjected: yes"}}
			case "header_count":
				ev.ResponseHeaders = make([]nativeResponseHeader, 256)
			case "phrase":
				ev.ResponseStatusText = "bad\nphrase"
			case "failed_response":
				ev.ResponseErrorReason = "Failed"
			}
			if _, err := nativeWorkerPolicyParams(ev); err == nil {
				t.Fatal("ambiguous document response continued")
			}
		})
	}
}

// TestNativeResponsePolicyContinuationMustComplete requires confirmed policy installation before
// returning a document and fences protocol failure.
func TestNativeResponsePolicyContinuationMustComplete(t *testing.T) {
	for _, mode := range []string{"success", "failure", "stalled"} {
		t.Run(mode, func(t *testing.T) {
			f := newNativeFixture(t)
			w := f.worker(t)
			if err := w.Probe(context.Background()); err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			f.responsePolicy = true
			f.failResponse = mode == "failure"
			f.stallResponse = mode == "stalled"
			f.mu.Unlock()
			doc, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{BrowserOptions: BrowserOptions{Timeout: time.Second}})
			if mode == "success" {
				if err != nil || doc.StatusCode != 200 {
					t.Fatalf("guarded response failed: %v", err)
				}
			} else {
				if err == nil || len(doc.HTML) != 0 {
					t.Fatal("unconfirmed CSP returned document")
				}
				if mode == "failure" && !errors.Is(err, ErrNativeOwnershipLost) {
					t.Fatalf("CSP failure did not fence ownership: %v", err)
				}
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.responseParams == nil || len(f.responseSessions) != 1 || f.responseSessions[0] != "owned-session" {
				t.Fatal("response continuation not session-scoped")
			}
			body, decodeErr := base64.StdEncoding.DecodeString(f.responseParams["body"].(string))
			if decodeErr != nil || string(body) != "<html><body>Original synthetic document</body></html>" {
				t.Fatal("replay changed publisher body bytes")
			}
			if len(f.contexts) != 0 || len(f.targets) != 1 || !f.targets["foreign-sentinel"] {
				t.Fatal("cleanup changed other targets")
			}
		})
	}
}

// TestNativeIframeReceivesResponsePolicy routes child-document policy installation through the
// child session.
func TestNativeIframeReceivesResponsePolicy(t *testing.T) {
	f := newNativeFixture(t)
	w := f.worker(t)
	if err := w.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.responsePolicy = true
	f.childEvents = []nativeFixtureChild{{kind: "iframe", paused: true}}
	f.mu.Unlock()
	if _, err := w.Fetch(context.Background(), "https://origin.example/", NativeBrowserOptions{}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.responseSessions) != 2 {
		t.Fatalf("missing frame policy: %v", f.responseSessions)
	}
	found := false
	for _, session := range f.responseSessions {
		found = found || session == "child-session-0"
	}
	if !found {
		t.Fatal("child response routed to main session")
	}
}

// TestNativeHTTP2ResponseHasNoEmptyPhraseOverride omits an invalid empty reason-phrase override
// for HTTP/2 responses.
func TestNativeHTTP2ResponseHasNoEmptyPhraseOverride(t *testing.T) {
	status := 200
	params, err := nativeWorkerPolicyParams(nativeFetchPaused{ID: "h2-document", ResourceType: "Document", ResponseStatusCode: &status, ResponseHeaders: []nativeResponseHeader{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := params["responsePhrase"]; ok {
		t.Fatal("HTTP/2 empty phrase sent as an invalid override")
	}
}
